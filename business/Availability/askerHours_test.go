package business

import (
	"context"
	"reflect"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// V-1698 (I, engine side): the engine says which hours it searched for the
// asker and where they came from, the one account "Find a better time"
// words them from: the asker's own saved hours, or the default hours HoursOf
// hands back for saved hours that can't be used, over any the request asked;
// else the request's hours with the request's own account of them; else none
// (any hour). The hours it says are the hours the asker is searched in.
func TestTheEngineSaysWhichHoursItSearchedForTheAsker(t *testing.T) {
	asker := uuid.New()
	askerReads(t)
	searched := func(h calendarBusiness.WorkingHours, from calendarBusiness.HoursSource) calendarBusiness.SearchedHours {
		return calendarBusiness.SearchedHours{Hours: h, Source: from}
	}
	kept := searched(*week("Asia/Kolkata", calendarBusiness.Span{Start: "10:00", End: "16:00"}), calendarBusiness.HoursKept)
	keptBad := searched(weekHours.Default("Asia/Kolkata"), calendarBusiness.HoursKeptInvalid)
	defaults := weekHours.Default("Asia/Kolkata")
	mornings := weekHours.Weekdays("Asia/Kolkata", 8, 12)
	for _, c := range []struct {
		name  string
		keeps *calendarBusiness.SearchedHours
		asked calendarBusiness.SearchedHours
		want  calendarBusiness.SearchedHours
	}{
		{"their own saved hours, none given", &kept, searched(defaults, calendarBusiness.HoursNotGiven), kept},
		{"their own saved hours, others given", &kept, searched(mornings, calendarBusiness.HoursAsked), kept},
		{"saved hours that can't be used", &keptBad, searched(mornings, calendarBusiness.HoursAsked), keptBad},
		{"none saved, none given", nil, searched(defaults, calendarBusiness.HoursNotGiven), searched(defaults, calendarBusiness.HoursNotGiven)},
		{"none saved, given hours that can't be used", nil, searched(defaults, calendarBusiness.HoursAskedInvalid), searched(defaults, calendarBusiness.HoursAskedInvalid)},
		{"none saved, hours given", nil, searched(mornings, calendarBusiness.HoursAsked), searched(mornings, calendarBusiness.HoursAsked)},
		{"none saved, none that can be used", nil, searched(calendarBusiness.WorkingHours{}, calendarBusiness.HoursAsked), calendarBusiness.SearchedHours{Source: calendarBusiness.HoursNone}},
	} {
		t.Run(c.name, func(t *testing.T) {
			hoursOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
				out := map[uuid.UUID]calendarBusiness.SearchedHours{}
				if c.keeps != nil {
					out[asker] = *c.keeps
				}
				return out, nil
			}
			now := time.Now()
			people, _, res, err := readPeople(context.Background(), asker.String(), []string{asker.String()}, now, now.Add(24*time.Hour), c.asked, calendarBusiness.WorkingHours{}, nil)
			if err != nil {
				t.Fatalf("reading the asker: %v", err)
			}
			if got := res.AskerHours; got.Source != c.want.Source || !reflect.DeepEqual(got.Hours, c.want.Hours) {
				t.Errorf("the engine says it searched %+v for the asker, want %+v", got, c.want)
			}
			var in *calendarBusiness.WorkingHours
			if c.want.Source != calendarBusiness.HoursNone {
				h := c.want.Hours
				in = &h
			}
			if !reflect.DeepEqual(people[0].Hours, in) {
				t.Errorf("the asker is searched in %+v, want %+v", people[0].Hours, in)
			}
		})
	}
}

// askerReads stands in for the engine's reads in the rows on the asker's
// hours: nobody is busy, the asker sees everyone, and nobody has a name.
// Each row sets hoursOf (KeptHoursOf's answer) itself.
func askerReads(t *testing.T) {
	t.Helper()
	oldB, oldH, oldS, oldP := busyFor, hoursOf, peopleSeenBy, peopleOf
	t.Cleanup(func() { busyFor, hoursOf, peopleSeenBy, peopleOf = oldB, oldH, oldS, oldP })
	busyFor = func(context.Context, string, time.Time, time.Time, calendarBusiness.BusyOptions) (calendarBusiness.Busy, error) {
		return calendarBusiness.Busy{}, nil
	}
	peopleSeenBy = func(_ context.Context, _ string, people []string) ([]string, []string, error) {
		return people, nil, nil
	}
	peopleOf = func(context.Context, []string) ([]*dgraphStruct.DgraphUser, error) { return nil, nil }
}
