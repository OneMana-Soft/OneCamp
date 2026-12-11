package Domain

import (
	"strings"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// focusTask is a task with only what Focus reads.
func focusTask(id, priority, sla string, blocking uint32) *dgraphStruct.DgraphTask {
	t := &dgraphStruct.DgraphTask{Uuid: id, Priority: priority, BlockingOpen: blocking}
	if sla != "" {
		t.SLA = &dgraphStruct.TaskSLA{State: sla}
	}
	return t
}

func focusOrder(tasks []*dgraphStruct.DgraphTask) string {
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.Uuid)
	}
	return strings.Join(ids, ",")
}

// linear-33: what to do first is urgent, then an SLA at risk (or already
// breached), then a task someone waits on, then one in a current cycle, then
// the rest.
func TestFocusOrderUrgentSLABlockingCycleRest(t *testing.T) {
	tasks := []*dgraphStruct.DgraphTask{
		focusTask("rest", "low", "", 0),
		focusTask("cycle", "", "on_track", 0),
		focusTask("blocking", "high", "", 2),
		focusTask("risk", "", "at_risk", 0),
		focusTask("urgent", "urgent", "", 0),
		focusTask("breached", "", "breached", 0),
	}
	SortFocus(tasks, map[string]bool{"cycle": true})
	if got, want := focusOrder(tasks), "urgent,risk,breached,blocking,cycle,rest"; got != want {
		t.Fatalf("focus order %s, want %s", got, want)
	}
}

// Ties keep the order the list came in (its own sort), so Focus never
// shuffles tasks that are equally pressing.
func TestFocusTiesKeepTheListOrder(t *testing.T) {
	tasks := []*dgraphStruct.DgraphTask{
		focusTask("r1", "", "", 0), focusTask("u1", "urgent", "", 0), focusTask("r2", "", "", 0),
		focusTask("u2", "urgent", "", 0), focusTask("r3", "", "met", 0),
	}
	SortFocus(tasks, nil)
	if got, want := focusOrder(tasks), "u1,u2,r1,r2,r3"; got != want {
		t.Fatalf("focus order %s, want %s", got, want)
	}
}

// The one reason a row shows is the first rule it meets; the rest show none.
func TestFocusReasonIsTheFirstRuleMet(t *testing.T) {
	cases := []struct {
		task    *dgraphStruct.DgraphTask
		inCycle bool
		want    string
	}{
		{focusTask("a", "urgent", "at_risk", 3), true, FocusUrgent},
		{focusTask("b", "high", "breached", 3), true, FocusSLA},
		{focusTask("c", "", "on_track", 1), true, FocusBlocking},
		{focusTask("d", "", "", 0), true, FocusCycle},
		{focusTask("e", "", "met", 0), false, ""},
	}
	for _, c := range cases {
		cycle := map[string]bool{}
		if c.inCycle {
			cycle[c.task.Uuid] = true
		}
		SortFocus([]*dgraphStruct.DgraphTask{c.task}, cycle)
		if c.task.FocusReason != c.want {
			t.Errorf("%s: reason %q, want %q", c.task.Uuid, c.task.FocusReason, c.want)
		}
	}
	// A task the reader sees only as restricted (a stub) carries no reason.
	stub := focusTask("s", "urgent", "", 0)
	stub.Hidden = true
	SortFocus([]*dgraphStruct.DgraphTask{stub}, nil)
	if stub.FocusReason != "" {
		t.Errorf("a stub's reason %q, want none", stub.FocusReason)
	}
}
