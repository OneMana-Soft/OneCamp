package domain

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/taskread"
)

// A restricted task the reader may see carries its lock (task_restricted,
// WA2b) in every view of My work, a page or all of it, scoped or not, as it
// did before My work read through dgexec (B347, linear-33): the lock is set
// only by taskread's walk of the rows read (Keep), never by the query's
// filter (Fill), so a read that skips the walk shows the task without it.
// An open task never carries it, and one the reader is kept from never
// shows, whatever the graph answers.
func TestMyWorkMarksTheLockInEveryView(t *testing.T) {
	const (
		reader = "5f0c7a3e-8d21-4b6a-9c0e-1a2b3c4d5e6f"
		locked = "0b8e3a5c-1f00-4c1e-9a43-2f6d7c1b9e01"
		hidden = "7d1e2f30-4a5b-4c6d-8e9f-a0b1c2d3e4f5"
		open   = "c3d4e5f6-a7b8-4c9d-8e0f-1a2b3c4d5e6f"
	)
	wasDecide, wasWaiting, wasRead, wasSnapshot := taskread.Decide, taskread.Waiting, readWork, inSnapshot
	t.Cleanup(func() {
		taskread.Decide, taskread.Waiting, readWork, inSnapshot = wasDecide, wasWaiting, wasRead, wasSnapshot
	})
	taskread.Decide = func(_ context.Context, who string) (map[string]bool, error) {
		if who != reader {
			t.Errorf("decided for %q, want the reader %q", who, reader)
		}
		return map[string]bool{locked: false, hidden: true}, nil
	}
	taskread.Waiting = nil
	reads, snapshots := 0, 0
	readWork = func(_ context.Context, _ *dgexec.Txn, q string, _ map[string]string) (workAnswer, error) {
		reads++
		if !strings.Contains(q, hidden) {
			t.Errorf("the query leaves room for nothing hidden:\n%s", q)
		}
		a := workAnswer{Tasks: []*dgraphStruct.DgraphTask{{Uuid: locked}, {Uuid: hidden}, {Uuid: open}}}
		a.Count = append(a.Count, struct {
			Count uint64 `json:"count"`
		}{Count: 3})
		return a, nil
	}
	inSnapshot = func(ctx context.Context, fn func(tx *dgexec.Txn) error) error {
		snapshots++
		return fn(nil)
	}
	ctx := taskread.ActingFor(context.Background(), reader)
	for _, scoped := range []bool{true, false} {
		for _, view := range []WorkView{WorkAssigned, WorkMade, WorkFollowing} {
			for _, all := range []bool{false, true} {
				reads, snapshots = 0, 0
				u, err := GetDgraphUserWorkList(ctx, view, []string{locked, hidden, open}, reader, "0x1", "", "", 50, 0, all, scoped)
				if err != nil {
					t.Fatalf("%s (all %v, scoped %v): %v", view, all, scoped, err)
				}
				if reads == 0 || (snapshots == 1) != all {
					t.Fatalf("%s (all %v, scoped %v): %d reads in %d snapshots, the test missed the read it means", view, all, scoped, reads, snapshots)
				}
				got := map[string]bool{}
				for _, task := range u.Tasks {
					got[task.Uuid] = task.Restricted
				}
				if lock, ok := got[locked]; !ok || !lock {
					t.Errorf("%s (all %v, scoped %v): the restricted task the reader may see is listed %v without its lock (%v)", view, all, scoped, ok, got)
				}
				if lock, ok := got[open]; !ok || lock {
					t.Errorf("%s (all %v, scoped %v): the open task is listed %v, locked %v", view, all, scoped, ok, lock)
				}
				if _, ok := got[hidden]; ok {
					t.Errorf("%s (all %v, scoped %v): lists a task the reader is kept from", view, all, scoped)
				}
			}
		}
	}
}

// My work's views: assigned (the default), made and following; anything else
// is refused rather than read as assigned.
func TestMyWorkUnknownViewIs400(t *testing.T) {
	for in, want := range map[string]WorkView{"": WorkAssigned, "assigned": WorkAssigned, "made": WorkMade, "following": WorkFollowing} {
		got, err := ParseWorkView(in)
		if err != nil || got != want {
			t.Errorf("ParseWorkView(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"Made", "subscribed", "all", "assigned "} {
		if _, err := ParseWorkView(in); !errors.Is(err, ErrUnknownWorkView) {
			t.Errorf("ParseWorkView(%q): %v, want ErrUnknownWorkView", in, err)
		}
	}
}

// Each view roots the one list query at its own edge and nothing else
// changes: the same fields, filters and order follow.
func TestMyWorkViewsShareOneQuery(t *testing.T) {
	texts := map[WorkView]string{}
	for _, v := range []WorkView{WorkAssigned, WorkMade, WorkFollowing} {
		texts[v] = workListQuery(v, `"0b8e3a5c-1f00-4c1e-9a43-2f6d7c1b9e01"`, "", "orderdesc: task_created_at", "first: 50, offset: 0", true)
	}
	roots := map[WorkView]string{WorkAssigned: "user_tasks {", WorkMade: "~task_created_by {", WorkFollowing: "eq(task_uuid, [\"0b8e3a5c"}
	for v, root := range roots {
		if !strings.Contains(texts[v], root) {
			t.Errorf("%s isn't rooted at %q", v, root)
		}
		rest := strings.SplitN(texts[v], "user_task_count(", 2)
		base := strings.SplitN(texts[WorkAssigned], "user_task_count(", 2)
		if len(rest) != 2 || len(base) != 2 || rest[1] != base[1] {
			t.Errorf("%s's count and rows differ from assigned's: the views must share one text", v)
		}
		// The viewer's read rule (MayRead) is in the query, for rows and count.
		if strings.Count(texts[v], "uid_in(task_assignee, $userDgraphUID)") < 2 {
			t.Errorf("%s doesn't filter rows and count by the viewer's projects", v)
		}
	}
	// The legacy read (no viewer scope) keeps today's text: no read rule.
	if legacy := workListQuery(WorkAssigned, "", "", "orderdesc: task_created_at", "first: 50, offset: 0", false); strings.Contains(legacy, "uid_in(task_assignee") {
		t.Errorf("an unscoped read carries the viewer rule")
	}
}

// Every root of the list reads live rows only (softDeleteReadGuard rule a):
// the person whose list it is ($id) is a live one, in every view and scoped
// or not, and the following view's tasks are live ones from the root on.
func TestMyWorkRootsAreLive(t *testing.T) {
	person := `var(func: eq(user_uuid, $id)) @filter(` + dgraphquery.Live("user_deleted_at") + `)`
	for _, scoped := range []bool{true, false} {
		for _, v := range []WorkView{WorkAssigned, WorkMade, WorkFollowing} {
			q := workListQuery(v, `"0b8e3a5c-1f00-4c1e-9a43-2f6d7c1b9e01"`, "", "orderdesc: task_created_at", "first: 50, offset: 0", scoped)
			if n := strings.Count(q, "func: eq(user_uuid,"); n != 1 || !strings.Contains(q, person) {
				t.Errorf("%s (scoped %v): the person is read %d times, want once and live only:\n%s", v, scoped, n, q)
			}
		}
	}
	q := workListQuery(WorkFollowing, `"0b8e3a5c-1f00-4c1e-9a43-2f6d7c1b9e01"`, "", "orderdesc: task_created_at", "first: 50, offset: 0", true)
	if !strings.Contains(q, `eq(task_uuid, ["0b8e3a5c-1f00-4c1e-9a43-2f6d7c1b9e01"])) @filter(`+dgraphquery.Live("task_deleted_at")+`)`) {
		t.Errorf("the following view's root reads deleted tasks:\n%s", q)
	}
}
