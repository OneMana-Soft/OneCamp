package business

import (
	"context"
	"time"

	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	taskStatusBusiness "github.com/akashc777/OneCamp/business/TaskStatus"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// dueWhileAwayNow is the clock MarkDueWhileAway reads from; a seam for tests.
var dueWhileAwayNow = time.Now

// dueWhileAwayDays is how far ahead MarkDueWhileAway looks: the 400 days the
// calendar reads at once (business/Calendar window), less the day behind.
const dueWhileAwayDays = 399

// DecoratePage readies a board or list page p for viewer: what they may do in
// the project and with each of its tasks (workAccess.DecoratePage) and which
// of those still open fall due while their assignee is away
// (MarkDueWhileAway), over the page's tasks gathered once
// (workAccess.PageTasks: the list's rows and every board column's cards). A
// failed rights read is said in the log and the page still shows, keeping to
// the project's admins changing its tasks.
func DecoratePage(ctx context.Context, viewer *userModels.UserInfo, p *dgraphStruct.DgraphProject) {
	if p == nil || viewer == nil {
		return
	}
	tasks := workAccess.PageTasks(p)
	if err := workAccess.DecoratePage(ctx, viewer.UserDgraphInfo.Uuid, viewer.UserDgraphInfo.Uid, p, tasks); err != nil {
		helpers.LogErrorWithContext(ctx, "business/Project couldn't read what the reader may do in project %s err: %+v", p.Uuid, err)
	}
	MarkDueWhileAway(ctx, viewer, tasks)
}

// MarkDueWhileAway sets DueWhileAway on each of tasks still open (a done or
// canceled task, taskStatusBusiness.IsClosed of its task_status, is finished
// and never due) whose assignee has time off covering its due date (the due
// instant inside a span), as viewer may
// know it: only a person at the keyboard (notificationBusiness.ActsAsPerson:
// never a guest, a connected org's external, a bot, an API token, an agent
// run or a schedule), and only for assignees whose busy times viewer sees
// (awayShown, the workload's rule: someone who keeps theirs private adds
// nothing, so future time off never leaks). Work due from yesterday (UTC) on,
// within the calendar's one read: ONE read of whose busy times show and ONE
// AwaySpans for the whole list, over its assignees and due range, never a
// read per task. A refused viewer costs no read; a failed read or the old
// store marks nothing (never a guess).
func MarkDueWhileAway(ctx context.Context, viewer *userModels.UserInfo, tasks []*dgraphStruct.DgraphTask) {
	if len(tasks) == 0 || !notificationBusiness.ActsAsPerson(ctx, viewer) {
		return
	}
	from := dueWhileAwayNow().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	limit := from.Add(dueWhileAwayDays * 24 * time.Hour)
	var due []*dgraphStruct.DgraphTask
	var people []string
	asked := map[string]bool{}
	var first, last time.Time
	for _, t := range tasks {
		if t == nil || t.DueDate == nil || t.Assignee == nil || t.Assignee.Uuid == "" || taskStatusBusiness.IsClosed(t.Status) {
			continue
		}
		d := *t.DueDate
		if d.Before(from) || !d.Before(limit) {
			continue
		}
		due = append(due, t)
		if !asked[t.Assignee.Uuid] {
			asked[t.Assignee.Uuid] = true
			people = append(people, t.Assignee.Uuid)
		}
		if first.IsZero() || d.Before(first) {
			first = d
		}
		if d.After(last) {
			last = d
		}
	}
	if len(due) == 0 {
		return
	}
	// ActsAsPerson above decided from the request's own account that the
	// viewer is a member now: the calendar's rule doesn't read it again.
	spans, err := awayShown(ctx, viewer.UserDgraphInfo.Uuid, true, people, first, last.Add(time.Second), true, nil)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Project MarkDueWhileAway: %+v", err)
		return
	}
	byPerson := make(map[string][]AwaySpan, len(people))
	for _, s := range spans {
		byPerson[s.UserUUID] = append(byPerson[s.UserUUID], s)
	}
	for _, t := range due {
		d := *t.DueDate
		for _, s := range byPerson[t.Assignee.Uuid] {
			if !d.Before(s.Start) && d.Before(s.End) {
				t.DueWhileAway = true
				break
			}
		}
	}
}
