package Domain

import (
	"sort"
	"strings"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// My work's focus order (linear-33): one list that says what to do first,
// from facts the task already carries. The reasons, in the order they rank.
const (
	FocusUrgent   = "urgent"
	FocusSLA      = "sla_at_risk"
	FocusBlocking = "blocking"
	FocusCycle    = "this_cycle"
)

// focusRanks is each reason's place; a task meeting none comes after them.
var focusRanks = map[string]int{FocusUrgent: 0, FocusSLA: 1, FocusBlocking: 2, FocusCycle: 3, "": 4}

// focusReason is the first rule the task meets: urgent; its SLA at risk or
// already breached (as laid for its reader, business/SLA); open tasks waiting
// on it (TASK_BLOCKING_OPEN); in a current cycle (inCycle). A task the reader
// sees only as restricted (a stub) meets none. Pure.
func focusReason(t *dgraphStruct.DgraphTask, inCycle bool) string {
	switch {
	case t.Hidden:
		return ""
	case t.Priority == dgraphStruct.TASK_PRIORITY_URGENT:
		return FocusUrgent
	case t.SLA != nil && (t.SLA.State == "at_risk" || t.SLA.State == "breached"):
		return FocusSLA
	case t.BlockingOpen > 0:
		return FocusBlocking
	case inCycle:
		return FocusCycle
	}
	return ""
}

// SortFocus sets each task's FocusReason and orders tasks by it, keeping the
// order they came in among equals (the list's own sort). inCycle is the tasks
// in a current cycle, by task uuid in any case. Pure.
func SortFocus(tasks []*dgraphStruct.DgraphTask, inCycle map[string]bool) {
	for _, t := range tasks {
		t.FocusReason = focusReason(t, inCycle[t.Uuid] || inCycle[strings.ToLower(t.Uuid)])
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		return focusRanks[tasks[i].FocusReason] < focusRanks[tasks[j].FocusReason]
	})
}
