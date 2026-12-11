package business

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// moveReads stands in for the calendar under the engine: everyone may be
// seen, hours are those kept in hours, and busy answers each person's read.
// It returns the BusyOptions each person was read with.
func moveReads(t *testing.T, hours map[uuid.UUID]calendarBusiness.WorkingHours, names map[string]string, busy func(person string, opts calendarBusiness.BusyOptions) calendarBusiness.Busy) map[string]calendarBusiness.BusyOptions {
	t.Helper()
	oldB, oldH, oldP, oldS := busyFor, hoursOf, peopleOf, peopleSeenBy
	t.Cleanup(func() { busyFor, hoursOf, peopleOf, peopleSeenBy = oldB, oldH, oldP, oldS })
	var mu sync.Mutex
	asked := map[string]calendarBusiness.BusyOptions{}
	busyFor = func(_ context.Context, person string, _, _ time.Time, opts calendarBusiness.BusyOptions) (calendarBusiness.Busy, error) {
		mu.Lock()
		asked[person] = opts
		mu.Unlock()
		return busy(person, opts), nil
	}
	peopleSeenBy = func(_ context.Context, _ string, people []string) ([]string, []string, error) {
		return people, nil, nil
	}
	hoursOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
		return keptHours(hours), nil
	}
	peopleOf = func(_ context.Context, ids []string) ([]*dgraphStruct.DgraphUser, error) {
		var out []*dgraphStruct.DgraphUser
		for _, id := range ids {
			out = append(out, &dgraphStruct.DgraphUser{Uuid: id, UserName: names[id]})
		}
		return out, nil
	}
	return asked
}

// V-1698: the meeting being moved is no clash with itself for anyone, the
// organiser included, when it is an occurrence of a repeating meeting whose
// Google copy sits in every calendar: each person's busy times are read with
// the occurrence as BusyOptions.Except, the one path that cuts its Google
// copy out too.
func TestMovingLeavesTheMeetingOutOfEveryonesBusy(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	organiser, guest := uuid.New(), uuid.New()
	start := time.Date(2026, 12, 8, 10, 30, 0, 0, ist)
	end := start.Add(30 * time.Minute)
	gid := "series_20261208T050000Z"
	for _, ev := range []*dgraphStruct.DgraphEvent{
		{Uuid: organiser.String() + "_20261208T050000Z", GoogleCalendarEventId: &gid, StartTime: &start, EndTime: &end},
		{Uuid: organiser.String() + "_20261208T050000Z", StartTime: &start, EndTime: &end},
	} {
		asked := moveReads(t, map[uuid.UUID]calendarBusiness.WorkingHours{
			organiser: *week("Asia/Kolkata", calendarBusiness.Span{Start: "09:00", End: "18:00"}),
			guest:     *week("Asia/Kolkata", calendarBusiness.Span{Start: "09:00", End: "18:00"}),
		}, map[string]string{guest.String(): "Maya"}, func(_ string, opts calendarBusiness.BusyOptions) calendarBusiness.Busy {
			// The meeting's own time is in every calendar until it is left out.
			if opts.Except == ev {
				return calendarBusiness.Busy{}
			}
			return calendarBusiness.Busy{Intervals: []calendarBusiness.Interval{{Start: start, End: end}}}
		})
		now := time.Date(2026, 12, 7, 9, 0, 0, 0, ist)
		got, err := Moving(context.Background(), organiser.String(), calendarBusiness.FindTimeInput{Participants: []string{guest.String()}, DurationMinutes: 30, From: now, To: now.AddDate(0, 0, 7)}, ev, now)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []uuid.UUID{organiser, guest} {
			if asked[p.String()].Except != ev {
				t.Errorf("google copy %v: %s's busy times were read with the meeting in them", ev.GoogleCalendarEventId != nil, p)
			}
		}
		if len(got.Now.Away) != 0 || len(got.Now.Free) != 2 || got.Now.Free[0] != organiser.String() {
			t.Errorf("google copy %v: at its own time %+v", ev.GoogleCalendarEventId != nil, got.Now)
		}
		if len(got.Read) != 2 || got.Read[0] != organiser.String() {
			t.Errorf("read %v", got.Read)
		}
	}
}

// V-1698: whom a moved meeting suits is each person's own hours in their own
// zone. 10:30 in Kolkata is 9 PM in Los Angeles and 5 AM in London: neither
// guest is free then, nobody is free outside their own hours at any offered
// time, and with no hour all three keep in common nothing is "Everyone's
// free".
func TestMovingCountsNobodyFreeOutsideTheirOwnHours(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	la, _ := time.LoadLocation("America/Los_Angeles")
	london, _ := time.LoadLocation("Europe/London")
	organiser, ana, jonas := uuid.New(), uuid.New(), uuid.New()
	zones := map[string]*time.Location{organiser.String(): ist, ana.String(): la, jonas.String(): london}
	moveReads(t, map[uuid.UUID]calendarBusiness.WorkingHours{
		organiser: *week("Asia/Kolkata", calendarBusiness.Span{Start: "09:00", End: "18:00"}),
		ana:       *week("America/Los_Angeles", calendarBusiness.Span{Start: "09:00", End: "17:00"}),
		jonas:     *week("Europe/London", calendarBusiness.Span{Start: "09:00", End: "17:00"}),
	}, map[string]string{ana.String(): "Ana", jonas.String(): "Jonas"}, func(string, calendarBusiness.BusyOptions) calendarBusiness.Busy {
		return calendarBusiness.Busy{}
	})
	start := time.Date(2026, 12, 8, 10, 30, 0, 0, ist)
	end := start.Add(30 * time.Minute)
	ev := &dgraphStruct.DgraphEvent{Uuid: uuid.NewString(), StartTime: &start, EndTime: &end}
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, ist)
	got, err := Moving(context.Background(), organiser.String(), calendarBusiness.FindTimeInput{Participants: []string{ana.String(), jonas.String()}, DurationMinutes: 30, From: now, To: now.AddDate(0, 0, 7)}, ev, now)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Now.Free, ",") != organiser.String() || len(got.Now.Away) != 2 {
		t.Errorf("at 10:30 in Kolkata: free %v, away %v", got.Now.Free, got.Now.Away)
	}
	if len(got.Suggestions) == 0 {
		t.Fatal("nothing offered")
	}
	for _, s := range got.Suggestions {
		if s.Reason == "Everyone's free" {
			t.Errorf("%v offered as everyone's free", s.Start.In(ist))
		}
		for _, id := range s.Free {
			ls, le := s.Start.In(zones[id]), s.End.In(zones[id])
			day := time.Date(ls.Year(), ls.Month(), ls.Day(), 0, 0, 0, 0, zones[id])
			close := 17
			if id == organiser.String() {
				close = 18
			}
			if ls.Weekday() == time.Saturday || ls.Weekday() == time.Sunday || ls.Before(day.Add(9*time.Hour)) || le.After(day.Add(time.Duration(close)*time.Hour)) {
				t.Errorf("%v counts %s free at %v their time", s.Start.In(ist), id, ls.Format("Mon 15:04"))
			}
		}
	}
}

// V-1698: what is left out of busy times is Go's alone. A /event/suggestTimes
// body that names an event to leave out is read as if it didn't: everyone is
// read with nothing left out.
func TestASuggestTimesBodyCannotLeaveAnEventOut(t *testing.T) {
	asker, guest := uuid.New(), uuid.New()
	asked := moveReads(t, map[uuid.UUID]calendarBusiness.WorkingHours{}, map[string]string{}, func(string, calendarBusiness.BusyOptions) calendarBusiness.Busy {
		return calendarBusiness.Busy{}
	})
	body := `{"participants":["` + guest.String() + `"],"duration_minutes":30,"from":"2026-12-08T09:00:00Z","to":"2026-12-09T09:00:00Z",` +
		`"except":{"uuid":"review"},"Except":{"uuid":"review"},"exceptEvent":"review"}`
	var in calendarBusiness.FindTimeInput
	if err := json.NewDecoder(strings.NewReader(body)).Decode(&in); err != nil {
		t.Fatal(err)
	}
	if _, err := Suggestions(context.Background(), asker.String(), in, time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 {
		t.Fatalf("read %d people", len(asked))
	}
	for p, opts := range asked {
		if opts.Except != nil {
			t.Errorf("%s read leaving out %+v", p, opts.Except)
		}
	}
}

// V-1698: whose busy times "Find a better time" counts is the calendar's one
// rule (PeopleSeenBy), applied in the engine as the asker. An event Maya made,
// with the asker and Jonas on it, being moved while it is under way: Maya and
// Jonas are busy at its time, the asker isn't. With the workspace keeping
// when members are busy to themselves, only the asker's busy times and hours
// are read, nobody is away at its time and the times offered are the asker's
// own; with them shown and Maya kept private, Maya is named private, never
// read and never away, and only Jonas can't make its time. Every busy read
// starts by the meeting's own start, so its own time is judged.
func TestMovingCountsOnlyWhomTheAskerMaySee(t *testing.T) {
	oldB, oldH, oldP, oldS := busyFor, hoursOf, peopleOf, peopleSeenBy
	t.Cleanup(func() { busyFor, hoursOf, peopleOf, peopleSeenBy = oldB, oldH, oldP, oldS })
	me, maya, jonas := uuid.New(), uuid.New(), uuid.New()
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	now := start.Add(30 * time.Minute)
	event := &dgraphStruct.DgraphEvent{Uuid: "review", StartTime: &start, EndTime: &end,
		CreatedBy:    &dgraphStruct.DgraphUser{Uuid: maya.String(), UserName: "Maya"},
		Participants: []*dgraphStruct.DgraphUser{{Uuid: me.String(), UserName: "Me"}, {Uuid: jonas.String(), UserName: "Jonas"}}}
	alone := &dgraphStruct.DgraphEvent{Uuid: "review", StartTime: &start, EndTime: &end, CreatedBy: &dgraphStruct.DgraphUser{Uuid: me.String()}}
	at := func(from, to int) calendarBusiness.Busy {
		day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
		return calendarBusiness.Busy{Intervals: []calendarBusiness.Interval{{Start: day.Add(time.Duration(from) * time.Hour), End: day.Add(time.Duration(to) * time.Hour)}}}
	}
	busy := map[string]calendarBusiness.Busy{me.String(): at(14, 15), maya.String(): at(9, 18), jonas.String(): at(10, 11)}
	names := map[string]string{me.String(): "Me", maya.String(): "Maya", jonas.String(): "Jonas"}

	var mu sync.Mutex
	var read, askers []string
	var hoursAsked []uuid.UUID
	readFrom := now
	busyFor = func(_ context.Context, person string, from, _ time.Time, _ calendarBusiness.BusyOptions) (calendarBusiness.Busy, error) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, person)
		if from.Before(readFrom) {
			readFrom = from
		}
		return busy[person], nil
	}
	hoursOf = func(_ context.Context, people []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
		hoursAsked = append(hoursAsked, people...)
		out := map[uuid.UUID]calendarBusiness.WorkingHours{}
		for _, p := range people {
			out[p] = *week("UTC", calendarBusiness.Span{Start: "09:00", End: "18:00"})
		}
		return keptHours(out), nil
	}
	peopleOf = func(_ context.Context, ids []string) ([]*dgraphStruct.DgraphUser, error) {
		var out []*dgraphStruct.DgraphUser
		for _, id := range ids {
			out = append(out, &dgraphStruct.DgraphUser{Uuid: id, UserName: names[id]})
		}
		return out, nil
	}
	// The rule as the calendar keeps it: the asker sees their own busy
	// times, and someone else's only while the workspace shows them and that
	// person isn't kept private. It keeps who asked.
	seen := func(policyOn bool, private ...string) {
		read, askers, hoursAsked, readFrom = nil, nil, nil, now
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
	}
	moving := func(ev *dgraphStruct.DgraphEvent, people ...string) *Move {
		t.Helper()
		got, err := Moving(context.Background(), me.String(), calendarBusiness.FindTimeInput{Participants: people, DurationMinutes: 60, From: now, To: now.AddDate(0, 0, 1)}, ev, now)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	everyone := []string{maya.String(), me.String(), jonas.String()}

	seen(false)
	got := moving(event, everyone...)
	if !reflect.DeepEqual(read, []string{me.String()}) || !reflect.DeepEqual(hoursAsked, []uuid.UUID{me}) || !reflect.DeepEqual(askers, []string{me.String()}) {
		t.Errorf("kept to themselves: read the busy times of %v and the hours of %v as %v; want only the asker's, as the asker", read, hoursAsked, askers)
	}
	if len(got.Now.Away) != 0 || !reflect.DeepEqual(got.Now.Free, []string{me.String()}) {
		t.Errorf("kept to themselves: at its own time %+v; want the asker alone, free", got.Now)
	}
	if !reflect.DeepEqual(got.Private, []string{maya.String(), jonas.String()}) || !reflect.DeepEqual(got.Read, []string{me.String()}) {
		t.Errorf("kept to themselves: private %v, read %v", got.Private, got.Read)
	}
	if !readFrom.Equal(start) {
		t.Errorf("kept to themselves: busy times read from %v, not the meeting's own start %v", readFrom, start)
	}
	seen(false)
	if own := moving(alone, me.String()); len(got.Suggestions) == 0 || !reflect.DeepEqual(got.Suggestions, own.Suggestions) {
		t.Errorf("kept to themselves: times %+v, want the asker's own %+v", got.Suggestions, own.Suggestions)
	}

	seen(true, maya.String())
	got = moving(event, everyone...)
	if slices.Contains(read, maya.String()) || slices.Contains(hoursAsked, maya) || !slices.Contains(read, jonas.String()) {
		t.Errorf("Maya kept private: read the busy times of %v and the hours of %v", read, hoursAsked)
	}
	if !reflect.DeepEqual(got.Private, []string{maya.String()}) || !reflect.DeepEqual(got.Read, []string{me.String(), jonas.String()}) {
		t.Errorf("Maya kept private: private %v, read %v; want Maya private, the asker and Jonas read", got.Private, got.Read)
	}
	if !reflect.DeepEqual(got.Now.Away, []string{jonas.String()}) || !reflect.DeepEqual(got.Now.Free, []string{me.String()}) {
		t.Errorf("Maya kept private: at its own time %+v; want Jonas alone away", got.Now)
	}
	if !readFrom.Equal(start) {
		t.Errorf("Maya kept private: busy times read from %v, not the meeting's own start %v", readFrom, start)
	}
	for _, s := range got.Suggestions {
		if slices.Contains(s.Free, maya.String()) || slices.Contains(s.Away, maya.String()) || strings.Contains(s.Reason, "Maya") {
			t.Errorf("Maya kept private: %v counts her: %+v", s.Start, s)
		}
	}
}

// V-1698 (F1): an asker who keeps no hours, asked about with the request's
// hours (Monday to Friday, 09:00-18:00 in Kolkata, as "Find a better time"
// sends them), and a guest who keeps none either, are offered only times
// inside those hours on a weekday in Kolkata: none in the evening, none at
// night, none at the weekend.
func TestMovingKeepsAnAskerWithoutHoursInTheRequestsHours(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	asker, guest := uuid.New(), uuid.New()
	moveReads(t, map[uuid.UUID]calendarBusiness.WorkingHours{}, map[string]string{guest.String(): "Maya"}, func(string, calendarBusiness.BusyOptions) calendarBusiness.Busy {
		return calendarBusiness.Busy{}
	})
	// A Friday, 5 PM in Kolkata: the search runs into the weekend.
	now := time.Date(2026, 12, 4, 17, 0, 0, 0, ist)
	start := time.Date(2026, 12, 8, 10, 30, 0, 0, ist)
	end := start.Add(30 * time.Minute)
	got, err := Moving(context.Background(), asker.String(), calendarBusiness.FindTimeInput{
		Participants:    []string{guest.String()},
		DurationMinutes: 30,
		From:            now,
		To:              now.AddDate(0, 0, 14),
		Hours:           calendarBusiness.WorkingHours{Days: []int{1, 2, 3, 4, 5}, Start: "09:00", End: "18:00", TZ: "Asia/Kolkata"},
	}, &dgraphStruct.DgraphEvent{Uuid: uuid.NewString(), StartTime: &start, EndTime: &end}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Suggestions) == 0 {
		t.Fatal("no times offered")
	}
	for _, s := range got.Suggestions {
		ls, le := s.Start.In(ist), s.End.In(ist)
		closes := time.Date(ls.Year(), ls.Month(), ls.Day(), 18, 0, 0, 0, ist)
		if ls.Weekday() == time.Saturday || ls.Weekday() == time.Sunday || ls.Hour() < 9 || le.After(closes) {
			t.Errorf("%s to %s is outside Monday to Friday, 09:00-18:00 in Kolkata", ls.Format("Mon 2 Jan 15:04"), le.Format("15:04"))
		}
	}
}

// V-1698 (F4): a meeting more than twice the engine's range (28 days) from
// now, ahead or behind, is moved without reading anyone's busy times over the
// whole gap: each read covers at most twice the range, and Now judges nobody,
// the meeting's own time unread.
func TestMovingAFarMeetingReadsAtMostTwiceTheRangeAndJudgesNobodyNow(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	organiser, guest := uuid.New(), uuid.New()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, ist)
	for _, days := range []int{40, -40} {
		moveReads(t, map[uuid.UUID]calendarBusiness.WorkingHours{}, map[string]string{guest.String(): "Maya"}, func(string, calendarBusiness.BusyOptions) calendarBusiness.Busy {
			return calendarBusiness.Busy{}
		})
		var mu sync.Mutex
		var longest time.Duration
		read := busyFor
		busyFor = func(ctx context.Context, person string, from, to time.Time, opts calendarBusiness.BusyOptions) (calendarBusiness.Busy, error) {
			mu.Lock()
			longest = max(longest, to.Sub(from))
			mu.Unlock()
			return read(ctx, person, from, to, opts)
		}
		start := now.AddDate(0, 0, days)
		end := start.Add(30 * time.Minute)
		got, err := Moving(context.Background(), organiser.String(), calendarBusiness.FindTimeInput{
			Participants: []string{guest.String()}, DurationMinutes: 30, From: now, To: now.AddDate(0, 0, 14),
		}, &dgraphStruct.DgraphEvent{Uuid: uuid.NewString(), StartTime: &start, EndTime: &end}, now)
		if err != nil {
			t.Fatal(err)
		}
		if longest == 0 || longest > 2*maxRange {
			t.Errorf("%+d days away: a busy read covered %s, past twice the engine's range (%s)", days, longest, 2*maxRange)
		}
		if len(got.Now.Free) != 0 || len(got.Now.Away) != 0 {
			t.Errorf("%+d days away: Now judged %+v from a time it didn't read", days, got.Now)
		}
	}
}
