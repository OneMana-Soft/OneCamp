package business

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	"github.com/google/uuid"
)

// V-1698 (K, F3): saved hours in a zone this server can't load are what
// KeptHoursOf says they are (HoursKeptInvalid, with no hours: no zone of
// theirs to put the default hours in), and the engine searches that person
// in the default hours, Monday to Friday 09:00 to 18:00, in the request's
// zone (the zone of the hours asked; UTC when the request has none this
// server can load), never at any hour. The asker's saved hours stand over
// the request's, so the engine says it searched those defaults for the
// asker, from HoursKeptInvalid: the account "Find a better time" words as
// "Your saved working hours weren't valid, so I looked between 09:00 and
// 18:00, Monday to Friday, in your time zone."
// (TestRescheduleWithSavedHoursThatCantBeUsedSaysSo). A guest is counted
// busy outside those defaults, and free inside them.
func TestSavedHoursInAZoneThisServerCantLoadAreTheDefaultHoursInTheRequestsZone(t *testing.T) {
	asker, guest := uuid.New(), uuid.New()
	askerReads(t)
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	unloadable := calendarBusiness.SearchedHours{Source: calendarBusiness.HoursKeptInvalid}
	asked := calendarBusiness.SearchedHours{Hours: weekHours.Weekdays("Asia/Kolkata", 6, 22), Source: calendarBusiness.HoursAsked}
	defaults := weekHours.Default("Asia/Kolkata")
	// inDefaults is whether s to e is Monday to Friday, 09:00 to 18:00, in Kolkata.
	inDefaults := func(s, e time.Time) bool {
		ls, le := s.In(ist), e.In(ist)
		day := time.Date(ls.Year(), ls.Month(), ls.Day(), 0, 0, 0, 0, ist)
		return ls.Weekday() != time.Saturday && ls.Weekday() != time.Sunday && !ls.Before(day.Add(9*time.Hour)) && !le.After(day.Add(18*time.Hour))
	}
	now := time.Now()
	local := now.In(ist)
	ahead := (8 - int(local.Weekday())) % 7
	if ahead == 0 {
		ahead = 7
	}
	monday := time.Date(local.Year(), local.Month(), local.Day()+ahead, 0, 0, 0, 0, ist)

	t.Run("the asker", func(t *testing.T) {
		hoursOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
			return map[uuid.UUID]calendarBusiness.SearchedHours{asker: unloadable}, nil
		}
		got, err := Suggestions(context.Background(), asker.String(), calendarBusiness.FindTimeInput{
			Participants: []string{guest.String()}, DurationMinutes: 60, From: now, To: now.AddDate(0, 0, 7),
			Hours: asked.Hours, HoursFrom: asked.Source,
		}, now)
		if err != nil {
			t.Fatal(err)
		}
		if h := got.AskerHours; h.Source != calendarBusiness.HoursKeptInvalid || !reflect.DeepEqual(h.Hours, defaults) {
			t.Errorf("the engine says it searched %+v for the asker, want the default hours in the request's zone, from HoursKeptInvalid", h)
		}
		free := 0
		for _, s := range got.Suggestions {
			if !slices.Contains(s.Free, asker.String()) {
				continue
			}
			free++
			if !inDefaults(s.Start, s.End) {
				t.Errorf("the asker counts free at %v in Kolkata, outside Monday to Friday 09:00 to 18:00", s.Start.In(ist).Format("Mon 15:04"))
			}
		}
		if free == 0 {
			t.Errorf("no time offered counts the asker free, in %d offered", len(got.Suggestions))
		}
	})

	for _, c := range []struct {
		name  string
		asked calendarBusiness.SearchedHours
		want  calendarBusiness.WorkingHours
	}{
		{"a guest", asked, defaults},
		{"a guest, a request with no zone this server can load", calendarBusiness.SearchedHours{}, weekHours.Default("UTC")},
	} {
		t.Run(c.name, func(t *testing.T) {
			hoursOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
				return map[uuid.UUID]calendarBusiness.SearchedHours{
					asker: {Hours: *week("America/New_York", calendarBusiness.Span{Start: "00:00", End: "24:00"}), Source: calendarBusiness.HoursKept},
					guest: unloadable,
				}, nil
			}
			people, _, _, err := readPeople(context.Background(), asker.String(), []string{asker.String(), guest.String()}, now, now.AddDate(0, 0, 14), c.asked, calendarBusiness.WorkingHours{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(people) != 2 || people[1].Hours == nil || !reflect.DeepEqual(*people[1].Hours, c.want) {
				t.Fatalf("the guest is searched in %+v, want %+v", people[len(people)-1].Hours, c.want)
			}
			if c.want.TZ != "Asia/Kolkata" {
				return
			}
			for _, at := range []struct {
				says string
				from time.Time
				free bool
			}{
				{"Monday 10:00", monday.Add(10 * time.Hour), true},
				{"Monday 19:00", monday.Add(19 * time.Hour), false},
				{"Saturday 10:00", monday.AddDate(0, 0, 5).Add(10 * time.Hour), false},
			} {
				if got := slices.Contains(At(people, at.from, at.from.Add(time.Hour)).Free, guest.String()); got != at.free {
					t.Errorf("the guest counts free at %s in Kolkata: %v, want %v", at.says, got, at.free)
				}
			}
		})
	}
}

// V-1698 (L, fixed offset): a request at a fixed UTC offset carries its
// hours written in UTC, so the zone of the hours asked is UTC there; the
// engine searches an asker whose saved zone this server can't load in the
// default hours the request hands (FindTimeInput.DefaultHours: 09:00 to
// 18:00 at +03:00, 06:00 to 15:00 in UTC), never 09:00 to 18:00 in UTC,
// and says it searched those for the asker, from HoursKeptInvalid.
func TestSavedHoursInAZoneThisServerCantLoadAtAFixedOffsetAreTheDefaultsHandedThere(t *testing.T) {
	asker, guest := uuid.New(), uuid.New()
	askerReads(t)
	hoursOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
		return map[uuid.UUID]calendarBusiness.SearchedHours{asker: {Source: calendarBusiness.HoursKeptInvalid}}, nil
	}
	plus3 := time.FixedZone("", 3*60*60)
	handed := weekHours.Weekdays("UTC", 6, 15)
	now := time.Now()
	got, err := Suggestions(context.Background(), asker.String(), calendarBusiness.FindTimeInput{
		Participants: []string{guest.String()}, DurationMinutes: 60, From: now, To: now.AddDate(0, 0, 7),
		Hours: weekHours.Weekdays("UTC", 3, 19), HoursFrom: calendarBusiness.HoursAsked, DefaultHours: handed,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if h := got.AskerHours; h.Source != calendarBusiness.HoursKeptInvalid || !reflect.DeepEqual(h.Hours, handed) {
		t.Errorf("the engine says it searched %+v for the asker, want the default hours the request handed, from HoursKeptInvalid", h)
	}
	free := 0
	for _, s := range got.Suggestions {
		if !slices.Contains(s.Free, asker.String()) {
			continue
		}
		free++
		ls, le := s.Start.In(plus3), s.End.In(plus3)
		day := time.Date(ls.Year(), ls.Month(), ls.Day(), 0, 0, 0, 0, plus3)
		if ls.Weekday() == time.Saturday || ls.Weekday() == time.Sunday || ls.Before(day.Add(9*time.Hour)) || le.After(day.Add(18*time.Hour)) {
			t.Errorf("the asker counts free at %s at +03:00, outside Monday to Friday 09:00 to 18:00", ls.Format("Mon 15:04"))
		}
	}
	if free == 0 {
		t.Errorf("no time offered counts the asker free, in %d offered", len(got.Suggestions))
	}
}
