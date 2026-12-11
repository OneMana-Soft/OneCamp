package business

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
	"github.com/google/uuid"
)

// P3: a notice about one of the viewer's open tasks is Priority while the task
// is due, holds someone up, or is held up, from how it stands now.

const (
	standingViewer = "11111111-1111-4111-8111-111111111111"
	standingOther  = "22222222-2222-4222-8222-222222222222"
)

var standingNow = time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)

func taskNotice(id, task string, ago time.Duration, canOpen bool) dgraphModels.UnifiedActivityItem {
	return dgraphModels.UnifiedActivityItem{
		ActivityType: "NOTICE",
		Time:         standingNow.Add(-ago).Format(time.RFC3339Nano),
		Priority:     PriorityNormal,
		Notice: &dgraphModels.NoticeItem{
			ID: id, Kind: "work.rule", ResourceKind: "task", ResourceUUID: task, CanOpen: canOpen,
		},
	}
}

func mineDue(task string, due time.Time) taskDomain.TaskStanding {
	return taskDomain.TaskStanding{UUID: task, Due: due, Assignees: []string{standingViewer}}
}

func TestRaiseStanding(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)
	for _, c := range []struct {
		name     string
		standing taskDomain.TaskStanding
		canOpen  bool
		now      time.Time
		loc      *time.Location
		want     string
		why      string
	}{
		{"due later today", mineDue("t1", standingNow.Add(8*time.Hour)), true, standingNow, time.UTC, PriorityHigh, "due"},
		{"overdue", mineDue("t1", standingNow.Add(-72*time.Hour)), true, standingNow, time.UTC, PriorityHigh, "due"},
		{"not due till later this week", mineDue("t1", standingNow.Add(72*time.Hour)), true, standingNow, time.UTC, PriorityNormal, ""},
		{"due tomorrow in UTC is today for a reader past midnight in IST", mineDue("t1", time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)),
			true, time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC), ist, PriorityHigh, "due"},
		{"due tomorrow in UTC isn't today in UTC", mineDue("t1", time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)),
			true, time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC), time.UTC, PriorityNormal, ""},
		{"blocks someone else's open task", taskDomain.TaskStanding{UUID: "t1", Assignees: []string{standingViewer}, WaitingAssignees: []string{standingOther}},
			true, standingNow, time.UTC, PriorityHigh, "blocks"},
		{"blocks only the viewer's own task", taskDomain.TaskStanding{UUID: "t1", Assignees: []string{standingViewer}, WaitingAssignees: []string{standingViewer}},
			true, standingNow, time.UTC, PriorityNormal, ""},
		{"blocked by an open task", taskDomain.TaskStanding{UUID: "t1", Assignees: []string{standingViewer}, Blocked: true},
			true, standingNow, time.UTC, PriorityHigh, "blocked"},
		{"due outranks blocked", taskDomain.TaskStanding{UUID: "t1", Due: standingNow, Assignees: []string{standingViewer}, Blocked: true},
			true, standingNow, time.UTC, PriorityHigh, "due"},
		{"someone else's task", taskDomain.TaskStanding{UUID: "t1", Due: standingNow, Assignees: []string{standingOther}},
			true, standingNow, time.UTC, PriorityNormal, ""},
		{"a notice the reader can't open is never raised", mineDue("t1", standingNow),
			false, standingNow, time.UTC, PriorityNormal, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			items := []dgraphModels.UnifiedActivityItem{taskNotice("n1", "t1", time.Hour, c.canOpen)}
			raiseStanding(items, []taskDomain.TaskStanding{c.standing}, standingViewer, c.now, c.loc)
			if items[0].Priority != c.want || items[0].PriorityWhy != c.why {
				t.Fatalf("reads %q why %q; want %q why %q", items[0].Priority, items[0].PriorityWhy, c.want, c.why)
			}
		})
	}
}

// A done or cancelled task isn't in the read (open only): its notice is normal.
func TestRaiseStandingLeavesADoneTaskNormal(t *testing.T) {
	items := []dgraphModels.UnifiedActivityItem{taskNotice("n1", "t1", time.Hour, true)}
	raiseStanding(items, nil, standingViewer, standingNow, time.UTC)
	if items[0].Priority != PriorityNormal || items[0].PriorityWhy != "" {
		t.Fatalf("a done task's notice reads %q why %q; want normal, no why", items[0].Priority, items[0].PriorityWhy)
	}
}

func TestRaiseStandingRaisesOnlyTheNewestNoticePerTask(t *testing.T) {
	items := []dgraphModels.UnifiedActivityItem{
		taskNotice("older", "t1", 3*time.Hour, true),
		taskNotice("newest", "T1", time.Hour, true),
		taskNotice("other", "t2", 2*time.Hour, true),
	}
	raiseStanding(items, []taskDomain.TaskStanding{mineDue("t1", standingNow), mineDue("t2", standingNow)}, standingViewer, standingNow, time.UTC)
	got := map[string]string{}
	for _, it := range items {
		got[it.Notice.ID] = it.Priority + "/" + it.PriorityWhy
	}
	want := map[string]string{"older": "normal/", "newest": "high/due", "other": "high/due"}
	for id, w := range want {
		if got[id] != w {
			t.Fatalf("notice %s reads %q; want %q (all: %v)", id, got[id], w, got)
		}
	}
	if ids := standingTaskIDs(items); len(ids) != 2 {
		t.Fatalf("the page asks after %v; want its two tasks, once each", ids)
	}
	if ids := standingTaskIDs([]dgraphModels.UnifiedActivityItem{taskNotice("n", "t1", time.Hour, false), mentionItem("can you?")}); len(ids) != 0 {
		t.Fatalf("a page with no openable task notice asks after %v; want no read", ids)
	}
}

// Remove from Priority still takes a raised notice out; the week rule doesn't:
// a standing is live, not an ask.
func TestARaisedNoticeIsDismissedButNotAgedOut(t *testing.T) {
	items := []dgraphModels.UnifiedActivityItem{
		taskNotice("dismissed", "t1", time.Hour, true),
		taskNotice("old", "t2", 8*24*time.Hour, true),
	}
	raiseStanding(items, []taskDomain.TaskStanding{mineDue("t1", standingNow), mineDue("t2", standingNow)}, standingViewer, standingNow, time.UTC)
	keyItems(items)
	clearFromPriority(items, map[string]bool{items[0].Key: true}, standingNow)
	if items[0].Priority != PriorityNormal || !items[0].Dismissed {
		t.Fatalf("the dismissed notice reads %q dismissed %v; want normal, dismissed", items[0].Priority, items[0].Dismissed)
	}
	if items[1].Priority != PriorityHigh || items[1].PriorityWhy != "due" {
		t.Fatalf("an 8-day-old notice about a task due now reads %q why %q; want high, due", items[1].Priority, items[1].PriorityWhy)
	}
}

// The feed's zone is the app's ?tz= read as every ?tz= is (helpers.Location,
// in the controller): UTC for none, a name Go doesn't know, an offset, an
// over-long name, a path, or "Local" (the server's own zone, nobody's); a
// name with spaces around it is that zone. Whatever it resolves to, "due" is
// the end of the reader's one today in it, never a second day: at 20:00 UTC
// that is midnight UTC, or 18:30 UTC for a reader in Kolkata (already 01:30
// the next day there).
func TestTheFeedZoneNeverWidensDue(t *testing.T) {
	now := time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC)
	endOfToday := map[string]time.Time{
		"UTC":          time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC),
		"Asia/Kolkata": time.Date(2026, 11, 27, 18, 30, 0, 0, time.UTC),
	}
	for _, c := range []struct{ name, tz, want string }{
		{"none", "", "UTC"},
		{"a zone", "Asia/Kolkata", "Asia/Kolkata"},
		{"not a zone", "Not/AZone", "UTC"},
		{"an offset", "+05:30", "UTC"},
		{"300 characters", strings.Repeat("A", 300), "UTC"},
		{"a path", "../etc", "UTC"},
		{"the server's own", "Local", "UTC"},
		{"a zone with spaces", " Asia/Kolkata ", "Asia/Kolkata"},
	} {
		t.Run(c.name, func(t *testing.T) {
			loc := helpers.Location(c.tz)
			if loc.String() != c.want {
				t.Fatalf("?tz=%.40q is the zone %q; want %q", c.tz, loc, c.want)
			}
			end := endOfToday[c.want]
			for _, d := range []struct {
				name string
				due  time.Time
				want string
			}{
				{"the last second of today", end.Add(-time.Second), PriorityHigh},
				{"the first second of tomorrow", end, PriorityNormal},
				{"a day and a second on", now.Add(24*time.Hour + time.Second), PriorityNormal},
			} {
				items := []dgraphModels.UnifiedActivityItem{taskNotice("n1", "t1", time.Minute, true)}
				raiseStanding(items, []taskDomain.TaskStanding{mineDue("t1", d.due)}, standingViewer, now, loc)
				if items[0].Priority != d.want {
					t.Errorf("?tz=%.40q: a task due %s (%s) reads %q why %q; want %q", c.tz, d.name, d.due.Format(time.RFC3339), items[0].Priority, items[0].PriorityWhy, d.want)
				}
			}
		})
	}
}

// How the page's tasks stand is one read, as the viewer, and only for a page
// holding a notice they may open about a task: a page without one reads
// nothing; three notices about two tasks read those two once, sorted and
// lower-cased; a read that fails raises nothing, and the page keeps the
// priorities it was scored with.
func TestStandingsOfReadsOncePerPage(t *testing.T) {
	prev := readStandings
	t.Cleanup(func() { readStandings = prev })
	type call struct {
		reader string
		ids    []string
	}
	var (
		calls  []call
		answer []taskDomain.TaskStanding
		fail   error
	)
	readStandings = func(_ context.Context, reader string, ids []string) ([]taskDomain.TaskStanding, error) {
		calls = append(calls, call{reader, slices.Clone(ids)})
		return answer, fail
	}
	viewer := uuid.MustParse(standingViewer)
	const taskA, taskB = "aaaaaaaa-0000-4000-8000-00000000000a", "bbbbbbbb-0000-4000-8000-00000000000b"
	ctx := context.Background()

	t.Run("no notice they may open about a task", func(t *testing.T) {
		calls, answer, fail = nil, nil, nil
		page := []dgraphModels.UnifiedActivityItem{
			taskNotice("n1", taskA, time.Minute, false),
			{ActivityType: "MENTION", Time: standingNow.Format(time.RFC3339Nano), Priority: PriorityHigh},
		}
		if s := standingsOf(ctx, viewer, page); s != nil || len(calls) != 0 {
			t.Fatalf("a page with no openable task notice read %d times (%+v) and stands %+v; want no read", len(calls), calls, s)
		}
	})

	t.Run("three notices about two tasks", func(t *testing.T) {
		calls, answer, fail = nil, []taskDomain.TaskStanding{mineDue(taskA, standingNow)}, nil
		page := []dgraphModels.UnifiedActivityItem{
			taskNotice("n1", strings.ToUpper(taskB), time.Minute, true),
			taskNotice("n2", taskA, 2*time.Minute, true),
			taskNotice("n3", taskB, 3*time.Minute, true),
		}
		s := standingsOf(ctx, viewer, page)
		want := []call{{standingViewer, []string{taskA, taskB}}}
		if len(calls) != 1 || calls[0].reader != want[0].reader || !slices.Equal(calls[0].ids, want[0].ids) {
			t.Fatalf("the page read %+v; want one read %+v", calls, want)
		}
		if len(s) != 1 || s[0].UUID != taskA {
			t.Fatalf("the page stands %+v; want the read's answer", s)
		}
	})

	t.Run("a read that fails", func(t *testing.T) {
		calls, answer, fail = nil, []taskDomain.TaskStanding{mineDue(taskA, standingNow)}, errors.New("the graph is down")
		page := []dgraphModels.UnifiedActivityItem{
			taskNotice("n1", taskA, time.Minute, true),
			{ActivityType: "MENTION", Time: standingNow.Format(time.RFC3339Nano), Priority: PriorityHigh},
		}
		s := standingsOf(ctx, viewer, page)
		raiseStanding(page, s, standingViewer, standingNow, time.UTC)
		if len(calls) != 1 || s != nil {
			t.Fatalf("a failed read was made %d times and stands %+v; want one read standing nothing", len(calls), s)
		}
		if page[0].Priority != PriorityNormal || page[0].PriorityWhy != "" || page[1].Priority != PriorityHigh {
			t.Fatalf("after a failed read the page reads %q/%q and %q; want normal and high, as scored", page[0].Priority, page[0].PriorityWhy, page[1].Priority)
		}
	})
}
