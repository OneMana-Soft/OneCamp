//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	"github.com/google/uuid"
)

// P3 (linear-45): a notice about one of the reader's open tasks is Priority
// while the task is due, holds someone else up, or is held up by a task they
// can see, with why, scored from the graph on every read of the feed.

type standingItem struct {
	ActivityType string `json:"activity_type"`
	Priority     string `json:"priority"`
	PriorityWhy  string `json:"priority_why"`
	Notice       *struct {
		ResourceUUID string `json:"resource_uuid"`
		CanOpen      bool   `json:"can_open"`
	} `json:"notice"`
}

// standings is who's feed's task notices, by task.
func (p *priorityAPI) standings(t *testing.T, who string) map[string]standingItem {
	t.Helper()
	code, body := p.call(t, who, http.MethodGet, "/activity/unified?notices=1&limit=50", "")
	var feed struct {
		Data struct {
			Activities []standingItem `json:"activities"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &feed) != nil {
		t.Fatalf("%s's feed: %d %s", who, code, body)
	}
	out := map[string]standingItem{}
	for _, it := range feed.Data.Activities {
		if it.ActivityType == "NOTICE" && it.Notice != nil {
			out[it.Notice.ResourceUUID] = it
		}
	}
	return out
}

// uidOf is the graph uid of the node whose pred is value.
func (p *priorityAPI) uidOf(t *testing.T, pred, value string) string {
	t.Helper()
	raw := p.w.dg.Query(t, fmt.Sprintf(`{ n(func: eq(%s, %q)) { uid } }`, pred, value))
	var out struct {
		N []struct {
			UID string `json:"uid"`
		} `json:"n"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.N) != 1 {
		t.Fatalf("uid of %s %s: %v %s", pred, value, err, raw)
	}
	return out.N[0].UID
}

func TestATaskNoticeIsPriorityWhileItsTaskStands(t *testing.T) {
	p := newPriorityAPI(t)
	w := p.w
	live := "0001-01-01T00:00:00Z"
	website := p.uidOf(t, "project_uuid", w.project)
	ana, ben, cy := p.uidOf(t, "user_uuid", w.people["ana"].String()), p.uidOf(t, "user_uuid", w.people["ben"].String()), p.uidOf(t, "user_uuid", w.people["cy"].String())
	yesterday := time.Now().UTC().Add(-26 * time.Hour).Format(time.RFC3339)

	ids := map[string]string{}
	for _, k := range []string{"due", "blocks", "waiter", "blocked", "holder", "done", "stuck", "vault", "calm"} {
		ids[k] = uuid.NewString()
		w.exec(`INSERT INTO tasks (id, project_id, created_by) VALUES ($1, $2, $3)`, ids[k], w.project, w.people["ana"])
	}
	// The vault is restricted: ben, a member but not its project's admin, its
	// assignee or its creator, can't read it.
	w.exec(`INSERT INTO task_restrictions (task_id, project_id, restricted_by) VALUES ($1, $2, $3)`, ids["vault"], w.project, w.people["ana"])

	task := func(k, status, assignee string, extra map[string]any) map[string]any {
		n := map[string]any{"uid": "_:" + k, "dgraph.type": "Task", "task_uuid": ids[k], "task_name": "Standing " + k, "task_status": status,
			"task_deleted_at": live, "task_project": map[string]any{"uid": website}, "task_created_by": map[string]any{"uid": ana},
			"task_assignee": map[string]any{"uid": assignee}}
		for key, v := range extra {
			n[key] = v
		}
		return n
	}
	on := func(k string) []map[string]any { return []map[string]any{{"uid": "_:" + k}} }
	tasks := []map[string]any{
		task("due", "todo", ben, map[string]any{"task_due_date": yesterday}),
		task("blocks", "todo", ben, nil),
		task("waiter", "todo", cy, map[string]any{"task_blocked_by": on("blocks")}),
		task("blocked", "todo", ben, map[string]any{"task_blocked_by": on("holder")}),
		task("holder", "inProgress", cy, nil),
		task("done", "done", ben, map[string]any{"task_due_date": yesterday}),
		task("stuck", "todo", ben, map[string]any{"task_blocked_by": on("vault")}),
		task("vault", "todo", cy, nil),
		task("calm", "todo", ben, nil),
	}
	w.dg.Mutate(t, []map[string]any{{"uid": website, "project_tasks": tasks}})

	for i, k := range []string{"due", "blocks", "blocked", "done", "stuck", "calm"} {
		w.exec(`INSERT INTO resource_notices (id, user_uuid, kind, resource_kind, resource_uuid, actor_uuid, reason, dedup_key, created_at)
			VALUES ($1, $2, 'work.rule', 'task', $3, $4, 'follower', $5, NOW() - make_interval(mins => $6))`,
			uuid.New(), w.people["ben"], ids[k], w.people["ana"], "p3-standing-"+ids[k], i+1)
	}

	got := p.standings(t, "ben")
	for k, want := range map[string]string{"due": "high/due", "blocks": "high/blocks", "blocked": "high/blocked",
		"done": "normal/", "stuck": "normal/", "calm": "normal/"} {
		it, ok := got[ids[k]]
		if !ok || !it.Notice.CanOpen {
			t.Fatalf("ben's feed has no openable notice about the %s task (listed %v)", k, ok)
		}
		if it.Priority+"/"+it.PriorityWhy != want {
			t.Errorf("ben's notice about the %s task reads %q why %q; want %s", k, it.Priority, it.PriorityWhy, want)
		}
	}

	// Done now: it leaves Priority on the next read.
	w.dg.Mutate(t, []map[string]any{{"uid": p.uidOf(t, "task_uuid", ids["due"]), "task_status": "done"}})
	if it := p.standings(t, "ben")[ids["due"]]; it.Priority != "normal" || it.PriorityWhy != "" {
		t.Errorf("once done, ben's notice about it reads %q why %q; want normal, no why", it.Priority, it.PriorityWhy)
	}
}

// Every delete is soft: archiving or deleting a project leaves its tasks live
// and open, so how a task stands reads its project's deletion time too, as
// every live read does (dgraphquery.Live: zero is live). Three projects each
// hold ben's open task due yesterday and his task that holds cy up: the one
// archived through the app's path and the one deleted raise neither; the live
// one, its deletion time stored as zero as the create path writes it, raises
// both. A task in a deleted project holds nobody up, and one in an archived
// project waits on nobody.
func TestATaskInAnArchivedProjectLeavesPriority(t *testing.T) {
	p := newPriorityAPI(t)
	w := p.w
	ctx := context.Background()
	zero := "0001-01-01T00:00:00Z"
	website := p.uidOf(t, "project_uuid", w.project)
	ana, ben, cy := p.uidOf(t, "user_uuid", w.people["ana"].String()), p.uidOf(t, "user_uuid", w.people["ben"].String()), p.uidOf(t, "user_uuid", w.people["cy"].String())
	yesterday := time.Now().UTC().Add(-26 * time.Hour).Format(time.RFC3339)

	ids := map[string]string{}
	for _, k := range []string{"archDue", "archBlocks", "archWaiter", "delDue", "delBlocks", "delWaiter", "liveDue", "liveBlocks", "liveWaiter", "liveStalled", "liveFree"} {
		ids[k] = uuid.NewString()
		w.exec(`INSERT INTO tasks (id, project_id, created_by) VALUES ($1, $2, $3)`, ids[k], w.project, w.people["ana"])
	}
	task := func(k, project, assignee string, extra map[string]any) map[string]any {
		n := map[string]any{"uid": "_:" + k, "dgraph.type": "Task", "task_uuid": ids[k], "task_name": "Kept " + k, "task_status": "todo",
			"task_deleted_at": zero, "task_project": map[string]any{"uid": project}, "task_created_by": map[string]any{"uid": ana},
			"task_assignee": map[string]any{"uid": assignee}}
		for key, v := range extra {
			n[key] = v
		}
		return n
	}
	on := func(ks ...string) []map[string]any {
		out := []map[string]any{}
		for _, k := range ks {
			out = append(out, map[string]any{"uid": "_:" + k})
		}
		return out
	}
	due := map[string]any{"task_due_date": yesterday}
	project := func(k, deletedAt string, tasks ...map[string]any) map[string]any {
		return map[string]any{"uid": "_:" + k, "dgraph.type": "Project", "project_uuid": uuid.NewString(), "project_name": "Kept " + k,
			"project_deleted_at": deletedAt, "project_tasks": tasks}
	}
	w.dg.Mutate(t, []map[string]any{
		// website is archived below, through the app's path.
		{"uid": website, "project_tasks": []map[string]any{
			task("archDue", website, ben, due),
			task("archBlocks", website, ben, nil),
			// archWaiter waits on liveFree too: the only task that does.
			task("archWaiter", website, cy, map[string]any{"task_blocked_by": on("archBlocks", "liveFree")}),
		}},
		project("deleted", yesterday,
			task("delDue", "_:deleted", ben, due),
			task("delBlocks", "_:deleted", ben, nil),
			task("delWaiter", "_:deleted", cy, map[string]any{"task_blocked_by": on("delBlocks")}),
		),
		project("live", zero,
			task("liveDue", "_:live", ben, due),
			task("liveBlocks", "_:live", ben, nil),
			task("liveWaiter", "_:live", cy, map[string]any{"task_blocked_by": on("liveBlocks")}),
			// liveStalled is held up only by a task in the deleted project.
			task("liveStalled", "_:live", ben, map[string]any{"task_blocked_by": on("delBlocks")}),
			task("liveFree", "_:live", ben, nil),
		),
	})
	info, err := projectBusiness.GetDgraphProjectInfoAndTeamAdminFlag(ctx, w.project, ana)
	if err != nil || info == nil {
		t.Fatalf("read the website project: %v", err)
	}
	if err := projectBusiness.ArchiveProjectByProjectUUID(ctx, uuid.MustParse(w.project), info); err != nil {
		t.Fatalf("archive the website project: %v", err)
	}

	want := map[string]string{
		"archDue": "normal/", "archBlocks": "normal/", "delDue": "normal/", "delBlocks": "normal/",
		"liveDue": "high/due", "liveBlocks": "high/blocks", "liveStalled": "normal/", "liveFree": "normal/",
	}
	i := 0
	for k := range want {
		i++
		w.exec(`INSERT INTO resource_notices (id, user_uuid, kind, resource_kind, resource_uuid, actor_uuid, reason, dedup_key, created_at)
			VALUES ($1, $2, 'work.rule', 'task', $3, $4, 'follower', $5, NOW() - make_interval(mins => $6))`,
			uuid.New(), w.people["ben"], ids[k], w.people["ana"], "p3-kept-"+ids[k], i)
	}
	got := p.standings(t, "ben")
	for k, want := range want {
		it, ok := got[ids[k]]
		if !ok || !it.Notice.CanOpen {
			t.Fatalf("ben's feed has no openable notice about the %s task (listed %v)", k, ok)
		}
		if it.Priority+"/"+it.PriorityWhy != want {
			t.Errorf("ben's notice about the %s task reads %q why %q; want %s", k, it.Priority, it.PriorityWhy, want)
		}
	}
}
