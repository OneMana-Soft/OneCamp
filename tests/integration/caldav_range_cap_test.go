//go:build integration

package integration_test

// gcal-8 H5a: the CalDAV reads take each calendar's events with
// RangeOnEachCalendar, which caps every calendar on its own, so what a
// calendar holds read beside others is what it holds read alone (a home's
// ctag and each calendar's own). Against real Postgres 12: Ana's and Ben's
// calendars each hold three events in the window, interleaved by start; a cap
// of one gives each calendar its first, a cap of two its first two. A cap
// over all of them together would give Ana's first alone, then Ana's and
// Ben's first.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestCalDAVRangeCapsEachCalendar$' -v

import (
	"context"
	"slices"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	calendarModel "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
)

func TestCalDAVRangeCapsEachCalendar(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	env, dg := calendarStores(t)
	ctx := context.Background()

	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	events := calendarBusiness.Events
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	at := func(h int) calendarBusiness.When {
		x := start.Add(time.Duration(h) * time.Hour)
		return calendarBusiness.When{At: &x, Zone: "UTC"}
	}
	// Ana's at hours 0, 2 and 4; Ben's at 1, 3 and 5.
	for i, title := range []string{"Ana one cap", "Ben one cap", "Ana two cap", "Ben two cap", "Ana three cap", "Ben three cap"} {
		person := ana
		if i%2 == 1 {
			person = ben
		}
		if _, err := events.Create(ctx, person, calendarBusiness.EventInput{Title: title, Start: at(i), End: at(i + 1)}); err != nil {
			t.Fatalf("%s: %v", title, err)
		}
	}
	anaCal, err := events.PersonCalendar(ctx, ana, ana.UserDgraphInfo.Uuid)
	if err != nil {
		t.Fatal(err)
	}
	benCal, err := events.PersonCalendar(ctx, ben, ben.UserDgraphInfo.Uuid)
	if err != nil {
		t.Fatal(err)
	}
	if anaCal == benCal {
		t.Fatalf("Ana and Ben share calendar %s", anaCal)
	}

	w := calendarModel.Window{
		From: start.Add(-time.Hour), To: start.Add(24 * time.Hour),
		FromDate: start.Add(-48 * time.Hour).Format("2006-01-02"), ToDate: start.Add(48 * time.Hour).Format("2006-01-02"),
	}
	onEach := func(limit int) map[uuid.UUID][]string {
		t.Helper()
		rows, err := calendarModel.RangeOnEachCalendar(ctx, env.PG, []uuid.UUID{anaCal, benCal}, w, limit)
		if err != nil {
			t.Fatalf("cap %d: %v", limit, err)
		}
		got := map[uuid.UUID][]string{}
		for _, e := range rows {
			got[e.CalendarID] = append(got[e.CalendarID], e.Title)
		}
		for _, titles := range got {
			slices.Sort(titles)
		}
		return got
	}
	for _, c := range []struct {
		limit    int
		ana, ben []string
	}{
		{1, []string{"Ana one cap"}, []string{"Ben one cap"}},
		{2, []string{"Ana one cap", "Ana two cap"}, []string{"Ben one cap", "Ben two cap"}},
	} {
		got := onEach(c.limit)
		if len(got) != 2 || !slices.Equal(got[anaCal], c.ana) || !slices.Equal(got[benCal], c.ben) {
			t.Errorf("cap %d on each calendar: Ana's %v, Ben's %v, %d calendars; want Ana's %v and Ben's %v",
				c.limit, got[anaCal], got[benCal], len(got), c.ana, c.ben)
		}
	}
}
