//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	aiBusiness "github.com/akashc777/OneCamp/business/AI" // registers the tool executors
	eventController "github.com/akashc777/OneCamp/controllers/Calendar"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// The assistant's calendar_find_time on the real stores (calendar gcal-16 C):
// it answers from the Availability engine the API's find_time runs, as the
// member asking. Two members keep working hours in their own zones and one
// has a meeting; every time it offers is inside both members' hours and
// clear of the meeting, and the meeting's title is never read out.
//
// Setup reused: calendarStores and seedCalendarPerson
// (calendar_events_test.go), setPref (preferences_test.go), v2 with
// eventController.CreateCalendarEvent (calendar_store_test.go), rfc.
func TestTheAssistantSuggestsTimesFromTheAvailabilityEngine(t *testing.T) {
	env, dg := calendarStores(t)
	sam := seedCalendarPerson(t, env.PG, dg, "Sam")
	jonas := seedCalendarPerson(t, env.PG, dg, "Jonas")
	week := func(start, end string) string {
		days := map[string][]map[string]string{}
		for d := 1; d <= 5; d++ {
			days[strconv.Itoa(d)] = []map[string]string{{"start": start, "end": end}}
		}
		raw, _ := json.Marshal(days)
		return string(raw)
	}
	// Sam, who asks, keeps 15:00–20:00 in India (09:30–14:30 UTC); Jonas
	// 09:00–17:00 in London (09:00–17:00 UTC in winter, 08:00–16:00 in
	// summer). Sam's hours bind: Jonas is free from 09:00 UTC and after 14:30,
	// so an answer that reads Jonas's calendar alone, not the asker's, offers
	// a time outside Sam's hours.
	for who, prefs := range map[string][2]string{"Sam": {"Asia/Kolkata", week("15:00", "20:00")}, "Jonas": {"Europe/London", week("09:00", "17:00")}} {
		p := sam
		if who == "Jonas" {
			p = jonas
		}
		if code, body := setPref(t, p, "zone", `"`+prefs[0]+`"`); code != http.StatusOK {
			t.Fatalf("%s's zone: %d %s", who, code, body)
		}
		if code, body := setPref(t, p, "calendar.working_hours", prefs[1]); code != http.StatusOK {
			t.Fatalf("%s's hours: %d %s", who, code, body)
		}
	}

	// A Monday at least a week out, and Jonas's meeting at 10:00–11:00 London.
	london, _ := time.LoadLocation("Europe/London")
	kolkata, _ := time.LoadLocation("Asia/Kolkata")
	d := time.Now().In(london).AddDate(0, 0, 7)
	for d.Weekday() != time.Monday {
		d = d.AddDate(0, 0, 1)
	}
	day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, london)
	busyFrom := time.Date(d.Year(), d.Month(), d.Day(), 10, 0, 0, 0, london)
	busyTo := busyFrom.Add(time.Hour)
	const secret = "Acquisition talks with Northwind"
	when := `"start":{"at":"` + rfc(busyFrom) + `","zone":"Europe/London"},"end":{"at":"` + rfc(busyTo) + `"}`
	if code, body := v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", jonas, `{"title":"`+secret+`",`+when+`}`, ""); code != http.StatusCreated {
		t.Fatalf("Jonas's meeting: %d %v", code, body)
	}

	findTime := ai.Executors["calendar_find_time"]
	if findTime == nil {
		t.Fatal("calendar_find_time has no executor")
	}
	// Read out in UTC, so the times below are UTC.
	ctx := aiBusiness.WithReaderZone(context.Background(), "UTC")
	out, _, err := findTime(ctx, ai.ProposedAction{ToolName: "calendar_find_time", Params: map[string]string{
		"participants": jonas.UserDgraphInfo.Uuid, "duration_minutes": "30", "from": rfc(day), "to": rfc(day.Add(24 * time.Hour)),
	}}, sam.UserDgraphInfo.Uuid)
	if err != nil {
		t.Fatalf("find time: %v", err)
	}
	if strings.Contains(out, secret) || strings.Contains(out, "Northwind") {
		t.Errorf("the answer reads out Jonas's meeting:\n%s", out)
	}
	slots := regexp.MustCompile(`(\d\d):(\d\d)–(\d\d):(\d\d)`).FindAllStringSubmatch(out, -1)
	if len(slots) == 0 || len(slots) > 5 {
		t.Fatalf("want 1 to 5 times, got %d:\n%s", len(slots), out)
	}
	at := func(h, m string) time.Time {
		hh, _ := strconv.Atoi(h)
		mm, _ := strconv.Atoi(m)
		return time.Date(day.Year(), day.Month(), day.Day(), hh, mm, 0, 0, time.UTC)
	}
	for _, s := range slots {
		start, end := at(s[1], s[2]), at(s[3], s[4])
		ls, le := start.In(london), end.In(london)
		ks, ke := start.In(kolkata), end.In(kolkata)
		if ls.Hour() < 9 || le.After(time.Date(ls.Year(), ls.Month(), ls.Day(), 17, 0, 0, 0, london)) {
			t.Errorf("%s is outside Jonas's hours (London %s–%s)", s[0], ls.Format("15:04"), le.Format("15:04"))
		}
		if ks.Before(time.Date(ks.Year(), ks.Month(), ks.Day(), 15, 0, 0, 0, kolkata)) || ke.After(time.Date(ks.Year(), ks.Month(), ks.Day(), 20, 0, 0, 0, kolkata)) {
			t.Errorf("%s is outside Sam's hours (India %s–%s)", s[0], ks.Format("15:04"), ke.Format("15:04"))
		}
		if start.Before(busyTo) && end.After(busyFrom) {
			t.Errorf("%s overlaps Jonas's meeting", s[0])
		}
	}
	if !strings.Contains(out, "Jonas") {
		t.Errorf("the answer doesn't say who is free:\n%s", out)
	}
}
