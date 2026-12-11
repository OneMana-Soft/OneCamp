package business

import (
	"context"
	"errors"
	"testing"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// A project's field rule holds at every door that changes a task, not only
// its panel (asana-14, main's ruling 1): with the status kept to its admins,
// a member's to-do ticked in a doc and a tied thread closed change nothing.
func statusDoorShut(t *testing.T, act func() error) {
	t.Helper()
	w := newWorld(t)
	readTask = func(context.Context, string, string) (*dgraphStruct.DgraphTask, error) {
		return &dgraphStruct.DgraphTask{Uuid: syncTask.String(), Assignee: &dgraphStruct.DgraphUser{Uid: syncUser.UserDgraphInfo.Uid},
			Project: &dgraphStruct.DgraphProject{Uuid: syncProj.String(), IsProjectMember: 1}}, nil
	}
	standsAs(t, syncProj, "member")
	t.Cleanup(workAccess.FieldRulesForTest(workAccess.FieldRules{Status: workAccess.FieldAdmins}))
	err := act()
	if !errors.Is(err, ErrNotAllowed) || len(w.written) != 0 {
		t.Fatalf("status kept to admins: %v, wrote %v", err, w.written)
	}
}

func TestStatusRuleShutsTheDocTodoDoor(t *testing.T) {
	statusDoorShut(t, func() error {
		return SetTodoDone(context.Background(), syncUser, syncDoc.String(), syncTask.String(), true)
	})
}

func TestStatusRuleShutsTheThreadDoor(t *testing.T) {
	statusDoorShut(t, func() error { return markTaskDone(context.Background(), syncUser, syncTask.String(), true) })
}

// A bulk priority change asks for planning; with planning kept to its
// admins every task of the selection is refused in the rule's words, and the
// refusal is recorded once for the request, with how many tasks it refused.
func TestBulkPriorityUnderAdminsOnlyRefusesEachTaskOneRow(t *testing.T) {
	if got := (BulkChange{Op: BulkPriority}).need(); got != workAccess.NeedSetPlan {
		t.Errorf("a bulk priority asks need %d, want NeedSetPlan", got)
	}
	for _, op := range []string{BulkCycle, BulkMilestone} {
		if got := (BulkChange{Op: op}).need(); got != workAccess.NeedSetPlan {
			t.Errorf("a bulk %s asks need %d, want NeedSetPlan", op, got)
		}
	}
	standsAs(t, syncProj, "member")
	t.Cleanup(workAccess.FieldRulesForTest(workAccess.FieldRules{Planning: workAccess.FieldAdmins}))
	var rows []workAccess.RefusalRow
	t.Cleanup(workAccess.ObserveRefusalsForTest(func(r workAccess.RefusalRow) { rows = append(rows, r) }))
	var ts []*dgraphStruct.DgraphTask
	for range 3 {
		ts = append(ts, &dgraphStruct.DgraphTask{Uuid: uuid.NewString(), Project: &dgraphStruct.DgraphProject{Uuid: syncProj.String(), IsProjectMember: 1}})
	}
	out := checkTasks(context.Background(), syncUser, ts, workAccess.NeedSetPlan)
	if len(out) != 3 {
		t.Fatalf("%d of 3 tasks refused", len(out))
	}
	for id, err := range out {
		if err.Error() != "In this project only its admins change the priority, labels, estimate, cycle and milestone." {
			t.Errorf("%s: %q", id, err)
		}
	}
	if len(rows) != 1 || rows[0].Metadata["refused_count"] != 3 || rows[0].Metadata["group"] != workAccess.FieldPlanning {
		t.Errorf("rows %+v, want one for the request with refused_count 3", rows)
	}
}
