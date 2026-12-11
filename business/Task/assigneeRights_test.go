package business

import (
	"context"
	"errors"
	"testing"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	domain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// A hand-over made by the assignee's own-task right (P1-A: a commenter who is
// the task's assignee) goes only to someone who can already see the task, by
// the assignee rule everyone's hand-over meets; the ways that rule keeps open
// (a bot, a data move) stay for those who change the task (NeedEditTask), so
// handing it outside the project stays theirs.
func TestAnOwnTaskHandOverGoesOnlyToSomeoneWhoSeesIt(t *testing.T) {
	oldSee := seeingOf
	t.Cleanup(func() { seeingOf = oldSee })
	seeingOf = func(_ context.Context, _, user string) (domain.Seeing, error) {
		return domain.Seeing{InProject: true, Sees: user == "maya"}, nil
	}
	bot := &dgraphStruct.DgraphUser{Uid: "0xb", Uuid: "bot", UserName: "Builder", IsBot: true}
	maya := &dgraphStruct.DgraphUser{Uid: "0xm", Uuid: "maya", UserName: "Maya Chen"}
	task := &dgraphStruct.DgraphTask{Uuid: "t"}
	assignee := workAccess.TaskFacts{Assignee: true}
	commenter := workAccess.Standing{ProjectUUID: "p", Role: workAccess.RoleCommenter, EditWho: workAccess.EditMembers}
	member := workAccess.Standing{ProjectUUID: "p", Role: workAccess.RoleMember, EditWho: workAccess.EditMembers}
	ctx := context.Background()

	own := HandOverAs(ctx, commenter, assignee)
	if err := Unseeing(own, "t", task, maya); err != nil {
		t.Errorf("to one of the project's people: %v", err)
	}
	if err := Unseeing(own, "t", task, nil); err != nil {
		t.Errorf("to nobody: %v", err)
	}
	if err := Unseeing(own, "t", task, bot); !errors.Is(err, helpers.ErrConflict) || err.Error() != "Builder can't see this task. Add them to the project first." {
		t.Errorf("to a bot outside the project: %v", err)
	}
	if err := Unseeing(DataMove(own), "t", task, bot); err == nil {
		t.Error("a data move opened the way for an own-task hand-over")
	}
	// Those who change the task keep the ways open, as before.
	if err := Unseeing(HandOverAs(ctx, member, workAccess.TaskFacts{}), "t", task, bot); err != nil {
		t.Errorf("a member, to a bot: %v", err)
	}
	if err := Unseeing(ctx, "t", task, bot); err != nil {
		t.Errorf("no mark, to a bot: %v", err)
	}
}

// A bulk change asks its own need (P1-A): a status and a due date the
// assignee's own-task rights, a deletion or a restore a deletion; a priority,
// a label, a cycle or a milestone the planning group's (asana-14), which,
// with its rule unset, allows exactly the people a change of the task did.
func TestABulkChangeAsksItsOwnNeed(t *testing.T) {
	today := map[string]workAccess.Need{}
	for op, want := range map[string]workAccess.Need{
		BulkStatus: workAccess.NeedSetStatus, BulkDue: workAccess.NeedSetDates,
		BulkPriority: workAccess.NeedSetPlan, BulkTagAdd: workAccess.NeedSetPlan, BulkTagRemove: workAccess.NeedSetPlan,
		BulkCycle: workAccess.NeedSetPlan, BulkMilestone: workAccess.NeedSetPlan,
		BulkDelete: workAccess.NeedDeleteTask, BulkRestore: workAccess.NeedDeleteTask,
	} {
		if got := (BulkChange{Op: op}).need(); got != want {
			t.Errorf("%s: need %d, want %d", op, got, want)
		}
		today[op] = want
		if want == workAccess.NeedSetPlan {
			today[op] = workAccess.NeedEditTask // 306481e76
		}
	}
	// Unset field rules: every op allows exactly today's people.
	for _, r := range []workAccess.Role{workAccess.RoleViewer, workAccess.RoleCommenter, workAccess.RoleMember, workAccess.RoleAdmin} {
		for _, edit := range []string{workAccess.EditMembers, workAccess.EditAssigned, workAccess.EditAdmins} {
			s := workAccess.Standing{ProjectUUID: "p", Role: r, EditWho: edit}
			for _, f := range []workAccess.TaskFacts{{}, {Assignee: true}, {Creator: true}} {
				for op, was := range today {
					if now := s.CanOnTask((BulkChange{Op: op}).need(), f); now != s.CanOnTask(was, f) {
						t.Errorf("%s/%s %+v %s: %v, today %v", r, edit, f, op, now, !now)
					}
				}
			}
		}
	}
}
