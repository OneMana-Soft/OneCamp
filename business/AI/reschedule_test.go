package business

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/AI"
	availabilityBusiness "github.com/akashc777/OneCamp/business/Availability"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// fakeMove stands in for the Availability Engine's answer for a meeting being
// moved (out, or err when it fails), keeping what it was asked.
type fakeMove struct {
	out   *availabilityBusiness.Move
	err   error
	asker string
	in    calendarBusiness.FindTimeInput
	ev    *dgraphStruct.DgraphEvent
}

func (f *fakeMove) install(t *testing.T) {
	t.Helper()
	prev := moveTimes
	t.Cleanup(func() { moveTimes = prev })
	moveTimes = func(_ context.Context, asker string, in calendarBusiness.FindTimeInput, ev *dgraphStruct.DgraphEvent, _ time.Time) (*availabilityBusiness.Move, error) {
		f.asker, f.in, f.ev = asker, in, ev
		return f.out, f.err
	}
}

// rescheduleEvent is a meeting at start for an organiser and guests.
func rescheduleEvent(start time.Time, organiser string, guests ...string) *dgraphStruct.DgraphEvent {
	end := start.Add(30 * time.Minute)
	ev := &dgraphStruct.DgraphEvent{Uuid: uuid.NewString(), Title: "Review", StartTime: &start, EndTime: &end, CreatedBy: &dgraphStruct.DgraphUser{Uuid: organiser, UserName: "Sam"}}
	for _, g := range guests {
		ev.Participants = append(ev.Participants, &dgraphStruct.DgraphUser{Uuid: g, UserName: "Guest"})
	}
	return ev
}

// V-1698: "Find a better time" asks the engine, which keeps each person in
// their own hours and zone: a guest for whom 10:30 in Kolkata is 9 PM is not
// counted free then, "All free" is every person counted free, and "Currently"
// names the guests the meeting's own time is outside the hours of.
func TestRescheduleNeverCountsAGuestFreeOutsideTheirHours(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, ana, jonas := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 8, 10, 30, 0, 0, ist)
	later := time.Date(2026, 12, 9, 22, 30, 0, 0, ist)
	eng := &fakeMove{out: &availabilityBusiness.Move{
		// The engine's order: everyone free first.
		Ranked: availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{
			{Start: later.UTC(), End: later.Add(30 * time.Minute).UTC(), Free: []string{me, ana, jonas}, Reason: "Everyone's free"},
			{Start: at.UTC(), End: at.Add(30 * time.Minute).UTC(), Free: []string{me}, Away: []string{ana, jonas}, Reason: "1 of 3 free · outside Ana and Jonas's hours"},
		}},
		Now:  availabilityBusiness.Suggestion{Start: at.UTC(), End: at.Add(30 * time.Minute).UTC(), Free: []string{me}, Away: []string{ana, jonas}},
		Read: []string{me, ana, jonas},
	}}
	eng.install(t)
	fakeBusy(t, map[string]calendarBusiness.Busy{}, nil, nil)
	ev := rescheduleEvent(at, me, ana, jonas)
	ev.Participants[0].UserName, ev.Participants[1].UserName = "Ana", "Jonas"
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, time.Date(2026, 12, 7, 9, 0, 0, 0, ist), 7, 30, ist, 9, 18)
	if eng.asker != me || eng.ev != ev || eng.in.DurationMinutes != 30 || strings.Join(eng.in.Participants, ",") != me+","+ana+","+jonas {
		t.Fatalf("engine asked %q %+v %v", eng.asker, eng.in, eng.ev == ev)
	}
	if len(resp.Candidates) != 2 {
		t.Fatalf("candidates %+v", resp.Candidates)
	}
	for _, c := range resp.Candidates {
		if c.AllFree != (c.FreeCount == c.Total) || c.Total != 3 {
			t.Errorf("%s: %+v", c.Start, c)
		}
		if c.Start == at.UTC().Format(time.RFC3339) && (c.AllFree || c.FreeCount != 1) {
			t.Errorf("10:30 in Kolkata counts a guest free outside their hours: %+v", c)
		}
	}
	if !resp.Candidates[0].AllFree || resp.Candidates[0].Start != later.UTC().Format(time.RFC3339) {
		t.Errorf("first %+v, want the time all three keep", resp.Candidates[0])
	}
	if strings.Join(resp.Conflicts, ",") != "Ana,Jonas" || resp.ConflictCount != 2 {
		t.Errorf("currently %v (%d)", resp.Conflicts, resp.ConflictCount)
	}
}

// V-1698: "Currently" for an occurrence of a repeating meeting lists nobody
// for the meeting's own time, the organiser included: the engine is asked
// with the occurrence itself, its Google copy too, left out, and "Currently"
// is that same read's answer for its own time. A plain occurrence with no
// Google copy is asked the same way.
func TestRescheduleCurrentlyListsNobodyForTheMeetingsOwnTime(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, maya := uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 8, 10, 30, 0, 0, ist)
	gid := "series_20261208T050000Z"
	for _, google := range []bool{true, false} {
		ev := rescheduleEvent(at, me, maya)
		ev.Uuid = uuid.NewString() + "_20261208T050000Z"
		if google {
			ev.GoogleCalendarEventId = &gid
		}
		// The meeting's own time is in both calendars until it is left out.
		fakeBusy(t, map[string]calendarBusiness.Busy{me: {Intervals: []calendarBusiness.Interval{{Start: at, End: at.Add(30 * time.Minute)}}}, maya: {Intervals: []calendarBusiness.Interval{{Start: at, End: at.Add(30 * time.Minute)}}}}, nil, nil)
		eng := &fakeMove{out: &availabilityBusiness.Move{
			Now:  availabilityBusiness.Suggestion{Start: at.UTC(), End: at.Add(30 * time.Minute).UTC(), Free: []string{me, maya}},
			Read: []string{me, maya},
		}}
		eng.install(t)
		resp := &adapter.ScheduleRescheduleResponse{}
		rescheduleSlots(context.Background(), resp, me, ev, time.Date(2026, 12, 7, 9, 0, 0, 0, ist), 7, 30, ist, 9, 18)
		if eng.ev != ev {
			t.Errorf("google copy %v: the occurrence wasn't left out of the engine's read", google)
		}
		if len(resp.Conflicts) != 0 || resp.ConflictCount != 0 {
			t.Errorf("google copy %v: currently %v", google, resp.Conflicts)
		}
	}
}

// V-1698: someone whose Google calendar couldn't be read is named and never
// counted free, and someone whose busy times are kept from the asker isn't
// counted at all; when the engine can't read the calendars, nobody is.
func TestRescheduleNamesUnreadCalendarsAndCountsThemBusy(t *testing.T) {
	me, maya, jonas := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	eng := &fakeMove{out: &availabilityBusiness.Move{
		Ranked: availabilityBusiness.Ranked{
			Suggestions: []availabilityBusiness.Suggestion{{Start: at, End: at.Add(30 * time.Minute), Free: []string{me, maya}, Reason: "Everyone's free"}},
			Unread:      []string{maya},
			Private:     []string{jonas},
		},
		Read: []string{me, maya},
	}}
	eng.install(t)
	ev := rescheduleEvent(at.Add(48*time.Hour), me, maya, jonas)
	ev.Participants[0].UserName = "Maya"
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, at.Add(-24*time.Hour), 7, 30, time.UTC, 9, 18)
	if len(resp.Candidates) != 1 || resp.Candidates[0].AllFree || resp.Candidates[0].FreeCount != 1 || resp.Candidates[0].Total != 2 {
		t.Fatalf("candidates %+v", resp.Candidates)
	}
	for _, want := range []string{"Couldn't read Maya's calendar", "These times count only the calendars you may see."} {
		if !strings.Contains(resp.Note, want) {
			t.Errorf("note %q lacks %q", resp.Note, want)
		}
	}
}

// V-1698 (F1): an asker who keeps no working hours of their own (the default:
// HoursOf has only those who saved both hours and a zone) is searched in the
// request's business hours, Monday to Friday in the request's zone, as before
// the engine: the engine is asked with those hours, which stand for the
// asker's until they keep their own. A request with only a fixed UTC offset
// is asked with the same hours written in UTC, and hours out of range with
// their defaults (09:00-18:00).
func TestRescheduleAsksInTheRequestsHoursWhenTheAskerKeepsNone(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 12, 4, 17, 0, 0, 0, ist)
	ev := rescheduleEvent(time.Date(2026, 12, 8, 10, 30, 0, 0, ist), me, guest)
	for _, c := range []struct {
		name           string
		loc            *time.Location
		bhStart, bhEnd int
		zone           string // the hours' zone the engine is asked with
		where          *time.Location
	}{
		{"zone", ist, 9, 18, "Asia/Kolkata", ist},
		{"out of range", ist, 25, 0, "Asia/Kolkata", ist},
		{"offset east", time.FixedZone("", 330*60), 9, 18, "UTC", time.FixedZone("", 330*60)},
		{"offset west", time.FixedZone("", -480*60), 9, 18, "UTC", time.FixedZone("", -480*60)},
	} {
		eng := &fakeMove{out: &availabilityBusiness.Move{Read: []string{me, guest}}}
		eng.install(t)
		rescheduleSlots(context.Background(), &adapter.ScheduleRescheduleResponse{}, me, ev, now, 14, 30, c.loc, c.bhStart, c.bhEnd)
		if _, err := eng.in.Hours.Check(); err != nil {
			t.Errorf("%s: the engine was asked with no hours (%+v: %v), so an asker who keeps none is searched at any hour of any day, the days split in UTC", c.name, eng.in.Hours, err)
			continue
		}
		if eng.in.Hours.TZ != c.zone {
			t.Errorf("%s: asked in zone %q, want %q", c.name, eng.in.Hours.TZ, c.zone)
		}
		// Every quarter hour of a week: in hours exactly when it is Monday
		// to Friday, 09:00 to 18:00, where the request is.
		for m := 0; m < 7*24*60; m += 15 {
			at := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC).Add(time.Duration(m) * time.Minute)
			local := at.In(c.where)
			want := local.Weekday() >= time.Monday && local.Weekday() <= time.Friday && local.Hour() >= 9 && local.Hour() < 18
			if got := eng.in.Hours.Inside(at); got != want {
				t.Errorf("%s: %s where the request is: in hours %v, want %v", c.name, local.Format("Mon 15:04"), got, want)
				break
			}
		}
	}
}

// V-1698 (F3 a): a meeting of more people than the engine compares (20) is
// answered in plain words that say so and ask nothing the person can't do,
// with no times and "Currently" left blank.
func TestRescheduleSaysPlainlyWhenAMeetingHasMorePeopleThanTheEngineCompares(t *testing.T) {
	me := uuid.NewString()
	guests := make([]string, 20)
	for i := range guests {
		guests[i] = uuid.NewString()
	}
	eng := &fakeMove{err: availabilityBusiness.PeopleOverCap(21)}
	eng.install(t)
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, rescheduleEvent(at, me, guests...), at.Add(-24*time.Hour), 7, 30, time.UTC, 9, 18)
	if want := "This meeting has more than 20 people, so I can't find a time that suits everyone."; resp.Note != want {
		t.Errorf("note %q, want %q", resp.Note, want)
	}
	if len(resp.Candidates) != 0 || len(resp.Conflicts) != 0 || resp.ConflictCount != 0 {
		t.Errorf("candidates %+v, currently %v (%d)", resp.Candidates, resp.Conflicts, resp.ConflictCount)
	}
	if len(resp.Participants) != 21 {
		t.Errorf("%d people listed, want the meeting's 21", len(resp.Participants))
	}
}

// V-1698 (F3 b): a window past the engine's 14 days asks the engine for the
// 14 days from now, and the note says 14.
func TestRescheduleAsksTheEngineForAtMostFourteenDays(t *testing.T) {
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	eng := &fakeMove{out: &availabilityBusiness.Move{Read: []string{me, guest}}}
	eng.install(t)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, rescheduleEvent(now.Add(48*time.Hour), me, guest), now, 30, 30, time.UTC, 9, 18)
	if !eng.in.From.Equal(now) || !eng.in.To.Equal(now.AddDate(0, 0, 14)) {
		t.Errorf("asked %s to %s, want the 14 days from %s", eng.in.From, eng.in.To, now)
	}
	if want := "No open slots in the next 14 days within everyone's working hours."; resp.Note != want {
		t.Errorf("note %q, want %q", resp.Note, want)
	}
}

// V-1698 (F3 c): a meeting only its creator is on asks the engine about the
// creator alone and counts one person: a time they're free is all free, 1 of 1.
func TestRescheduleCountsACreatorAloneAsOne(t *testing.T) {
	me := uuid.NewString()
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	eng := &fakeMove{out: &availabilityBusiness.Move{
		Ranked: availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{{Start: at, End: at.Add(30 * time.Minute), Free: []string{me}, Reason: "You're free"}}},
		Read:   []string{me},
	}}
	eng.install(t)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, rescheduleEvent(at.Add(48*time.Hour), me), at.Add(-24*time.Hour), 7, 30, time.UTC, 9, 18)
	if len(eng.in.Participants) != 1 || eng.in.Participants[0] != me {
		t.Errorf("asked about %v, want the creator alone", eng.in.Participants)
	}
	if len(resp.Candidates) != 1 || !resp.Candidates[0].AllFree || resp.Candidates[0].FreeCount != 1 || resp.Candidates[0].Total != 1 {
		t.Errorf("candidates %+v", resp.Candidates)
	}
	if resp.Note != "" {
		t.Errorf("note %q", resp.Note)
	}
}

// V-1698 (F3 d): a meeting longer than any free time asks the engine for its
// own length, gets no time back, and says so: no candidates, the note.
func TestRescheduleSaysSoWhenNoTimeFitsTheMeeting(t *testing.T) {
	me, guest := uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	eng := &fakeMove{out: &availabilityBusiness.Move{Ranked: availabilityBusiness.Ranked{Suggestions: []availabilityBusiness.Suggestion{}}, Read: []string{me, guest}}}
	eng.install(t)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, rescheduleEvent(at, me, guest), at.Add(-24*time.Hour), 7, 240, time.UTC, 9, 18)
	if eng.in.DurationMinutes != 240 {
		t.Errorf("asked for %d minutes, want the meeting's 240", eng.in.DurationMinutes)
	}
	if len(resp.Candidates) != 0 {
		t.Errorf("candidates %+v", resp.Candidates)
	}
	if want := "No open slots in the next 7 days within everyone's working hours."; resp.Note != want {
		t.Errorf("note %q, want %q", resp.Note, want)
	}
}

// V-1698 (F3 e, 761-F2): when the engine can't read the calendars, nobody is
// counted and nobody is named: who the asker may see is the engine's to say
// (PeopleSeenBy), and it didn't answer, so a member kept private (Jonas) is
// neither counted nor named. No time is offered, "Currently" is blank, and
// the note says so plainly.
func TestRescheduleNamesAndCountsNobodyWhenTheCalendarsCantBeRead(t *testing.T) {
	me, maya, jonas := uuid.NewString(), uuid.NewString(), uuid.NewString()
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	eng := &fakeMove{err: errors.New("couldn't read calendars")}
	eng.install(t)
	ev := rescheduleEvent(at.Add(48*time.Hour), me, maya, jonas)
	ev.Participants[0].UserName, ev.Participants[1].UserName = "Maya", "Jonas"
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, at.Add(-24*time.Hour), 7, 30, time.UTC, 9, 18)
	for _, name := range []string{"Jonas", "Maya", "your calendar"} {
		if strings.Contains(resp.Note, name) {
			t.Errorf("note %q names %s", resp.Note, name)
		}
	}
	if len(resp.Candidates) != 0 || len(resp.Conflicts) != 0 {
		t.Errorf("candidates %+v, currently %v", resp.Candidates, resp.Conflicts)
	}
	if want := "I couldn't read the calendars just now, so I can't suggest a time."; resp.Note != want {
		t.Errorf("note %q, want %q", resp.Note, want)
	}
}
