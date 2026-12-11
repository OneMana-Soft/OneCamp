//go:build integration
// +build integration

package integration_test

// The workspace's own project roles and status rules by role (jira-14),
// against real Postgres 12 and Dgraph: a custom role adds what it names,
// judged as a member's, and nothing else; the members list names it; a
// status rule for roles lets in the project's admins and the roles it names;
// a removed role leaves its holders their row's floor; a guest reads no
// roles; someone outside the project is given none. That a custom role lets
// no one into a restricted task is walked across every surface in
// TestWA2ARestrictedTaskIsSeenOnlyByItsPeople.
//
// Run: go test -tags=integration ./tests/integration/ -run TestCustomProjectRolesAreTheWorkspacesOwn -v

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	approvalsBusiness "github.com/akashc777/OneCamp/business/Approvals"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	taskrank "github.com/akashc777/OneCamp/business/TaskRank"
	taskWriter "github.com/akashc777/OneCamp/business/TaskWriter"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	workRoleBusiness "github.com/akashc777/OneCamp/business/WorkRole"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	workRoleController "github.com/akashc777/OneCamp/controllers/WorkRole"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
)

func TestCustomProjectRolesAreTheWorkspacesOwn(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	project := uuid.MustParse(w.project)
	call := func(who string, h http.HandlerFunc, params map[string]string, body any) (int, string) {
		t.Helper()
		var rd io.Reader = http.NoBody
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = bytes.NewReader(raw)
		}
		rc := chi.NewRouteContext()
		for k, v := range params {
			rc.URLParams.Add(k, v)
		}
		c, _ := w.signedIn(who)
		req := httptest.NewRequest(http.MethodPost, "/", rd).WithContext(context.WithValue(c, chi.RouteCtxKey, rc))
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code, rec.Body.String()
	}
	roleOf := func(who string) map[string]string {
		return map[string]string{"project_uuid": w.project, "user_uuid": w.people[who].String()}
	}
	move := func(who, task, status string) error {
		t.Helper()
		u := w.account(who)
		_, _, err := taskWriter.Tasks.Apply(ctx, &u, uuid.MustParse(task), []taskWriter.Op{{Kind: taskWriter.OpStatus, Value: json.RawMessage(`"` + status + `"`)}}, 0)
		return err
	}
	// A rename asks the task's door for its content need, as the name and
	// description handlers do (projectaccess.AllowTask with NeedSetContent);
	// the task writer doesn't make a name change yet (ErrUnavailable).
	rename := func(who, task string) error {
		t.Helper()
		u := w.account(who)
		_, _, err := taskBusiness.TaskForAll(ctx, uuid.MustParse(task), &u, workAccess.NeedSetContent)
		return err
	}
	// Ben's standing in Website, on its member edge, as a request reads it.
	standing := func(who string) workAccess.Standing {
		t.Helper()
		c, _ := w.signedIn(who)
		s, err := workAccess.Of(c, w.people[who].String(), &dgraphStruct.DgraphProject{Uuid: w.project, IsProjectMember: 1})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	var qa, reporter *workRoleBusiness.Role
	t.Run("the workspace's admins make roles from a member's capabilities", func(t *testing.T) {
		var err error
		if qa, err = workRoleBusiness.Create(ctx, workRoleBusiness.Input{Name: "  QA ", Adds: []string{"set_status", "comment"}}, w.people["wes"]); err != nil {
			t.Fatal(err)
		}
		if qa.Name != "QA" || strings.Join(qa.Adds, ",") != "comment,set_status" {
			t.Errorf("QA kept as %q %v, want its name trimmed and its capabilities in the app's order", qa.Name, qa.Adds)
		}
		if reporter, err = workRoleBusiness.Create(ctx, workRoleBusiness.Input{Name: "Reporter", Adds: []string{"create_tasks"}}, w.people["wes"]); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			in   workRoleBusiness.Input
			want error
		}{
			{workRoleBusiness.Input{Name: "qa", Adds: []string{"comment"}}, workRoleBusiness.ErrNameTaken},
			{workRoleBusiness.Input{Name: "Admin", Adds: []string{"comment"}}, workRoleBusiness.ErrName},
			{workRoleBusiness.Input{Name: "Watcher"}, workRoleBusiness.ErrNothingAdded},
			{workRoleBusiness.Input{Name: "Boss", Adds: []string{"manage"}}, workRoleBusiness.ErrNotACapability},
		} {
			if _, err := workRoleBusiness.Create(ctx, c.in, w.people["wes"]); !errors.Is(err, c.want) {
				t.Errorf("%+v: %v, want %v", c.in, err, c.want)
			}
		}
	})

	t.Run("every member lists them; a guest reads none", func(t *testing.T) {
		code, out := call("ben", workRoleController.ListWorkRoles, nil, nil)
		if code != http.StatusOK || !strings.Contains(out, `"name":"QA"`) || !strings.Contains(out, `"name":"Reporter"`) || !strings.Contains(out, `"set_content"`) {
			t.Errorf("a member lists the roles: %d %s", code, out)
		}
		w.exec(`UPDATE users SET is_external = true WHERE id = $1`, w.people["eve"])
		defer w.exec(`UPDATE users SET is_external = false WHERE id = $1`, w.people["eve"])
		if code, out := call("eve", workRoleController.ListWorkRoles, nil, nil); code != http.StatusForbidden || strings.Contains(out, "QA") {
			t.Errorf("a guest lists them: %d %s", code, out)
		}
	})

	t.Run("a project's admin gives one to someone in it, and nobody else", func(t *testing.T) {
		if code, out := call("ben", projectController.SetMemberRole, roleOf("ben"), map[string]any{"role": "custom:" + qa.ID.String()}); code != http.StatusForbidden {
			t.Errorf("a member gives himself QA: %d %s", code, out)
		}
		if code, out := call("ana", projectController.SetMemberRole, roleOf("cy"), map[string]any{"role": "custom:" + qa.ID.String()}); code == http.StatusOK {
			t.Errorf("QA given to someone outside the project: %d %s", code, out)
		}
		if code, out := call("ana", projectController.SetMemberRole, roleOf("ben"), map[string]any{"role": "custom:" + uuid.NewString()}); code != http.StatusNotFound {
			t.Errorf("a role that isn't there: %d %s", code, out)
		}
		code, out := call("ana", projectController.SetMemberRole, roleOf("ben"), map[string]any{"role": "custom:" + qa.ID.String()})
		if code != http.StatusOK || !strings.Contains(out, `"role":"commenter"`) || !strings.Contains(out, `"custom_role_name":"QA"`) {
			t.Fatalf("Ana gives Ben QA: %d %s", code, out)
		}
		rows, err := roleModel.Roles(ctx, project)
		if err != nil || rows[w.people["ben"]].Role != "commenter" || rows[w.people["ben"]].CustomName != "QA" {
			t.Errorf("Ben's row: %+v %v", rows[w.people["ben"]], err)
		}
		if rows[w.people["cy"]].Role != "" {
			t.Errorf("Cy, outside the project, has a row: %+v", rows[w.people["cy"]])
		}
		// The members list names it.
		p := &dgraphStruct.DgraphProject{Uuid: w.project, Members: []*dgraphStruct.DgraphUser{{Uuid: w.people["ben"].String()}, {Uuid: w.people["ana"].String(), IsAdmin: true}}}
		if err := projectBusiness.FillRoles(ctx, p); err != nil {
			t.Fatal(err)
		}
		if b := p.Members[0]; b.ProjectRole != "commenter" || b.ProjectCustomRole == nil || b.ProjectCustomRole.Name != "QA" || p.Members[1].ProjectCustomRole != nil {
			t.Errorf("the members list: ben %+v %+v, ana %+v", b.ProjectRole, b.ProjectCustomRole, p.Members[1].ProjectCustomRole)
		}
	})

	t.Run("QA moves a task and doesn't rename it", func(t *testing.T) {
		if err := move("ben", w.task, "in_progress"); err != nil {
			t.Errorf("QA moves Ana's task: %v", err)
		}
		if err := rename("ben", w.task); !errors.Is(err, workAccess.ErrNotAllowed) {
			t.Errorf("QA renames Ana's task: %v", err)
		}
		if s := standing("ben"); s.CustomName != "QA" || s.Access().CustomRole != qa.ID.String() || s.Can(workAccess.NeedCreateTask) {
			t.Errorf("Ben's standing: %+v", s)
		}
	})

	// The board's drop asks for what it changes (controllers/Task moveNeed):
	// into another column the task's status, which QA has; within its own
	// column its place, which is changing the task, which QA hasn't.
	t.Run("on the board QA carries a card to another column, not to another place in its own", func(t *testing.T) {
		drop := func(who, status string) (int, string) {
			return call(who, taskController.MoveTask, nil, map[string]string{"task_uuid": w.task, "task_status": status, "before_task_uuid": "", "after_task_uuid": ""})
		}
		if code, out := drop("ben", "inReview"); code != http.StatusOK {
			t.Errorf("QA drops Ana's task into In review: %d %s", code, out)
		}
		if code, out := drop("ben", "inReview"); code != http.StatusForbidden {
			t.Errorf("QA moves it within In review: %d %s", code, out)
		}
		if code, out := drop("ana", "inReview"); code != http.StatusOK {
			t.Errorf("its admin moves it within In review: %d %s", code, out)
		}
	})

	// Its place is a change of the task: QA's drop into another column sets
	// the status and keeps the card's rank in the project's order, whatever
	// card it names above it, so two drops (out and back) never reorder the
	// column that the drop within it refuses (business/Task MoveTask's place).
	t.Run("QA's drop keeps the card's place in the project's order, out and back", func(t *testing.T) {
		ana := w.account("ana")
		read := func() (string, float64) {
			t.Helper()
			task, err := taskBusiness.GetDgraphBasicTaskInfo(ctx, w.task, ana.UserDgraphInfo.Uid)
			ranks, rerr := taskDomain.GetDgraphTaskRanks(ctx, []string{w.task})
			if err != nil || rerr != nil || task == nil || len(ranks) != 1 {
				t.Fatalf("read the task: %v %v %+v", err, rerr, ranks)
			}
			return task.Status, taskrank.Effective(ranks[0])
		}
		_, rank := read()
		for _, status := range []string{"inProgress", "inReview"} {
			body := map[string]string{"task_uuid": w.task, "task_status": status, "before_task_uuid": w.mine, "after_task_uuid": ""}
			if code, out := call("ben", taskController.MoveTask, nil, body); code != http.StatusOK {
				t.Fatalf("QA drops it into %s below another card: %d %s", status, code, out)
			}
			if now, r := read(); now != status || r != rank {
				t.Errorf("after QA's drop into %s: status %q rank %v, want %q and its rank %v kept", status, now, r, status, rank)
			}
		}
	})

	t.Run("a status rule for roles lets in the admins and the roles it names", func(t *testing.T) {
		if _, err := approvalsBusiness.SaveRule(ctx, w.people["ana"], project, approvalsBusiness.RuleInput{Status: "done", Who: "roles", Roles: []string{"admin", qa.ID.String(), "member"}}); err != nil {
			t.Fatalf("Ana keeps Done to QA and members: %v", err)
		}
		rules, _ := approvalsBusiness.ListRules(ctx, project)
		if len(rules) != 1 || strings.Join(rules[0].Roles, ",") != "member,"+qa.ID.String() {
			t.Errorf("the rule keeps its roles, admin left out (admins always may): %+v", rules)
		}
		for _, bad := range [][]string{nil, {"owner"}, {uuid.NewString()}} {
			if _, err := approvalsBusiness.SaveRule(ctx, w.people["ana"], project, approvalsBusiness.RuleInput{Status: "done", Who: "roles", Roles: bad}); err == nil {
				t.Errorf("a rule for roles %v was kept", bad)
			}
		}
		if err := move("ben", w.task, "done"); err != nil {
			t.Errorf("QA moves it to Done: %v", err)
		}
		if err := move("ana", w.task, "todo"); err != nil {
			t.Fatal(err)
		}
		// Ben the reporter isn't QA, and a reporter's floor (viewer) isn't
		// what the rule names.
		if code, out := call("ana", projectController.SetMemberRole, roleOf("ben"), map[string]any{"role": "custom:" + reporter.ID.String()}); code != http.StatusOK {
			t.Fatalf("Ana makes Ben a reporter: %d %s", code, out)
		}
		w.exec(`UPDATE work_roles SET adds = '{create_tasks,set_status}' WHERE id = $1`, reporter.ID)
		err := move("ben", w.task, "done")
		if r, ok := taskBusiness.RefusedStatus(err); !ok || r.Why != "Only the project's admins, Members and QA move tasks to Done." {
			t.Errorf("a reporter who may change status, moving it to Done: %v", err)
		}
		p := &dgraphStruct.DgraphProject{Uuid: w.project, Access: standing("ben").Access()}
		approvalsBusiness.MoveInto(ctx, w.people["ben"].String(), p)
		if may, set := p.Access.MoveInto["done"]; !set || may {
			t.Errorf("Ben's board offers Done: %v (set %v)", may, set)
		}
		if err := move("ana", w.task, "done"); err != nil {
			t.Errorf("the project's admin moves it to Done: %v", err)
		}
		if _, err := approvalsBusiness.SaveRule(ctx, w.people["ana"], project, approvalsBusiness.RuleInput{Status: "done", Who: "anyone"}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a changed role changes what its holders may, and their floor", func(t *testing.T) {
		if _, err := workRoleBusiness.Update(ctx, reporter.ID, workRoleBusiness.Input{Name: "Reporter", Adds: []string{"create_tasks", "comment"}}, w.people["wes"]); err != nil {
			t.Fatal(err)
		}
		rows, _ := roleModel.Roles(ctx, project)
		if rows[w.people["ben"]].Role != "commenter" {
			t.Errorf("a role that now comments gives its holders a commenter's row: %+v", rows[w.people["ben"]])
		}
		if s := standing("ben"); !s.Can(workAccess.NeedCreateTask) || !s.Can(workAccess.NeedComment) || s.CanOnTask(workAccess.NeedSetStatus, workAccess.TaskFacts{}) {
			t.Errorf("Reporter (create, comment): %+v", s)
		}
	})

	t.Run("a removed role leaves its holders their row's floor, never more", func(t *testing.T) {
		// Rules naming it: Done only it, In review members and it, Backlog it
		// and taken away (kept).
		for status, roles := range map[string][]string{"done": {reporter.ID.String()}, "inReview": {"member", reporter.ID.String()}, "backlog": {reporter.ID.String()}} {
			if _, err := approvalsBusiness.SaveRule(ctx, w.people["ana"], project, approvalsBusiness.RuleInput{Status: status, Who: "roles", Roles: roles}); err != nil {
				t.Fatalf("Ana keeps %s to %v: %v", status, roles, err)
			}
		}
		if err := approvalsBusiness.DeleteRule(ctx, w.people["ana"], project, "backlog"); err != nil {
			t.Fatal(err)
		}
		if err := workRoleBusiness.Remove(ctx, reporter.ID, w.people["wes"]); err != nil {
			t.Fatal(err)
		}
		// No rule names it any more, kept ones included; Done, which it
		// alone was let into, is its admins' again; In review keeps members,
		// and saves as it reads.
		var naming int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM status_rules WHERE $1 = ANY(roles)`, reporter.ID.String()).Scan(&naming); err != nil || naming != 0 {
			t.Errorf("%d rules still name the removed role (%v)", naming, err)
		}
		rules, _ := approvalsBusiness.ListRules(ctx, project)
		said := map[string]string{}
		for _, r := range rules {
			said[r.Status] = r.Who + ":" + strings.Join(r.Roles, ",")
			if r.Status == "inReview" {
				if _, err := approvalsBusiness.SaveRule(ctx, w.people["ana"], project, approvalsBusiness.RuleInput{Status: r.Status, Who: r.Who, Roles: r.Roles}); err != nil {
					t.Errorf("In review's rule, saved as it reads: %v", err)
				}
			}
		}
		if said["done"] != "admins:" || said["inReview"] != "roles:member" || said["backlog"] != "" {
			t.Errorf("the rules once the role is gone: %v", said)
		}
		for _, status := range []string{"done", "inReview"} {
			if _, err := approvalsBusiness.SaveRule(ctx, w.people["ana"], project, approvalsBusiness.RuleInput{Status: status, Who: "anyone"}); err != nil {
				t.Fatal(err)
			}
		}
		s := standing("ben")
		if s.Role != workAccess.RoleCommenter || s.Custom != "" || s.Can(workAccess.NeedCreateTask) || !s.Can(workAccess.NeedComment) {
			t.Errorf("Ben once the role is gone: %+v", s)
		}
		if code, out := call("ben", workRoleController.ListWorkRoles, nil, nil); strings.Contains(out, "Reporter") || code != http.StatusOK {
			t.Errorf("a removed role is still listed: %d %s", code, out)
		}
		// A built-in role takes the custom one off the row.
		if code, out := call("ana", projectController.SetMemberRole, roleOf("ben"), map[string]any{"role": "member"}); code != http.StatusOK {
			t.Fatalf("Ben a member again: %d %s", code, out)
		}
		var custom *uuid.UUID
		if err := w.env.PG.QueryRow(`SELECT custom_role_id FROM project_roles WHERE project_id = $1 AND user_id = $2`, project, w.people["ben"]).Scan(&custom); err != nil || custom != nil {
			t.Errorf("Ben's row still carries %v (%v)", custom, err)
		}
	})

	t.Run("through a token a custom role stays within a member", func(t *testing.T) {
		if code, out := call("ana", projectController.SetMemberRole, roleOf("ben"), map[string]any{"role": "custom:" + qa.ID.String()}); code != http.StatusOK {
			t.Fatalf("Ben QA again: %d %s", code, out)
		}
		c, _ := w.signedIn("ben")
		s, err := workAccess.Of(helpers.WithActsThroughToken(c), w.people["ben"].String(), &dgraphStruct.DgraphProject{Uuid: w.project, IsProjectMember: 1})
		if err != nil || !s.CanOnTask(workAccess.NeedSetStatus, workAccess.TaskFacts{}) || s.CanOnTask(workAccess.NeedSetContent, workAccess.TaskFacts{}) || s.Can(workAccess.NeedManage) {
			t.Errorf("QA through a token: %+v %v", s, err)
		}
	})
}
