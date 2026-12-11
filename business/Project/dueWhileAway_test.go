package business

import (
	"context"
	"errors"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

func dueTask(assignee string, due time.Time) *dgraphStruct.DgraphTask {
	return &dgraphStruct.DgraphTask{Uuid: uuid.NewString(), DueDate: &due, Assignee: &dgraphStruct.DgraphUser{Uuid: assignee}}
}

func viewerMember() *userModels.UserInfo {
	u := &userModels.UserInfo{}
	u.UserPostgresInfo.Id = uuid.New()
	u.UserPostgresInfo.EmailID = "maya@example.com"
	u.UserDgraphInfo.Uuid = u.UserPostgresInfo.Id.String()
	return u
}

// A task list's rows say due_while_away when the assignee's time off covers
// the due date: ONE read of whose busy times the viewer sees and ONE
// AwaySpans for the whole list, over its assignees and due range, never a
// read per task. Only for a person at the keyboard; someone who keeps their
// busy times to themselves adds nothing; a failed read marks nothing.
func TestTasksDueWhileTheAssigneeIsAwaySaySo(t *testing.T) {
	wasSeen, wasSpans, wasNow := peopleSeenBy, awaySpans, dueWhileAwayNow
	t.Cleanup(func() { peopleSeenBy, awaySpans, dueWhileAwayNow = wasSeen, wasSpans, wasNow })
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	dueWhileAwayNow = func() time.Time { return now }
	priya, jonas, hidden := uuid.NewString(), uuid.NewString(), uuid.NewString()
	seenReads, spanReads := 0, 0
	var members []bool // whether each visibility read was told the viewer is a member now
	var asked []string
	var from, until time.Time
	var fail error
	peopleSeenBy = func(_ context.Context, _ string, people []string, member bool) ([]string, []string, error) {
		members = append(members, member)
		seenReads++
		var seen []string
		for _, p := range people {
			if p != hidden {
				seen = append(seen, p)
			}
		}
		return seen, []string{hidden}, nil
	}
	off := func(p string, d int) calendarBusiness.PersonSpan {
		s := time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC)
		return calendarBusiness.PersonSpan{Person: p, Start: s, End: s.Add(48 * time.Hour)}
	}
	awaySpans = func(_ context.Context, people []string, f, u time.Time) ([]calendarBusiness.PersonSpan, error) {
		spanReads++
		asked, from, until = people, f, u
		return []calendarBusiness.PersonSpan{off(priya, 1), off(hidden, 1)}, fail
	}
	tasks := []*dgraphStruct.DgraphTask{
		dueTask(priya, time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)),             // inside Priya's time off
		dueTask(priya, time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)),             // after it
		dueTask(jonas, time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)),             // Jonas isn't away
		dueTask(hidden, time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)),            // keeps busy times private
		{Uuid: uuid.NewString(), Assignee: &dgraphStruct.DgraphUser{Uuid: priya}}, // no due date
		dueTask(priya, time.Date(2026, 10, 1, 17, 0, 0, 0, time.UTC)),             // long past: not read
		dueTask(priya, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),              // the instant her time off starts: away
		dueTask(priya, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)),              // the instant it ends: she's back
	}
	MarkDueWhileAway(context.Background(), viewerMember(), tasks)
	want := []bool{true, false, false, false, false, false, true, false}
	for i, tk := range tasks {
		if tk.DueWhileAway != want[i] {
			t.Errorf("task %d due_while_away = %v, want %v", i, tk.DueWhileAway, want[i])
		}
	}
	if seenReads != 1 || spanReads != 1 {
		t.Fatalf("%d tasks took %d visibility and %d time-off reads, want 1 and 1", len(tasks), seenReads, spanReads)
	}
	// ActsAsPerson decided from the request's account that the viewer is a
	// member now: the calendar's rule must not read their membership again.
	if len(members) != 1 || !members[0] {
		t.Fatalf("the visibility read was told member %v, want [true]: the viewer's membership would be read twice", members)
	}
	if len(asked) != 2 || from.After(time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)) || !until.After(time.Date(2026, 12, 4, 17, 0, 0, 0, time.UTC)) {
		t.Errorf("read time off of %v from %v until %v", asked, from, until)
	}

	clear := func() {
		for _, tk := range tasks {
			tk.DueWhileAway = false
		}
	}
	guest := viewerMember()
	guest.UserPostgresInfo.IsExternal = true
	seenReads, spanReads = 0, 0
	for name, c := range map[string]struct {
		ctx context.Context
		who *userModels.UserInfo
	}{
		"a guest":      {context.Background(), guest},
		"an API token": {context.WithValue(context.Background(), helpers.ApiTokenIDContextKey, uuid.NewString()), viewerMember()},
	} {
		clear()
		MarkDueWhileAway(c.ctx, c.who, tasks)
		if tasks[0].DueWhileAway || seenReads+spanReads != 0 {
			t.Errorf("%s: flagged %v after %d reads", name, tasks[0].DueWhileAway, seenReads+spanReads)
		}
	}
	clear()
	fail = errors.New("the calendar store isn't there")
	MarkDueWhileAway(context.Background(), viewerMember(), tasks)
	if tasks[0].DueWhileAway {
		t.Error("a failed read guessed a flag")
	}
}

// V-1701: only OPEN work is flagged. A task that's done or canceled (its
// task_status, the category a custom status counts as) is finished, so it
// isn't due while anyone is away: the list, a board and the Timeline all say
// so through MarkDueWhileAway, with the task status's own IsClosed test.
func TestOnlyOpenTasksAreDueWhileTheAssigneeIsAway(t *testing.T) {
	wasSeen, wasSpans, wasNow := peopleSeenBy, awaySpans, dueWhileAwayNow
	t.Cleanup(func() { peopleSeenBy, awaySpans, dueWhileAwayNow = wasSeen, wasSpans, wasNow })
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	dueWhileAwayNow = func() time.Time { return now }
	jonas := uuid.NewString()
	peopleSeenBy = func(_ context.Context, _ string, people []string, _ bool) ([]string, []string, error) {
		return people, nil, nil
	}
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	awaySpans = func(_ context.Context, _ []string, _, _ time.Time) ([]calendarBusiness.PersonSpan, error) {
		return []calendarBusiness.PersonSpan{{Person: jonas, Start: start, End: start.Add(4 * 24 * time.Hour)}}, nil
	}
	in := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC) // inside Jonas's time off
	statuses := []string{
		dgraphStruct.TASK_STATUS_DONE, dgraphStruct.TASK_STATUS_CANCELED,
		dgraphStruct.TASK_STATUS_TODO, dgraphStruct.TASK_STATUS_INPROGRESS, dgraphStruct.TASK_STATUS_INREVIEW,
	}
	want := []bool{false, false, true, true, true}
	tasks := make([]*dgraphStruct.DgraphTask, len(statuses))
	for i, s := range statuses {
		tasks[i] = dueTask(jonas, in)
		tasks[i].Status = s
	}
	MarkDueWhileAway(context.Background(), viewerMember(), tasks)
	for i, tk := range tasks {
		if tk.DueWhileAway != want[i] {
			t.Errorf("a %s task due while its owner is away: flagged %v, want %v", statuses[i], tk.DueWhileAway, want[i])
		}
	}
}
