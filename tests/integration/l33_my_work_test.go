//go:build integration

package integration_test

// linear-33 My work: the Assigned, Made and Following views of
// GET /user/assignedTaskList (?view=), and its Focus order (?sorting=focus).
// One query per view, the viewer's read rule (domain/Task MayRead,
// taskReaders.go:249) and taskread's hidden filter inside it, so rows and
// count agree.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	taskController "github.com/akashc777/OneCamp/controllers/Task"
	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/dgraph-io/dgo/v230/protos/api"
	"github.com/google/uuid"
)

// myWork is a view's rows (task uuids, in order), its count, each row's
// focus reason and lock (task_restricted), and the answer as it came.
type myWork struct {
	ids    []string
	count  int
	reason map[string]string
	locked map[string]bool
	raw    string
}

func (m myWork) has(id string) bool {
	for _, x := range m.ids {
		if x == id {
			return true
		}
	}
	return false
}

func (w *dg10World) myWork(who string, token bool, query string) myWork {
	w.t.Helper()
	code, body := w.call(who, token, userController.GetDgraphUserTaskList, http.MethodGet, "/?pageSize=50&pageIndex=0&"+query, nil, nil)
	if code != http.StatusOK {
		w.t.Fatalf("%s's My work %s: %d %s", who, query, code, body)
	}
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		w.t.Fatalf("My work answer: %v", err)
	}
	out := myWork{reason: map[string]string{}, locked: map[string]bool{}, count: -1, raw: body}
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			if rows, ok := x["user_tasks"].([]any); ok && out.count < 0 {
				out.count = 0
				if n, ok := x["user_task_count"].(float64); ok {
					out.count = int(n)
				}
				for _, r := range rows {
					if r, ok := r.(map[string]any); ok {
						id, _ := r["task_uuid"].(string)
						out.ids = append(out.ids, id)
						out.reason[id], _ = r["task_focus_reason"].(string)
						out.locked[id], _ = r["task_restricted"].(bool)
					}
				}
				return
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	if out.count < 0 {
		out.count = 0
	}
	return out
}

func (w *dg10World) follow(who, task, mode string) {
	w.t.Helper()
	w.exec(`INSERT INTO resource_follows (user_uuid, resource_kind, resource_uuid, mode, created_at, updated_at) VALUES ($1, 'task', $2, $3, NOW(), NOW())
	        ON CONFLICT (user_uuid, resource_kind, resource_uuid) DO UPDATE SET mode = EXCLUDED.mode`, w.people[who], w.tasks[task], mode)
}

// myWorkWorld: Ben is in Launch (p) only. Ana, who runs both, makes most
// tasks. "secret" is restricted and not Ben's; "gone" sits in a deleted
// project Ben is in.
func myWorkWorld(t *testing.T) *dg10World {
	w := newDG10World(t)
	integration.StubMqttClient(t)
	ben := map[string]any{"uid": w.uids["ben"]}
	w.taskAt("mine", "p", time.Time{}, time.Time{}, map[string]any{"task_created_by": ben}, "ben")
	w.taskAt("madeq", "q", time.Time{}, time.Time{}, map[string]any{"task_created_by": ben}, "cat")
	w.taskAt("assignedq", "q", time.Time{}, time.Time{}, nil, "ben")
	w.taskAt("open", "p", time.Time{}, time.Time{}, nil, "cat")
	w.taskAt("secret", "p", time.Time{}, time.Time{}, map[string]any{"task_created_by": map[string]any{"uid": w.uids["ana"]}}, "cat")
	w.taskAt("followq", "q", time.Time{}, time.Time{}, nil, "cat")
	w.exec(`INSERT INTO task_restrictions (task_id, project_id, restricted_by) VALUES ($1, $2, $3)`, w.tasks["secret"], w.p, w.people["ana"])
	gone := uuid.NewString()
	got := w.dg.Mutate(t, map[string]any{"uid": "_:r", "dgraph.type": "Project", "project_uuid": gone, "project_name": "Old",
		"project_deleted_at": time.Now().UTC().Format(time.RFC3339), "project_members": []map[string]any{{"uid": w.uids["ben"]}},
		"project_admins": []map[string]any{{"uid": w.uids["ana"]}}})
	w.uids["r"] = got["r"]
	w.dg.Mutate(t, map[string]any{"uid": w.uids["ben"], "user_projects": []map[string]any{{"uid": got["r"]}}})
	w.taskAt("gone", "p", time.Time{}, time.Time{}, map[string]any{"task_project": map[string]any{"uid": got["r"]}, "task_created_by": ben}, "ben")
	for _, task := range []string{"open", "secret", "followq", "gone"} {
		w.follow("ben", task, "all")
	}
	w.follow("ben", "mine", "none")
	return w
}

func TestMyWorkMadeListsOnlyWhatTheyReadNow(t *testing.T) {
	w := myWorkWorld(t)
	made := w.myWork("ben", false, "view=made")
	if !made.has(w.tasks["mine"]) || made.has(w.tasks["madeq"]) || made.has(w.tasks["gone"]) || made.count != len(made.ids) || made.count != 1 {
		t.Fatalf("Ben's Made: %v (count %d), want only mine", made.ids, made.count)
	}
}

func TestMyWorkFollowingSkipsUnreadable(t *testing.T) {
	w := myWorkWorld(t)
	f := w.myWork("ben", false, "view=following")
	if !f.has(w.tasks["open"]) || f.has(w.tasks["secret"]) || f.has(w.tasks["followq"]) || f.has(w.tasks["gone"]) || f.has(w.tasks["mine"]) || f.count != 1 {
		t.Fatalf("Ben's Following: %v (count %d), want only open", f.ids, f.count)
	}
}

// Main 21:3x 26 Nov: a task the viewer is kept from is absent from every
// view, rows and count alike; each view lists a task iff MayRead lets the
// viewer read it (the assignee keeps their own work out of the project).
func TestMyWorkKeptFromIsAbsentInEveryView(t *testing.T) {
	w := myWorkWorld(t)
	w.follow("ben", "assignedq", "all")
	want := map[string]map[string]bool{
		"assigned":  {"mine": true, "assignedq": true},
		"made":      {"mine": true},
		"following": {"open": true, "assignedq": true},
	}
	for view, in := range want {
		got := w.myWork("ben", false, "view="+view)
		for name, id := range w.tasks {
			if got.has(id) != in[name] {
				t.Errorf("%s: %s listed %v, want %v", view, name, got.has(id), in[name])
			}
		}
		if got.count != len(in) {
			t.Errorf("%s: count %d, want %d", view, got.count, len(in))
		}
	}
	// Ana runs Launch and Marketing: she reads the restricted task too.
	if f := w.myWork("ana", false, "view=assigned"); f.count != 0 {
		t.Errorf("Ana's Assigned: %v", f.ids)
	}
}

// A restricted task carries its lock (task_restricted, WA2b) in every view
// of My work and in Focus, for each of its people: Ana, who made it and runs
// Launch, in Made and Following; Cat, its assignee, in Assigned and Focus.
// An open task never carries it, and Ben, who is kept from it, reads the
// flag in no view (B347 lost the lock on all of them, WA2LOCK).
func TestMyWorkRestrictedCarriesItsLockInEveryView(t *testing.T) {
	w := myWorkWorld(t)
	w.follow("ana", "secret", "all")
	w.follow("ana", "open", "all")
	for _, c := range []struct{ who, query string }{
		{"ana", "view=made"}, {"ana", "view=following"}, {"cat", "view=assigned"}, {"cat", "view=assigned&sorting=focus"},
	} {
		got := w.myWork(c.who, false, c.query)
		if !got.has(w.tasks["secret"]) || !got.locked[w.tasks["secret"]] {
			t.Errorf("%s's %s lists the restricted task %v, locked %v:\n%s", c.who, c.query, got.has(w.tasks["secret"]), got.locked[w.tasks["secret"]], got.raw)
		}
		if !got.has(w.tasks["open"]) || got.locked[w.tasks["open"]] {
			t.Errorf("%s's %s lists the open task %v, locked %v", c.who, c.query, got.has(w.tasks["open"]), got.locked[w.tasks["open"]])
		}
	}
	for _, query := range []string{"view=assigned", "view=made", "view=following", "view=assigned&sorting=focus"} {
		if got := w.myWork("ben", false, query); strings.Contains(got.raw, "task_restricted") {
			t.Errorf("Ben's %s carries a lock, on a task he is kept from or one that is open:\n%s", query, got.raw)
		}
	}
}

// A task given to the person in a deleted project they aren't in (the
// assignee reads their own work wherever it is, so the read rule keeps it)
// is absent from every view, rows and count alike: the deleted project's own
// filter drops it, where "gone" is dropped as one of their projects.
func TestMyWorkDeletedProjectTheyAreNotInIsAbsentInEveryView(t *testing.T) {
	w := myWorkWorld(t)
	got := w.dg.Mutate(t, map[string]any{"uid": "_:closed", "dgraph.type": "Project", "project_uuid": uuid.NewString(), "project_name": "Closed",
		"project_deleted_at": time.Now().UTC().Format(time.RFC3339), "project_members": []map[string]any{{"uid": w.uids["ana"]}},
		"project_admins": []map[string]any{{"uid": w.uids["ana"]}}})
	w.taskAt("elsewhere", "p", time.Time{}, time.Time{}, map[string]any{"task_project": map[string]any{"uid": got["closed"]},
		"task_created_by": map[string]any{"uid": w.uids["ben"]}}, "ben")
	w.follow("ben", "elsewhere", "all")
	want := map[string]map[string]bool{
		"assigned":  {"mine": true, "assignedq": true},
		"made":      {"mine": true},
		"following": {"open": true},
	}
	for view, in := range want {
		got := w.myWork("ben", false, "view="+view)
		for name, id := range w.tasks {
			if got.has(id) != in[name] {
				t.Errorf("%s: %s listed %v, want %v", view, name, got.has(id), in[name])
			}
		}
		if got.count != len(in) {
			t.Errorf("%s: count %d, want %d", view, got.count, len(in))
		}
	}
}

func TestMyWorkTokenActsAsMember(t *testing.T) {
	w := myWorkWorld(t)
	for _, view := range []string{"assigned", "made", "following"} {
		bySession, byToken := w.myWork("ben", false, "view="+view), w.myWork("ben", true, "view="+view)
		if len(bySession.ids) != len(byToken.ids) || bySession.count != byToken.count {
			t.Errorf("%s: a token read %v, the session %v", view, byToken.ids, bySession.ids)
		}
	}
}

// Focus on the real graph: urgent, then one someone waits on (a reverse
// task_blocked_by edge, finish to start), then one in a current cycle.
func TestMyWorkFocusOnTheGraph(t *testing.T) {
	w := myWorkWorld(t)
	w.taskAt("urgent", "p", time.Time{}, time.Time{}, map[string]any{"task_priority": "urgent"}, "ben")
	w.taskAt("cycled", "p", time.Time{}, time.Time{}, nil, "ben")
	w.taskAt("waits", "p", time.Time{}, time.Time{}, nil, "cat", "mine")
	cycle := uuid.New()
	w.exec(`INSERT INTO project_cycles (id, project_uuid, number, name, starts_at, ends_at) VALUES ($1, $2, 1, 'Now', NOW() - interval '1 day', NOW() + interval '6 days')`, cycle, w.p)
	w.exec(`INSERT INTO task_cycles (task_uuid, cycle_id) VALUES ($1, $2)`, w.tasks["cycled"], cycle)
	f := w.myWork("ben", false, "view=assigned&sorting=focus")
	if len(f.ids) < 3 || f.ids[0] != w.tasks["urgent"] || f.ids[1] != w.tasks["mine"] || f.ids[2] != w.tasks["cycled"] {
		t.Fatalf("Ben's focus order %v, want urgent, mine, cycled first", f.ids)
	}
	if f.reason[w.tasks["urgent"]] != "urgent" || f.reason[w.tasks["mine"]] != "blocking" || f.reason[w.tasks["cycled"]] != "this_cycle" || f.count != len(f.ids) {
		t.Fatalf("reasons %v, count %d", f.reason, f.count)
	}
}

// BEHAVIOUR CHANGE (GO-L33 ruling 2): commenting on a task follows it; an
// unfollow (PUT /follows, mode none) is kept, so a later comment doesn't
// follow it again.
func TestMyWorkUnfollowStopsAutoFollow(t *testing.T) {
	w := myWorkWorld(t)
	comment := func() {
		t.Helper()
		if code, body := w.call("ben", false, taskController.CreateTaskComment, http.MethodPost, "/", nil,
			map[string]any{"task_uuid": w.tasks["followq"], "task_comment_body": "<p>On it</p>"}); code >= 300 {
			t.Logf("a comment Ben may not write: %d %s", code, body)
		}
		integration.Settle(t)
	}
	w.taskAt("talk", "p", time.Time{}, time.Time{}, nil, "cat")
	say := func() {
		t.Helper()
		if code, body := w.call("ben", false, taskController.CreateTaskComment, http.MethodPost, "/", nil,
			map[string]any{"task_uuid": w.tasks["talk"], "task_comment_body": "<p>Looks good</p>"}); code >= 300 {
			t.Fatalf("Ben's comment: %d %s", code, body)
		}
		integration.Settle(t)
	}
	say()
	if f := w.myWork("ben", false, "view=following"); !f.has(w.tasks["talk"]) {
		t.Fatalf("a comment didn't follow the task: %v", f.ids)
	}
	w.follow("ben", "talk", "none")
	say()
	if f := w.myWork("ben", false, "view=following"); f.has(w.tasks["talk"]) {
		t.Fatalf("a comment after an unfollow followed the task again: %v", f.ids)
	}
	// Nobody follows a task they may not read by commenting on it.
	comment()
	var n int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM resource_follows WHERE user_uuid = $1 AND resource_uuid = $2 AND mode <> 'all'`, w.people["ben"], w.tasks["followq"]).Scan(&n); err != nil || n != 0 {
		t.Fatalf("follow rows for an unreadable task: %d %v", n, err)
	}
}

// TestMyWorkFocusStoreCalls (GO-L33, the 7th check): Focus reads each view
// at what LIVE's My Tasks costs, whatever the number of rows: no per-row read.
// Each measured call follows the same call unmeasured, as storebudget_test.go
// measures, so what a running server keeps (prepared statements, caches) is
// warm. No task-read generation is put on ctx, as task_lists_pipelined_test.go
// measures LIVE's My Tasks, so the bounds compare like for like:
//   - Postgres trips at most myTasksTripsBudget (5,
//     tests/integration/task_lists_pipelined_test.go): the follows read rides
//     in the task-read decision's batch, so following costs what assigned and
//     made cost;
//   - graph calls at most 2: the one list query (domain/User/workView.go) and
//     the task-read decision's standing read (business/WorkAccess/restricted.go
//     hidden), which every LIVE task list pays for a not-let-in candidate.
//     Folding that read into the list's query is V-1658, for every task list.
func TestMyWorkFocusStoreCalls(t *testing.T) {
	w := myWorkWorld(t)
	for i := range 12 {
		w.taskAt("more"+string(rune('a'+i)), "p", time.Time{}, time.Time{}, nil, "ben")
	}
	const graphBound = 2
	calls := integration.CountStoreCalls(t, w.env, w.dg.Endpoint)
	for _, view := range []string{"assigned", "made", "following"} {
		w.measure = nil
		w.myWork("ben", false, "view="+view+"&sorting=focus")
		w.measure = calls
		f := w.myWork("ben", false, "view="+view+"&sorting=focus")
		if len(f.ids) == 0 {
			t.Fatalf("Ben's %s view is empty", view)
		}
		t.Logf("%s, focus, %d rows: %d graph calls, %d Postgres trips (%d statements)", view, len(f.ids), calls.Graph(), calls.Trips(), calls.Statements())
		if calls.Graph() > graphBound || calls.Trips() > myTasksTripsBudget {
			t.Errorf("%s: %d graph calls and %d Postgres trips, want at most %d and %d: %v", view, calls.Graph(), calls.Trips(), graphBound, myTasksTripsBudget, calls.Said())
		}
	}
}

// TestMyWorkMeasures (MYWORK_MEASURE=1, GO-L33's two measures): Focus's p95
// at 200 and 2,000 open tasks, and how long the @reverse alter on
// task_created_by takes on a 10,000-task graph (more than the demo seed
// writes), the way a self-hosted upgrade runs it once at boot.
func TestMyWorkMeasures(t *testing.T) {
	if os.Getenv("MYWORK_MEASURE") != "1" {
		t.Skip("a measure: MYWORK_MEASURE=1")
	}
	w := myWorkWorld(t)
	made := 0
	upTo := func(n int) {
		for made < n {
			var nodes []map[string]any
			for i := 0; i < 500 && made < n; i, made = i+1, made+1 {
				key := fmt.Sprintf("m%d", made)
				nodes = append(nodes, map[string]any{"uid": "_:" + key, "dgraph.type": "Task", "task_uuid": uuid.NewString(),
					"task_name": key, "task_status": "todo", "task_deleted_at": "0001-01-01T00:00:00Z",
					"task_created_at": time.Now().UTC().Format(time.RFC3339), "task_priority": []string{"urgent", "high", "low"}[made%3],
					"task_project": map[string]any{"uid": w.uids["p"]}, "task_created_by": map[string]any{"uid": w.uids["ana"]},
					"task_assignee": map[string]any{"uid": w.uids["ben"]}},
					map[string]any{"uid": w.uids["ben"], "user_tasks": []map[string]any{{"uid": "_:" + key}}})
			}
			w.dg.Mutate(t, nodes)
		}
	}
	for _, n := range []int{200, 2000} {
		upTo(n)
		w.myWork("ben", false, "view=assigned&sorting=focus")
		took := make([]time.Duration, 20)
		for i := range took {
			start := time.Now()
			if f := w.myWork("ben", false, "view=assigned&sorting=focus"); f.count < n {
				t.Fatalf("focus at %d open tasks counted %d", n, f.count)
			}
			took[i] = time.Since(start)
		}
		slices.Sort(took)
		t.Logf("MEASURE focus p95 at %d open tasks: %v (median %v)", n, took[18], took[10])
		if took[18] > 3*time.Second {
			t.Errorf("focus p95 at %d open tasks is %v, over the 3 s bound", n, took[18])
		}
	}
	upTo(10000)
	for _, schema := range []string{"task_created_by: uid .", "task_created_by: uid @reverse ."} {
		start := time.Now()
		if err := dgraphInit.DgraphClient.Alter(context.Background(), &api.Operation{Schema: schema}); err != nil {
			t.Fatalf("alter %q: %v", schema, err)
		}
		t.Logf("MEASURE alter %q on %d tasks: %v", schema, made, time.Since(start))
	}
	if mine := w.myWork("ana", false, "view=made"); mine.count < 10000 {
		t.Errorf("after the alter Ana's Made view counts %d, want the 10,000 made before it (the reverse index serves them)", mine.count)
	}
}
