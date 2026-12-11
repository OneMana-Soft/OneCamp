//go:build integration

package integration_test

// linear-33 follows: being mentioned follows a task by one rule wherever the
// mention is written, and nothing deleted is ever followed.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	followBusiness "github.com/akashc777/OneCamp/business/Follow"
	followController "github.com/akashc777/OneCamp/controllers/Follow"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// followMode is who's follow on the task: its mode, "" for no row.
func (w *dg10World) followMode(who, taskUUID string) string {
	w.t.Helper()
	var mode string
	err := w.env.PG.QueryRow(`SELECT mode FROM resource_follows WHERE user_uuid = $1 AND resource_kind = 'task' AND resource_uuid = $2`, w.people[who], taskUUID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		w.t.Fatalf("%s's follow on %s: %v", who, taskUUID, err)
	}
	return mode
}

// mention is a chip naming who, as the editor writes it.
func (w *dg10World) mention(who string) string {
	return fmt.Sprintf(`<span data-type="mention" data-id="%s@%s">@%s</span>`, w.people[who], w.uids[who], who)
}

// Being mentioned follows a task by one rule wherever the mention is written
// (a new comment, a save of its description, an edit of a comment, a new
// task's description): whoever a save newly names who may read the task now
// follows it with "mentions", told of the mention or not. Ben muted Launch,
// so he is told of nothing there; Cat cleared her follow after she was told
// once, so a second mention isn't told again. Both follow. Ben, outside
// Marketing, never follows its task, however he is named, and an edit of a
// comment naming him there is refused.
func TestMyWorkMentionFollowsEveryReaderNamed(t *testing.T) {
	w := myWorkWorld(t)
	w.exec(`INSERT INTO users_project_notification (user_id, project_id, notification_type) VALUES ($1, $2, 'block')`, w.people["ben"], w.p)
	w.taskAt("brief", "p", time.Time{}, time.Time{}, nil, "")
	w.taskAt("notes", "p", time.Time{}, time.Time{}, nil, "")
	ok := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, code, body)
		}
		integration.Settle(t)
	}
	describe := func(task, project, html string) (int, string) {
		t.Helper()
		code, body := w.call("ana", false, taskController.UpdateTaskDesc, http.MethodPost, "/", nil,
			map[string]any{"task_uuid": w.tasks[task], "task_project_uuid": project, "task_description": html})
		integration.Settle(t)
		return code, body
	}
	comment := func(task string) string {
		t.Helper()
		code, body := w.call("ana", false, taskController.CreateTaskComment, http.MethodPost, "/", nil,
			map[string]any{"task_uuid": w.tasks[task], "task_comment_body": "<p>Draft</p>"})
		ok("Ana's comment on "+task, code, body)
		var out struct {
			Data struct {
				ID string `json:"comment_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.Data.ID == "" {
			t.Fatalf("a comment's id: %v %s", err, body)
		}
		return out.Data.ID
	}
	edit := func(task, id, html string) (int, string) {
		t.Helper()
		code, body := w.call("ana", false, taskController.UpdateTaskCommentBody, http.MethodPost, "/", nil,
			map[string]any{"task_comment_uuid": id, "task_uuid": w.tasks[task], "task_comment_body": html})
		integration.Settle(t)
		return code, body
	}
	clear := func(who, task string) {
		t.Helper()
		code, body := w.call(who, false, followController.ClearFollow, http.MethodDelete, "/?resource_kind=task&resource_uuid="+w.tasks[task], nil, nil)
		if code != http.StatusOK || w.followMode(who, w.tasks[task]) != "" {
			t.Fatalf("%s clearing their follow on %s: %d %s", who, task, code, body)
		}
	}
	want := func(path, who, task, mode string) {
		t.Helper()
		if got := w.followMode(who, w.tasks[task]); got != mode {
			t.Errorf("%s: %s's follow on %s is %q, want %q", path, who, task, got, mode)
		}
	}

	// A save of the description.
	code, body := describe("brief", w.p, "<p>Scope "+w.mention("ben")+" "+w.mention("cat")+"</p>")
	ok("the brief's description", code, body)
	want("a description naming Ben, who muted Launch", "ben", "brief", "mentions")
	want("a description naming Cat", "cat", "brief", "mentions")
	clear("cat", "brief")
	code, body = describe("brief", w.p, "<p>Scope "+w.mention("ben")+"</p>")
	ok("the brief without Cat", code, body)
	code, body = describe("brief", w.p, "<p>Scope "+w.mention("ben")+" "+w.mention("cat")+"</p>")
	ok("the brief naming Cat again", code, body)
	want("a description naming Cat again, told once already", "cat", "brief", "mentions")

	// An edit of a comment.
	id := comment("notes")
	code, body = edit("notes", id, "<p>Draft "+w.mention("ben")+" "+w.mention("cat")+"</p>")
	ok("the comment's edit", code, body)
	want("a comment's edit naming Ben, who muted Launch", "ben", "notes", "mentions")
	want("a comment's edit naming Cat", "cat", "notes", "mentions")
	clear("cat", "notes")
	code, body = edit("notes", id, "<p>Draft "+w.mention("ben")+"</p>")
	ok("the comment without Cat", code, body)
	code, body = edit("notes", id, "<p>Draft "+w.mention("ben")+" "+w.mention("cat")+"</p>")
	ok("the comment naming Cat again", code, body)
	want("a comment's edit naming Cat again, told once already", "cat", "notes", "mentions")

	// A new task whose description names someone. Its notices go out after
	// the answer, so the follow is waited for.
	code, body = w.call("ana", false, taskController.CreateTask, http.MethodPost, "/", nil,
		map[string]any{"task_project_uuid": w.p, "task_name": "Venue", "task_description": "<p>Book it " + w.mention("ben") + "</p>"})
	ok("Ana's new task", code, body)
	var made struct {
		Data struct {
			ID string `json:"task_uuid"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &made); err != nil || made.Data.ID == "" {
		t.Fatalf("the new task's id: %v %s", err, body)
	}
	w.tasks["venue"] = made.Data.ID
	within(20*time.Second, func() bool { return w.followMode("ben", made.Data.ID) == "mentions" })
	want("a new task's description naming Ben, who muted Launch", "ben", "venue", "mentions")

	// Someone who may not read the task: Ben isn't in Marketing.
	if code, body := describe("madeq", w.q, "<p>Plan "+w.mention("ben")+"</p>"); code != http.StatusOK {
		t.Logf("a description naming Ben in Marketing: %d %s", code, body)
	}
	want("a description naming Ben, who may not read it", "ben", "madeq", "")
	qid := comment("madeq")
	code, body = edit("madeq", qid, "<p>Draft "+w.mention("ben")+"</p>")
	var refused struct {
		Msg string `json:"msg"`
	}
	_ = json.Unmarshal([]byte(body), &refused)
	if code != http.StatusBadRequest || !strings.HasPrefix(refused.Msg, "ben isn't in this project") {
		t.Errorf("a comment's edit naming Ben, who may not read it, is refused with 400 \"ben isn't in this project...\": got %d %s", code, body)
	}
}

// A follow on something deleted is never written. PUT /follows on a deleted
// task, or on a task in a deleted project, answers 404, as one that isn't
// there does, and taking part in it (a comment, a mention: AutoFollowTask,
// which every one of them calls) follows it for nobody. A live task in a live
// project is followed both ways.
func TestMyWorkNoFollowOnDeletedWork(t *testing.T) {
	w := myWorkWorld(t)
	w.taskAt("dropped", "p", time.Time{}, time.Time{}, map[string]any{"task_deleted_at": time.Now().UTC().Format(time.RFC3339)}, "ben")
	w.tasks["missing"] = uuid.NewString()
	put := func(task string) (int, string) {
		t.Helper()
		return w.call("ben", false, followController.SetFollow, http.MethodPut, "/", nil,
			map[string]any{"resource_kind": "task", "resource_uuid": w.tasks[task], "mode": "mentions"})
	}
	ana := w.people["ana"].String()
	for _, task := range []string{"missing", "dropped", "gone"} {
		if code, body := put(task); code != http.StatusNotFound {
			t.Errorf("Ben following %s: %d %s, want 404", task, code, body)
		}
		followBusiness.AutoFollowTask(context.Background(), w.tasks[task], map[string]string{ana: followBusiness.ModeMentions})
		if mode := w.followMode("ana", w.tasks[task]); mode != "" {
			t.Errorf("Ana named in %s: followed it (%q)", task, mode)
		}
	}
	if mode := w.followMode("ben", w.tasks["dropped"]); mode != "" {
		t.Errorf("Ben's follow on the deleted task: %q", mode)
	}
	if code, body := put("open"); code != http.StatusOK || w.followMode("ben", w.tasks["open"]) != "mentions" {
		t.Errorf("Ben following a live task: %d %s", code, body)
	}
	followBusiness.AutoFollowTask(context.Background(), w.tasks["open"], map[string]string{ana: followBusiness.ModeMentions})
	if mode := w.followMode("ana", w.tasks["open"]); mode != "mentions" {
		t.Errorf("Ana named in a live task: follow %q, want mentions", mode)
	}
}
