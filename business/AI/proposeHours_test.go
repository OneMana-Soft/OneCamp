package business

import (
	"context"
	"testing"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/AI"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
)

// V-1698 (K, F2): a request's business hours as searched and where they
// came from: none given (0/0) is the default hours, Monday to Friday 09:00
// to 18:00; a pair that can be used is that pair; a pair that can't is the
// default hours.
func TestScheduleBusinessHoursSayWhereTheyCameFrom(t *testing.T) {
	for _, c := range []struct {
		start, end         int
		wantStart, wantEnd int
		from               calendarBusiness.HoursSource
	}{
		{0, 0, 9, 18, calendarBusiness.HoursNotGiven},
		{8, 12, 8, 12, calendarBusiness.HoursAsked},
		{20, 10, 9, 18, calendarBusiness.HoursAskedInvalid},
	} {
		start, end, from := scheduleBusinessHours(c.start, c.end)
		if start != c.wantStart || end != c.wantEnd || from != c.from {
			t.Errorf("%d to %d is searched as %d to %d from %v, want %d to %d from %v", c.start, c.end, start, end, from, c.wantStart, c.wantEnd, c.from)
		}
	}
}

// V-1698 (K, F2): a proposal that gives no business hours (0/0) offers
// times only Monday to Friday, 09:00 to 18:00, in the request's zone: the
// default hours, never from midnight.
func TestProposeWithNoHoursGivenLooksInTheDefaultHours(t *testing.T) {
	fakeSeen(t, true)
	prev := readBusy
	t.Cleanup(func() { readBusy = prev })
	readBusy = func(context.Context, string, time.Time, time.Time, calendarBusiness.BusyOptions) (calendarBusiness.Busy, error) {
		return calendarBusiness.Busy{}, nil
	}
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	resp := &adapter.ScheduleProposeResponse{Participants: []adapter.ScheduleParticipant{{UUID: "me", Name: "You"}}}
	proposeSlots(context.Background(), resp, "me", []string{"me"}, time.Now().UTC(), 7, 60, ist, 0, 0)
	if len(resp.Candidates) == 0 {
		t.Fatalf("no time offered (note %q)", resp.Note)
	}
	for _, c := range resp.Candidates {
		s, err1 := time.Parse(time.RFC3339, c.Start)
		e, err2 := time.Parse(time.RFC3339, c.End)
		if err1 != nil || err2 != nil {
			t.Fatalf("a time offered can't be read: %q to %q", c.Start, c.End)
		}
		ls, le := s.In(ist), e.In(ist)
		day := time.Date(ls.Year(), ls.Month(), ls.Day(), 0, 0, 0, 0, ist)
		if ls.Weekday() == time.Saturday || ls.Weekday() == time.Sunday || ls.Before(day.Add(9*time.Hour)) || le.After(day.Add(18*time.Hour)) {
			t.Errorf("offered %s to %s in Kolkata, outside Monday to Friday 09:00 to 18:00", ls.Format("Mon 15:04"), le.Format("15:04"))
		}
	}
}
