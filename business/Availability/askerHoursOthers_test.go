package business

import (
	"context"
	"reflect"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	weekHours "github.com/akashc777/OneCamp/business/WeekHours"
	"github.com/google/uuid"
)

// V-1698 (K, F1): the hours the engine says it searched for the asker
// (Ranked.AskerHours, which "Find a better time" words for the asker alone)
// are the asker's every time, never another person's: a guest read after
// the asker who keeps hours of their own (HoursKept), or the default hours
// in place of saved hours that can't be used (HoursKeptInvalid), in another
// zone, never stands in for the asker's, whether the asker keeps none (the
// request's hours, or none when those can't be used) or keeps their own.
func TestTheEngineNeverSaysAnotherPersonsHoursAreTheAskers(t *testing.T) {
	asker, guest := uuid.New(), uuid.New()
	askerReads(t)
	asked := calendarBusiness.SearchedHours{Hours: weekHours.Default("Asia/Kolkata"), Source: calendarBusiness.HoursNotGiven}
	own := calendarBusiness.SearchedHours{Hours: *week("Asia/Kolkata", calendarBusiness.Span{Start: "10:00", End: "16:00"}), Source: calendarBusiness.HoursKept}
	for _, c := range []struct {
		name  string
		keeps *calendarBusiness.SearchedHours
		asked calendarBusiness.SearchedHours
		want  calendarBusiness.SearchedHours
	}{
		{"the asker keeps none, the request's hours", nil, asked, asked},
		{"the asker keeps none, none that can be used", nil, calendarBusiness.SearchedHours{}, calendarBusiness.SearchedHours{Source: calendarBusiness.HoursNone}},
		{"the asker keeps their own", &own, asked, own},
	} {
		for guestKeeps, theirs := range map[string]calendarBusiness.SearchedHours{
			"their own":                         {Hours: *week("America/New_York", calendarBusiness.Span{Start: "07:00", End: "11:00"}), Source: calendarBusiness.HoursKept},
			"the defaults for hours not usable": {Hours: weekHours.Default("America/New_York"), Source: calendarBusiness.HoursKeptInvalid},
		} {
			t.Run(c.name+", the guest keeps "+guestKeeps, func(t *testing.T) {
				hoursOf = func(context.Context, []uuid.UUID) (map[uuid.UUID]calendarBusiness.SearchedHours, error) {
					out := map[uuid.UUID]calendarBusiness.SearchedHours{guest: theirs}
					if c.keeps != nil {
						out[asker] = *c.keeps
					}
					return out, nil
				}
				now := time.Now()
				_, _, res, err := readPeople(context.Background(), asker.String(), []string{asker.String(), guest.String()}, now, now.Add(24*time.Hour), c.asked, calendarBusiness.WorkingHours{}, nil)
				if err != nil {
					t.Fatalf("reading: %v", err)
				}
				if got := res.AskerHours; got.Source != c.want.Source || !reflect.DeepEqual(got.Hours, c.want.Hours) {
					t.Errorf("the engine says it searched %+v for the asker, want %+v (the guest keeps %+v)", got, c.want, theirs)
				}
			})
		}
	}
}
