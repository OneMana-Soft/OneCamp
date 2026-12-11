//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	_ "github.com/akashc777/OneCamp/business/AI" // registers the AI executors
	taskWriter "github.com/akashc777/OneCamp/business/TaskWriter"
	milestoneController "github.com/akashc777/OneCamp/controllers/Milestone"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	releaseController "github.com/akashc777/OneCamp/controllers/Release"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	v1Controller "github.com/akashc777/OneCamp/controllers/V1"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

// setFieldWho is by choosing Website's rule for one group of a task's fields
// (a nil value gives it back to the workspace's), through the handler behind
// PUT /project/{project_uuid}/policies/{key}.
func (w *workWorld) setFieldWho(by, group string, value any) (int, string) {
	w.t.Helper()
	return w.jfCall(by, projectController.SetProjectPolicy, http.MethodPut, "/",
		map[string]string{"project_uuid": w.project, "key": "projects.fields." + group + ".who"}, map[string]any{"value": value})
}

// refusedRows is how many refused task edits the audit log holds for task.
func (w *workWorld) refusedRows(task string) int {
	return w.count(`SELECT count(*) FROM admin_audit_log WHERE action = 'projects.task.edit.refused' AND metadata->>'task_uuid' = $1`, task)
}

// taskAccessIn is the task_access a page's JSON body gives the task taskUUID,
// wherever on the page (any board column, the list) it is; nil when absent.
func taskAccessIn(body, taskUUID string) map[string]any {
	var walk func(v any) map[string]any
	walk = func(v any) map[string]any {
		switch x := v.(type) {
		case map[string]any:
			if a, ok := x["task_access"].(map[string]any); ok && x["task_uuid"] == taskUUID {
				return a
			}
			for _, c := range x {
				if a := walk(c); a != nil {
					return a
				}
			}
		case []any:
			for _, c := range x {
				if a := walk(c); a != nil {
					return a
				}
			}
		}
		return nil
	}
	var v any
	if json.Unmarshal([]byte(body), &v) != nil {
		return nil
	}
	return walk(v)
}

// fieldWorld is the work world with Website's status kept to its admins (ana
// and fay); ben is a member.
func fieldWorld(t *testing.T, group string) *workWorld {
	w := seedWorkWorld(t)
	if code, body := w.setFieldWho("ana", group, "admins"); code != http.StatusOK {
		t.Errorf("ana keeps %s to admins: %d %s", group, code, body)
	}
	return w
}

// A project's admin keeps its dates to admins: a member's due date is
// refused with the rule's words and recorded, their status change still
// goes through, the change of policy is in the log, and cleared, the due
// date is theirs again.
func TestFieldRuleEndToEnd(t *testing.T) {
	w := fieldWorld(t, "dates")
	due := func() (int, string) {
		return w.jfCall("ben", taskController.UpdateTaskDueDate, http.MethodPost, "/", nil,
			map[string]string{"task_uuid": w.task, "task_project_uuid": w.project, "task_due_date": "2026-12-24T00:00:00Z"})
	}
	if code, body := due(); code != http.StatusForbidden || !strings.Contains(body, "only its admins change the due and start dates") {
		t.Errorf("ben's due date under admins-only dates: %d %s", code, body)
	}
	if n := w.refusedRows(w.task); n != 1 {
		t.Errorf("%d refused rows for ben's due date, want 1", n)
	}
	// ben's board offers the same: the task's dates locked, its status open.
	code, board := w.jfCall("ben", projectController.GetProjectTaskListForKanban, http.MethodGet, "/",
		map[string]string{"project_uuid": w.project}, nil)
	if a := taskAccessIn(board, w.task); code != http.StatusOK || a == nil || a["set_dates"] != false || a["set_status"] != true {
		t.Errorf("ben's board under admins-only dates: %d, the task's access %v", code, a)
	}
	if code, body := w.jfCall("ben", taskController.UpdateTaskStatus, http.MethodPost, "/", nil,
		map[string]string{"task_uuid": w.task, "task_project_uuid": w.project, "task_status": "inProgress"}); code != http.StatusOK {
		t.Errorf("ben's status, not closed: %d %s", code, body)
	}
	if n := w.count(`SELECT count(*) FROM admin_audit_log WHERE action = 'policy.changed' AND metadata->>'policy' = 'projects.fields.dates.who'`); n != 1 {
		t.Errorf("%d policy.changed rows for the dates rule, want 1", n)
	}
	if code, body := w.setFieldWho("ana", "dates", nil); code != http.StatusOK {
		t.Fatalf("ana clears the dates rule: %d %s", code, body)
	}
	if code, body := due(); code != http.StatusOK {
		t.Errorf("ben's due date once cleared: %d %s", code, body)
	}
	if code, _ := w.setFieldWho("ben", "dates", "admins"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("a member set the dates rule: %d", code)
	}
}

// The public API's status door (controllers/V1 UpdateTaskStatusV1) honours
// the status rule, and says so as the API's one refusal (PublicAPI's mapper):
// ben sees the task, so a 403 "forbidden" with the rule's words as its hint.
func TestA14DirectStatusDoorRefused(t *testing.T) {
	w := fieldWorld(t, "status")
	code, body := w.jfCall("ben", v1Controller.UpdateTaskStatusV1, http.MethodPost, "/", map[string]string{"id": w.task},
		map[string]string{"status": "done"})
	var got struct {
		Error struct{ Code, Hint string } `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	if code != http.StatusForbidden || got.Error.Code != "forbidden" || !strings.Contains(got.Error.Hint, "only its admins change the status") {
		t.Errorf("ben's status through the API: %d %s", code, body)
	}
}

// An AI action asked by someone stands as them (aiExecutors loadTaskForUpdate
// reads the requester's standing), whoever's context it runs in: ben's agent
// can't change a status kept to admins even run in ana's context, and the
// refusal is recorded; ana's can, run in ben's. The executor is the one a
// confirmed action runs (runConfirmedAction, behind the AI service's switch,
// which is off here).
func TestAnAgentForSomeoneElseStandsAsThem(t *testing.T) {
	w := fieldWorld(t, "status")
	act := func(forWho, inCtxOf string) (string, error) {
		ctx, _ := w.signedIn(inCtxOf)
		out, _, err := ai.Executors["update_task_status"](ctx, ai.ProposedAction{ToolName: "update_task_status",
			Params: map[string]string{"task_uuid": w.task, "status": "inProgress"}}, w.people[forWho].String())
		return out, err
	}
	if out, err := act("ben", "ana"); err == nil || !strings.Contains(err.Error(), "only its admins change the status") {
		t.Errorf("ben's agent under admins-only status: %v %s", err, out)
	}
	if n := w.refusedRows(w.task); n != 1 {
		t.Errorf("%d refused rows for ben's agent, want 1", n)
	}
	if out, err := act("ana", "ben"); err != nil {
		t.Errorf("ana's agent: %v %s", err, out)
	}
}

// The Task Writer, the door MCP's update_task_status and the API's batch
// edits go through, honours the status rule.
func TestUpdateTaskStatusRefusedByTheStatusRule(t *testing.T) {
	w := fieldWorld(t, "status")
	ctx := context.Background()
	u := w.account("ben")
	_, _, err := taskWriter.Tasks.Apply(ctx, &u, uuid.MustParse(w.task), []taskWriter.Op{{Kind: taskWriter.OpStatus, Value: json.RawMessage(`"done"`)}}, 0)
	if err == nil || !strings.Contains(fmt.Sprint(err), "only its admins change the status") {
		t.Errorf("ben's status through the Task Writer: %v", err)
	}
}

// fieldDoor is one task write door under its group's rule: kept to admins,
// ben (a member) is refused in the rule's words and nothing is written;
// with the rule cleared, the same request goes through.
func fieldDoor(t *testing.T, group, words string, h http.HandlerFunc, body func(w *workWorld) any) {
	t.Helper()
	fieldDoorAs(t, fieldWorld(t, group), "ben", group, words, h, body)
}

// fieldDoorAs is fieldDoor for who in w, whose group is kept to admins.
func fieldDoorAs(t *testing.T, w *workWorld, who, group, words string, h http.HandlerFunc, body func(w *workWorld) any) {
	t.Helper()
	if code, out := w.jfCall(who, h, http.MethodPost, "/", nil, body(w)); code != http.StatusForbidden || !strings.Contains(out, words) {
		t.Errorf("%s under admins-only %s: %d %s", who, group, code, out)
	}
	if n := w.refusedRows(w.task); n != 1 {
		t.Errorf("%d refused rows for %s under admins-only %s, want 1", n, who, group)
	}
	if code, out := w.setFieldWho("ana", group, nil); code != http.StatusOK {
		t.Fatalf("ana clears the %s rule: %d %s", group, code, out)
	}
	if code, out := w.jfCall(who, h, http.MethodPost, "/", nil, body(w)); code != http.StatusOK {
		t.Errorf("%s once the %s rule is cleared: %d %s", who, group, code, out)
	}
}

const planningWords = "only its admins change the priority, labels, estimate, cycle and milestone"

// POST /task/milestone is planning, as the bulk milestone is.
func TestA14MilestoneDoorAsksPlanning(t *testing.T) {
	fieldDoor(t, "planning", planningWords, milestoneController.SetTaskMilestone, func(w *workWorld) any {
		return map[string]string{"task_uuid": w.task, "milestone_id": ""}
	})
}

// POST /task/release is planning, as the task's cycle is.
func TestA14ReleaseDoorAsksPlanning(t *testing.T) {
	fieldDoor(t, "planning", planningWords, releaseController.SetTaskReleases, func(w *workWorld) any {
		return map[string]any{"task_uuid": w.task, "release_ids": []string{}}
	})
}

// POST /task/recurrence is the task's dates, and a change to the task: the
// dates rule binds it (kept to admins, ben, a member, is refused; cleared,
// he sets a repeat), and with no rule set it is still for whoever may change
// the task, as on LIVE. Ben made a commenter, and then a guest commenter, is
// refused setting, changing and stopping the repeat of the task assigned to
// him, and the repeat its admin set stays as she set it.
func TestA14RepeatDoorAsksDates(t *testing.T) {
	w := fieldWorld(t, "dates")
	fieldDoorAs(t, w, "ben", "dates", "only its admins change the due and start dates", taskController.SetTaskRecurrence, func(w *workWorld) any {
		return map[string]string{"task_uuid": w.task, "rule": "FREQ=DAILY", "tz": "UTC"}
	})
	if code, body := w.setRole("ana", "ben", "commenter"); code != http.StatusOK {
		t.Fatalf("ana makes ben a commenter: %d %s", code, body)
	}
	repeat := func(who, step, rule string, want int) {
		t.Helper()
		code, out := w.jfCall(who, taskController.SetTaskRecurrence, http.MethodPost, "/", nil,
			map[string]string{"task_uuid": w.mine, "rule": rule, "tz": "UTC"})
		if code != want || (want == http.StatusForbidden && !strings.Contains(out, "You can see this task but not change it.")) {
			t.Errorf("%s, no rule set: %d %s, want %d", step, code, out, want)
		}
	}
	daily := func(step string) {
		t.Helper()
		if n := w.count(`SELECT count(*) FROM task_recurrences WHERE task_uuid = $1 AND rule = 'FREQ=DAILY'`, w.mine); n != 1 {
			t.Errorf("%s: %d daily repeats on ben's task, want ana's 1", step, n)
		}
	}
	repeat("ben", "a commenter assignee setting a repeat", "FREQ=DAILY", http.StatusForbidden)
	repeat("ana", "the admin setting one", "FREQ=DAILY", http.StatusOK)
	repeat("ben", "a commenter assignee changing it", "FREQ=WEEKLY;BYDAY=MO", http.StatusForbidden)
	repeat("ben", "a commenter assignee stopping it", "", http.StatusForbidden)
	daily("after the commenter's tries")
	w.exec(`UPDATE users SET is_external = true WHERE id = $1`, w.people["ben"])
	repeat("ben", "a guest commenter assignee changing it", "FREQ=WEEKLY;BYDAY=MO", http.StatusForbidden)
	repeat("ben", "a guest commenter assignee stopping it", "", http.StatusForbidden)
	daily("after the guest's tries")
	repeat("ana", "the admin stopping it", "", http.StatusOK)
	repeat("ben", "a guest commenter assignee setting a repeat", "FREQ=DAILY", http.StatusForbidden)
}

// A guest of the workspace meets a field rule as a member at most, whatever
// gives them their role: fay, an admin of Website by the graph alone (no
// project_roles row), made a guest, is refused the planning kept to its
// admins, and with the rule cleared changes it as before. Her roles' read
// says she is a guest with no row to say so.
func TestA14AGuestAdminWithNoRoleRowMeetsTheRuleAsAMember(t *testing.T) {
	w := fieldWorld(t, "planning")
	w.exec(`UPDATE users SET is_external = true WHERE id = $1`, w.people["fay"])
	if n := w.count(`SELECT count(*) FROM project_roles WHERE user_id = $1`, w.people["fay"]); n != 0 {
		t.Fatalf("fay has %d project_roles rows, want none", n)
	}
	roles, guest, err := roleModel.RolesIn(context.Background(), w.people["fay"], []uuid.UUID{uuid.MustParse(w.project)})
	if err != nil || !guest || len(roles) != 0 {
		t.Errorf("fay's roles read: %v guest=%v %v, want none, a guest", roles, guest, err)
	}
	fieldDoorAs(t, w, "fay", "planning", planningWords, taskController.UpdateTaskPriority, func(w *workWorld) any {
		return map[string]any{"task_uuid": w.task, "task_priority": "high", "task_project_uuid": w.project}
	})
}
