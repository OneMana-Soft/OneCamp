//go:build integration
// +build integration

package integration_test

// The chat door (forms06): a message sent to a project's triage, beside
// "Make a task", against real Postgres 12 and Dgraph. Only one who may read
// the message sends it, only to a project that takes triage; it waits as
// asked by the message's author; the queue links back to the message only for
// a reader who may read it; an outsider reads nothing of the queue, not even a
// count; and the author, who can't read the project, is told only that it was
// taken up.
//
// Run: go test -tags=integration ./tests/integration/ -run TestTheChatDoor -v

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	triageController "github.com/akashc777/OneCamp/controllers/Triage"
)

func TestTheChatDoorSendsAMessageToTriage(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	// A private channel ana and cy are in: cy, on the team but not in the
	// Website project, asks for something there; ben, in the project, isn't
	// in the channel.
	channel, post := uuid.New(), uuid.New()
	w.exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'ops', true)`, channel)
	w.exec(`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, post, channel, w.people["cy"])
	zero := "0001-01-01T00:00:00Z"
	w.dg.Mutate(t, []map[string]any{{"uid": "_:ch", "dgraph.type": "Channel", "ch_uuid": channel.String(),
		"ch_name": "ops", "ch_private": true, "ch_deleted_at": zero,
		"ch_members": []map[string]any{{"uid": w.account("ana").UserDgraphInfo.Uid}, {"uid": w.account("cy").UserDgraphInfo.Uid}},
		"ch_posts": []map[string]any{{"uid": "_:post", "dgraph.type": "Post", "post_uuid": post.String(),
			"post_text": "<p>The printer on 3 is out of toner</p>", "post_deleted_at": zero,
			"post_created_at": time.Now().Add(-time.Hour).Format(time.RFC3339),
			"post_by":         map[string]any{"uid": w.account("cy").UserDgraphInfo.Uid}, "post_channel": map[string]any{"uid": "_:ch"}}}}})

	send := func(who string, id string) (int, string) {
		t.Helper()
		return w.jfCall(who, taskController.CreateTask, http.MethodPost, "/", nil, map[string]any{
			"task_project_uuid": w.project, "task_name": "Toner for the printer on 3",
			"task_send_to_triage": map[string]string{"kind": "post", "id": id},
		})
	}
	made := func() int { return w.count(`SELECT count(*) FROM triage_items WHERE project_uuid = $1`, w.project) }

	// Triage off: nothing is made, and the words say why.
	if code, body := send("ana", post.String()); code != http.StatusConflict || !strings.Contains(body, "doesn't take triage") {
		t.Fatalf("triage off: %d %s", code, body)
	}
	on, _ := json.Marshal(true)
	if _, err := policyBusiness.Admin.SetIn(ctx, policyBusiness.ProjectsTriage.Key, policyBusiness.Scope{Kind: policyBusiness.ScopeProject, ID: w.project}, on,
		policyBusiness.Changer{UserID: w.people["ana"], Email: "ana@acme.test"}); err != nil {
		t.Fatal(err)
	}

	// New task's list says Website takes triage.
	code, body := w.jfCall("ana", projectController.ProjectsForNewTask, http.MethodGet, "/", nil, nil)
	if code != http.StatusOK || !strings.Contains(body, `"project_triage":{"on":true}`) {
		t.Fatalf("the new-task list: %d %s", code, body)
	}

	// Ben may add tasks but may not read the message; a message that isn't
	// there reads the same. Neither makes anything.
	for _, c := range []struct{ who, id string }{{"ben", post.String()}, {"ana", uuid.NewString()}} {
		if code, body := send(c.who, c.id); code != http.StatusNotFound || !strings.Contains(body, "can't be sent to triage") || strings.Contains(body, "toner") {
			t.Errorf("%s sends %s: %d %s", c.who, c.id, code, body)
		}
	}
	if n := made(); n != 0 {
		t.Fatalf("a refused send made %d items", n)
	}

	// Ana may read it: the task waits, asked by cy, from the message.
	code, body = send("ana", post.String())
	if code != http.StatusOK || !strings.Contains(body, `"triage":true`) {
		t.Fatalf("ana sends: %d %s", code, body)
	}
	var source, requester, kind, msg string
	if err := w.env.PG.QueryRowContext(ctx, `SELECT source, requester_uuid::text, message_kind, message_id FROM triage_items WHERE project_uuid = $1`, w.project).
		Scan(&source, &requester, &kind, &msg); err != nil {
		t.Fatal(err)
	}
	if source != "chat" || requester != w.people["cy"].String() || kind != "post" || msg != post.String() {
		t.Fatalf("the item: %s %s %s %s", source, requester, kind, msg)
	}

	queue := func(who string) (int, string) {
		t.Helper()
		return w.jfCall(who, triageController.Queue, http.MethodGet, "/", map[string]string{"project_uuid": w.project}, nil)
	}
	// Ana reads the message it came from; ben, in the project but not the
	// channel, reads the request and nothing of the message.
	if code, body := queue("ana"); code != http.StatusOK || !strings.Contains(body, `"message":{"kind":"post","id":"`+post.String()+`","channel_id":"`+channel.String()+`"}`) {
		t.Errorf("ana's queue: %d %s", code, body)
	}
	if code, body := queue("ben"); code != http.StatusOK || !strings.Contains(body, "Toner for the printer") || strings.Contains(body, `"message"`) || strings.Contains(body, post.String()) {
		t.Errorf("ben's queue: %d %s", code, body)
	}
	// Eve, outside the project, reads nothing: no request, no count.
	if code, body := queue("eve"); code == http.StatusOK || strings.Contains(body, "Toner") || strings.Contains(body, `"requests"`) || strings.Contains(body, `"waiting"`) {
		t.Errorf("eve's queue: %d %s", code, body)
	}

	// Ana takes it up: cy, who can't read the task, is told only that.
	var task string
	if err := w.env.PG.QueryRowContext(ctx, `SELECT task_uuid::text FROM triage_items WHERE project_uuid = $1`, w.project).Scan(&task); err != nil {
		t.Fatal(err)
	}
	if code, body := w.jfCall("ana", triageController.Decide, http.MethodPost, "/", map[string]string{"task_uuid": task}, map[string]string{"decision": "accept"}); code != http.StatusOK {
		t.Fatalf("ana accepts: %d %s", code, body)
	}
	var data string
	if err := w.env.PG.QueryRowContext(ctx, `SELECT data::text FROM resource_notices WHERE user_uuid = $1 AND kind = 'work.triage.decided'`, w.people["cy"]).Scan(&data); err != nil {
		t.Fatalf("cy wasn't told: %v", err)
	}
	if strings.Contains(data, "Toner") || strings.Contains(data, "Website") {
		t.Errorf("cy's notice names what cy can't read: %s", data)
	}
}
