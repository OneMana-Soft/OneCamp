package business

import (
	"context"
	"testing"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/AI"
	availabilityBusiness "github.com/akashc777/OneCamp/business/Availability"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// rankingMove stands in for the Availability Engine for an asker who keeps no
// hours of their own and a guest who keeps none: the asker in the hours asked
// when Check takes them, else at any hour (engine.go readPeople), ranked by
// the engine's own Rank over the days asked.
func rankingMove(t *testing.T, guest string, zone *time.Location) {
	t.Helper()
	rankingMoveKeeping(t, guest, zone, nil)
}

// rankingMoveKeeping is rankingMove for an asker who keeps hours as
// KeptHoursOf hands them to the engine (keeps; nil for none): the asker
// searched in those over any the request asked, saved hours in a zone this
// server can't load (SearchedHours.NoZone) in the default hours the request
// hands (FindTimeInput.DefaultHours) (engine.go readPeople), and the engine's
// account of the hours it searched for the asker (Ranked.AskerHours) as the
// engine sets it.
func rankingMoveKeeping(t *testing.T, guest string, zone *time.Location, keeps *calendarBusiness.SearchedHours) {
	t.Helper()
	prev := moveTimes
	t.Cleanup(func() { moveTimes = prev })
	moveTimes = func(_ context.Context, asker string, in calendarBusiness.FindTimeInput, _ *dgraphStruct.DgraphEvent, now time.Time) (*availabilityBusiness.Move, error) {
		searched := calendarBusiness.SearchedHours{Source: calendarBusiness.HoursNone}
		if keeps != nil {
			searched = *keeps
			if searched.NoZone() {
				searched.Hours = in.DefaultHours
			}
		} else if _, err := in.Hours.Check(); err == nil {
			searched = calendarBusiness.SearchedHours{Hours: in.Hours, Source: in.HoursFrom}
		}
		me := availabilityBusiness.Person{ID: asker, Name: "Me"}
		if searched.Source != calendarBusiness.HoursNone {
			h := searched.Hours
			me.Hours = &h
		}
		people := []availabilityBusiness.Person{me, {ID: guest, Name: "Guest"}}
		from, to := availabilityBusiness.SearchedRange(in.From, in.To, now)
		s := availabilityBusiness.Rank(people, availabilityBusiness.Ask{
			Duration: time.Duration(in.DurationMinutes) * time.Minute, Step: 15 * time.Minute,
			From: from, To: to, Earliest: now.Truncate(15 * time.Minute).Add(15 * time.Minute),
			Zone: zone, PerDay: 3, Limit: 12,
		})
		return &availabilityBusiness.Move{Ranked: availabilityBusiness.Ranked{Suggestions: s, AskerHours: searched}, Read: []string{asker, guest}}, nil
	}
}

// V-1698 (G2 a): a request whose hours can't be used as a pair (from 20:00,
// its end out of range) is searched in the default hours, Monday to Friday
// 09:00 to 18:00 where the request is, never at any hour; and the reply says
// which hours it used.
func TestRescheduleWithHoursThatCantBeUsedLooksInTheDefaultHours(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Now().In(ist)
	ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
	rankingMove(t, guest, ist)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, ist, 20, 30)
	if len(resp.Candidates) == 0 {
		t.Fatalf("no times offered (%q), want times in the default hours", resp.Note)
	}
	for _, c := range resp.Candidates {
		s, serr := time.Parse(time.RFC3339, c.Start)
		e, eerr := time.Parse(time.RFC3339, c.End)
		if serr != nil || eerr != nil {
			t.Fatalf("a time that can't be read: %+v", c)
		}
		s, e = s.In(ist), e.In(ist)
		day := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, ist)
		in := s.Weekday() >= time.Monday && s.Weekday() <= time.Friday &&
			!s.Before(day.Add(9*time.Hour)) && !e.After(day.Add(18*time.Hour))
		if !in {
			t.Errorf("offered %s to %s where the request is: outside Monday to Friday, 09:00 to 18:00", s.Format("Mon 2 Jan 15:04"), e.Format("15:04"))
		}
	}
	if want := "The working hours given weren't valid, so I looked between 09:00 and 18:00, Monday to Friday, in your time zone."; resp.Note != want {
		t.Errorf("the reply says %q, want %q", resp.Note, want)
	}
}

// everyTimeInside fails t for a time offered outside Monday to Friday,
// startHour to endHour, where loc is (at least one time offered).
func everyTimeInside(t *testing.T, resp *adapter.ScheduleRescheduleResponse, loc *time.Location, startHour, endHour int) {
	t.Helper()
	if len(resp.Candidates) == 0 {
		t.Fatalf("no times offered (%q), want times from %02d:00 to %02d:00", resp.Note, startHour, endHour)
	}
	for _, c := range resp.Candidates {
		s, serr := time.Parse(time.RFC3339, c.Start)
		e, eerr := time.Parse(time.RFC3339, c.End)
		if serr != nil || eerr != nil {
			t.Fatalf("a time that can't be read: %+v", c)
		}
		s, e = s.In(loc), e.In(loc)
		day := time.Date(s.Year(), s.Month(), s.Day(), 0, 0, 0, 0, loc)
		in := s.Weekday() >= time.Monday && s.Weekday() <= time.Friday &&
			!s.Before(day.Add(time.Duration(startHour)*time.Hour)) && !e.After(day.Add(time.Duration(endHour)*time.Hour))
		if !in {
			t.Errorf("offered %s to %s where the request is: outside Monday to Friday, %02d:00 to %02d:00", s.Format("Mon 2 Jan 15:04"), e.Format("15:04"), startHour, endHour)
		}
	}
}

// V-1698 (I i): a request that gives no working hours (0 and 0) is searched
// in the default hours, Monday to Friday 09:00 to 18:00 where the request
// is, for an asker who keeps none; and the reply says no hours were given.
func TestRescheduleWithNoHoursGivenLooksInTheDefaultHours(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Now().In(ist)
	ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
	rankingMove(t, guest, ist)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, ist, 0, 0)
	everyTimeInside(t, resp, ist, 9, 18)
	if want := "No working hours were given, so I looked between 09:00 and 18:00, Monday to Friday, in your time zone."; resp.Note != want {
		t.Errorf("the reply says %q, want %q", resp.Note, want)
	}
}

// V-1698 (I, pin): a start of 0 with a real end is a pair of hours, from
// midnight, searched as given, with no words about them.
func TestRescheduleFromMidnightLooksInTheHoursGiven(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Now().In(ist)
	ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
	rankingMove(t, guest, ist)
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, ist, 0, 6)
	everyTimeInside(t, resp, ist, 0, 6)
	if resp.Note != "" {
		t.Errorf("the reply says %q, want nothing about the hours given", resp.Note)
	}
}

// V-1698 (I ii): an asker who keeps working hours of their own (10:00 to
// 16:00) is searched in those whatever the request gives (here none), so the
// reply says nothing about hours.
func TestRescheduleWithSavedHoursSaysNothingOfTheHoursGiven(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Now().In(ist)
	ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
	days := map[string][]calendarBusiness.Span{}
	for _, d := range []string{"1", "2", "3", "4", "5"} {
		days[d] = []calendarBusiness.Span{{Start: "10:00", End: "16:00"}}
	}
	rankingMoveKeeping(t, guest, ist, &calendarBusiness.SearchedHours{Hours: calendarBusiness.WorkingHours{TZ: "Asia/Kolkata", Week: days}, Source: calendarBusiness.HoursKept})
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, ist, 0, 0)
	everyTimeInside(t, resp, ist, 10, 16)
	if resp.Note != "" {
		t.Errorf("the reply says %q, want nothing about hours: the asker's own were searched", resp.Note)
	}
}

// V-1698 (I iii): an asker whose saved working hours can't be used is
// searched in the default hours (HoursOf), whatever the request gives (here
// 06:00 to 08:00); and the reply says their saved hours weren't valid.
func TestRescheduleWithSavedHoursThatCantBeUsedSaysSo(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Now().In(ist)
	ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
	rankingMoveKeeping(t, guest, ist, &calendarBusiness.SearchedHours{Hours: weekHours.Default("Asia/Kolkata"), Source: calendarBusiness.HoursKeptInvalid})
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, ist, 6, 8)
	everyTimeInside(t, resp, ist, 9, 18)
	if want := "Your saved working hours weren't valid, so I looked between 09:00 and 18:00, Monday to Friday, in your time zone."; resp.Note != want {
		t.Errorf("the reply says %q, want %q", resp.Note, want)
	}
}

// V-1698 (J 1): a request in a fixed UTC offset (no zone name, its
// utcOffsetMins alone) that gives no working hours is searched in the default
// hours, Monday to Friday 09:00 to 18:00 at that offset; and the reply words
// those hours as asked, at that offset, even where askedHours writes them in
// UTC split at midnight there (-08:00, +13:00) and hoursOnADay puts the two
// stretches back together.
func TestRescheduleAtAFixedOffsetWordsTheHoursAsAskedThere(t *testing.T) {
	for _, mins := range []int{-8 * 60, 5*60 + 30, 13 * 60} {
		loc := scheduleZone(context.Background(), "", mins)
		if loc.String() != "" {
			t.Fatalf("offset %d minutes: the request's zone is named %q, want a fixed offset with no name", mins, loc.String())
		}
		me, guest := uuid.NewString(), uuid.NewString()
		now := time.Now().In(loc)
		ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
		rankingMove(t, guest, loc)
		resp := &adapter.ScheduleRescheduleResponse{}
		rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, loc, 0, 0)
		everyTimeInside(t, resp, loc, 9, 18)
		if want := "No working hours were given, so I looked between 09:00 and 18:00, Monday to Friday, in your time zone."; resp.Note != want {
			t.Errorf("offset %d minutes: the reply says %q, want %q", mins, resp.Note, want)
		}
	}
}

// V-1698 (J 2): a request whose start can't be used and whose end is 24 is
// searched from the default start, 09:00, to the end of the day; and the reply
// words that end "24:00", in a named zone and at a fixed offset whose hours
// cross midnight in UTC (-08:00).
func TestRescheduleWithHoursToTheDayEndWordsTheEndAs2400(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	for _, loc := range []*time.Location{ist, scheduleZone(context.Background(), "", -8*60)} {
		me, guest := uuid.NewString(), uuid.NewString()
		now := time.Now().In(loc)
		ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
		rankingMove(t, guest, loc)
		resp := &adapter.ScheduleRescheduleResponse{}
		rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, loc, -1, 24)
		everyTimeInside(t, resp, loc, 9, 24)
		if want := "The working hours given weren't valid, so I looked between 09:00 and 24:00, Monday to Friday, in your time zone."; resp.Note != want {
			t.Errorf("zone %q: the reply says %q, want %q", loc.String(), resp.Note, want)
		}
	}
}

// V-1698 (J 3): an asker whose saved working hours can't be used is searched
// in the default hours in their SAVED zone (KeptHoursOf), here Asia/Kolkata,
// whatever zone the request is in (here America/New_York); and the reply
// states those hours in the saved zone and names it.
func TestRescheduleWithSavedHoursThatCantBeUsedNamesTheSavedZone(t *testing.T) {
	ist, _ := time.LoadLocation("Asia/Kolkata")
	ny, _ := time.LoadLocation("America/New_York")
	me, guest := uuid.NewString(), uuid.NewString()
	now := time.Now().In(ny)
	ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
	rankingMoveKeeping(t, guest, ny, &calendarBusiness.SearchedHours{Hours: weekHours.Default("Asia/Kolkata"), Source: calendarBusiness.HoursKeptInvalid})
	resp := &adapter.ScheduleRescheduleResponse{}
	rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, ny, 6, 8)
	everyTimeInside(t, resp, ist, 9, 18)
	if want := "Your saved working hours weren't valid, so I looked between 09:00 and 18:00, Monday to Friday, in your saved time zone (Asia/Kolkata)."; resp.Note != want {
		t.Errorf("the reply says %q, want %q", resp.Note, want)
	}
}

// V-1698 (L, fixed offset): a request at a fixed UTC offset (as J 1 makes
// one) from an asker whose saved hours are in a zone this server can't load
// is searched in the default hours where the request is, Monday to Friday
// 09:00 to 18:00 at that offset, which rescheduleSlots hands the engine
// (FindTimeInput.DefaultHours), never 09:00 to 18:00 in UTC; and the reply
// words them at that offset, as the asker's own zone, never "your saved
// time zone (UTC)": UTC isn't their saved zone, which can't be loaded.
func TestRescheduleAtAFixedOffsetWithASavedZoneThatCantLoadLooksInTheDefaultsThere(t *testing.T) {
	for _, mins := range []int{-8 * 60, 5*60 + 30, 13 * 60} {
		loc := scheduleZone(context.Background(), "", mins)
		if loc.String() != "" {
			t.Fatalf("offset %d minutes: the request's zone is named %q, want a fixed offset with no name", mins, loc.String())
		}
		me, guest := uuid.NewString(), uuid.NewString()
		now := time.Now().In(loc)
		ev := rescheduleEvent(now.Add(48*time.Hour).Truncate(time.Hour), me, guest)
		rankingMoveKeeping(t, guest, loc, &calendarBusiness.SearchedHours{Source: calendarBusiness.HoursKeptInvalid})
		resp := &adapter.ScheduleRescheduleResponse{}
		rescheduleSlots(context.Background(), resp, me, ev, now, 14, 30, loc, 6, 8)
		everyTimeInside(t, resp, loc, 9, 18)
		if want := "Your saved working hours weren't valid, so I looked between 09:00 and 18:00, Monday to Friday, in your time zone."; resp.Note != want {
			t.Errorf("offset %d minutes: the reply says %q, want %q", mins, resp.Note, want)
		}
	}
}
