package business

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/AI"
	availabilityBusiness "github.com/akashc777/OneCamp/business/Availability"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// V-967: the AI scheduler sees only the busy times its asker may see, by the
// calendar's one rule (PeopleSeenBy), as Find a time does: a member outside
// the policy's view never moves the proposed slots, and an admin-off policy
// hides everyone's busy times from the AI as it does from people.

// fakeSeen stands in for the calendar's one rule (PeopleSeenBy): the asker
// sees their own busy times, and someone else's only while the workspace lets
// members see them and that person isn't kept private. It answers who asked.
func fakeSeen(t *testing.T, policyOn bool, private ...string) *[]string {
	t.Helper()
	prev := peopleSeenBy
	t.Cleanup(func() { peopleSeenBy = prev })
	var askers []string
	peopleSeenBy = func(_ context.Context, asker string, people []string) (seen, hidden []string, err error) {
		askers = append(askers, asker)
		for _, p := range people {
			if p == asker || (policyOn && !slices.Contains(private, p)) {
				seen = append(seen, p)
			} else {
				hidden = append(hidden, p)
			}
		}
		return seen, hidden, nil
	}
	return &askers
}

// busyAt is a busy block on mondayUTC from one hour to another.
func busyAt(from, to int) calendarBusiness.Busy {
	day := mondayUTC()
	return calendarBusiness.Busy{Intervals: []calendarBusiness.Interval{{Start: day.Add(time.Duration(from) * time.Hour), End: day.Add(time.Duration(to) * time.Hour)}}}
}

// proposed is proposeSlots' answer for asker and people on mondayUTC's
// business hours, under whatever fakes are in.
func proposed(asker string, people ...string) *adapter.ScheduleProposeResponse {
	resp := &adapter.ScheduleProposeResponse{}
	for _, p := range people {
		name := strings.ToUpper(p[:1]) + p[1:]
		if p == asker {
			name = "You"
		}
		resp.Participants = append(resp.Participants, adapter.ScheduleParticipant{UUID: p, Name: name})
	}
	proposeSlots(context.Background(), resp, asker, people, mondayUTC(), 1, 60, time.UTC, 9, 18)
	return resp
}

// The workspace lets members see when others are busy, but Maya is kept
// private from the asker: her busy day is never read, the slots are what they
// are without her, and no note names her.
func TestTheAISchedulerNeverCountsSomeoneKeptPrivate(t *testing.T) {
	read := fakeBusy(t, map[string]calendarBusiness.Busy{"me": busyAt(9, 10), "maya": busyAt(9, 18), "jonas": busyAt(14, 15)}, nil, nil)
	fakeSeen(t, true, "maya")
	got := proposed("me", "me", "maya", "jonas")
	if slices.Contains(*read, "maya") {
		t.Errorf("read %v: Maya's calendar was read", *read)
	}
	want := proposed("me", "me", "jonas")
	if len(got.Candidates) == 0 || !reflect.DeepEqual(got.Candidates, want.Candidates) {
		t.Errorf("slots with Maya kept private %+v, want those without her %+v", got.Candidates, want.Candidates)
	}
	if strings.Contains(got.Note, "Maya") || !strings.Contains(got.Note, "count only the calendars you may see") {
		t.Errorf("the note names Maya or doesn't say who counts: %q", got.Note)
	}
}

// With the workspace's policy off, nobody's busy times reach the AI: the
// slots are the asker's own calendar alone, and only theirs is read. The asker
// is who asks, wherever they are in the list.
func TestTheAISchedulerWithThePolicyOffSeesOnlyTheAsker(t *testing.T) {
	busy := map[string]calendarBusiness.Busy{"me": busyAt(9, 10), "maya": busyAt(10, 18), "jonas": busyAt(9, 18)}
	for name, people := range map[string][]string{"asker first": {"me", "maya", "jonas"}, "asker last": {"maya", "jonas", "me"}} {
		read := fakeBusy(t, busy, nil, nil)
		askers := fakeSeen(t, false)
		got := proposed("me", people...)
		if !reflect.DeepEqual(*read, []string{"me"}) || !reflect.DeepEqual(*askers, []string{"me"}) {
			t.Errorf("%s: read %v as %v; want only the asker's, as the asker", name, *read, *askers)
		}
		want := proposed("me", "me")
		if len(got.Candidates) == 0 || !reflect.DeepEqual(got.Candidates, want.Candidates) {
			t.Errorf("%s: slots %+v, want the asker's own %+v", name, got.Candidates, want.Candidates)
		}
		if strings.Contains(got.Note, "Maya") || strings.Contains(got.Note, "Jonas") {
			t.Errorf("%s: the note names someone kept private: %q", name, got.Note)
		}
	}
}

// When whose busy times show can't be read, nobody's time counts as free and
// no calendar is read.
func TestTheAISchedulerCountsNobodyFreeWhenTheRuleCantBeRead(t *testing.T) {
	read := fakeBusy(t, map[string]calendarBusiness.Busy{}, nil, nil)
	peopleSeenBy = func(context.Context, string, []string) ([]string, []string, error) {
		return nil, nil, errors.New("postgres down")
	}
	got := proposed("me", "me", "maya")
	if len(*read) != 0 {
		t.Errorf("read %v without the rule", *read)
	}
	for _, c := range got.Candidates {
		if c.AllFree || c.FreeCount != 0 {
			t.Fatalf("candidate %+v counts someone free", c)
		}
	}
	if !strings.Contains(got.Note, "Couldn't read your calendar") {
		t.Errorf("note %q", got.Note)
	}
}

// V-1698: reschedule options count only whom the asker may see. That rule
// (the calendar's PeopleSeenBy) is applied in the Availability Engine, as the
// asker (TestMovingCountsOnlyWhomTheAskerMaySee proves it there):
// rescheduleSlots asks the engine as the person asking, never the meeting's
// organiser, about this meeting and everyone on it, and reads "Currently" from
// the engine's answer for the meeting's own time. An event Maya made, with the
// asker and Jonas on it: while the engine may count the asker alone, nobody
// conflicts and the times count the asker alone; with Maya kept private, only
// Jonas conflicts and Maya is never counted, free or busy, nor named; and
// while Jonas's Google calendar can't be read he is named and never counted
// free. Who may ask at all is RescheduleOptions' creator-or-participant gate.
func TestRescheduleOffersAskTheEngineAsTheAsker(t *testing.T) {
	me, maya, jonas := uuid.NewString(), uuid.NewString(), uuid.NewString()
	start := mondayUTC().Add(10 * time.Hour)
	end := start.Add(time.Hour)
	event := &dgraphStruct.DgraphEvent{Uuid: "review", StartTime: &start, EndTime: &end,
		CreatedBy:    &dgraphStruct.DgraphUser{Uuid: maya, UserName: "Maya"},
		Participants: []*dgraphStruct.DgraphUser{{Uuid: me, UserName: "Me"}, {Uuid: jonas, UserName: "Jonas"}}}
	slot := mondayUTC().Add(15 * time.Hour)
	options := func(m *availabilityBusiness.Move) (*adapter.ScheduleRescheduleResponse, *fakeMove) {
		t.Helper()
		eng := &fakeMove{out: m}
		eng.install(t)
		resp := &adapter.ScheduleRescheduleResponse{Conflicts: []string{}}
		rescheduleSlots(context.Background(), resp, me, event, mondayUTC(), 1, 60, time.UTC, 9, 18)
		return resp, eng
	}

	// The engine may count the asker alone (Maya and Jonas kept to themselves).
	got, eng := options(&availabilityBusiness.Move{
		Ranked: availabilityBusiness.Ranked{
			Suggestions: []availabilityBusiness.Suggestion{{Start: slot, End: slot.Add(time.Hour), Free: []string{me}}},
			Private:     []string{maya, jonas},
		},
		Now:  availabilityBusiness.Suggestion{Start: start, End: end, Free: []string{me}},
		Read: []string{me},
	})
	if eng.asker != me || eng.ev != event || !reflect.DeepEqual(eng.in.Participants, []string{maya, me, jonas}) {
		t.Errorf("asked the engine as %q about %p for %v; want the asker, this meeting, everyone on it", eng.asker, eng.ev, eng.in.Participants)
	}
	if got.ConflictCount != 0 || len(got.Conflicts) != 0 {
		t.Errorf("asker alone: conflicts %v name someone the asker may not see", got.Conflicts)
	}
	if c := got.Candidates; len(c) != 1 || c[0].Total != 1 || c[0].FreeCount != 1 || !c[0].AllFree {
		t.Errorf("asker alone: slots %+v, want the asker's own", c)
	}
	if strings.Contains(got.Note, "Maya") || strings.Contains(got.Note, "Jonas") || !strings.Contains(got.Note, "These times count only the calendars you may see.") {
		t.Errorf("asker alone: note %q", got.Note)
	}

	// Maya kept private: the engine counts the asker and Jonas, who is away.
	seen := &availabilityBusiness.Move{
		Ranked: availabilityBusiness.Ranked{
			Suggestions: []availabilityBusiness.Suggestion{{Start: slot, End: slot.Add(time.Hour), Free: []string{me, jonas}}},
			Private:     []string{maya},
		},
		Now:  availabilityBusiness.Suggestion{Start: start, End: end, Free: []string{me}, Away: []string{jonas}},
		Read: []string{me, jonas},
	}
	got, _ = options(seen)
	if !reflect.DeepEqual(got.Conflicts, []string{"Jonas"}) || got.ConflictCount != 1 || strings.Contains(got.Note, "Maya") {
		t.Errorf("Maya kept private: conflicts %v, note %q; want Jonas's conflict alone", got.Conflicts, got.Note)
	}
	if c := got.Candidates; len(c) != 1 || c[0].Total != 2 || c[0].FreeCount != 2 || !c[0].AllFree {
		t.Errorf("Maya kept private: slots %+v, want the asker and Jonas counted, Maya not", c)
	}

	// Jonas's Google calendar couldn't be read: named, never counted free.
	seen.Unread = []string{jonas}
	got, _ = options(seen)
	if c := got.Candidates; len(c) != 1 || c[0].Total != 2 || c[0].FreeCount != 1 || c[0].AllFree {
		t.Errorf("Jonas unread: slots %+v count him free", c)
	}
	if !strings.Contains(got.Note, "Couldn't read Jonas's calendar") || strings.Contains(got.Note, "Maya") {
		t.Errorf("Jonas unread: note %q", got.Note)
	}
}
