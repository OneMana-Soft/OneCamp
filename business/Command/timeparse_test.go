package business

import (
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
)

func TestParseWhen_RelativeDurations(t *testing.T) {
	cases := []struct {
		phrase  string
		minWait time.Duration
		maxWait time.Duration
	}{
		{"in 20 minutes", 19 * time.Minute, 21 * time.Minute},
		{"in 2 hours", 119 * time.Minute, 121 * time.Minute},
		{"in 1 day", 23 * time.Hour, 25 * time.Hour},
	}
	for _, c := range cases {
		got, err := ParseWhen(c.phrase, "UTC")
		if err != nil {
			t.Fatalf("ParseWhen(%q) error: %v", c.phrase, err)
		}
		wait := time.Until(got.At)
		if wait < c.minWait || wait > c.maxWait {
			t.Errorf("ParseWhen(%q) fires in %v, want between %v and %v", c.phrase, wait, c.minWait, c.maxWait)
		}
		if got.Recurrence != "" {
			t.Errorf("ParseWhen(%q) should be one-shot, got recurrence %q", c.phrase, got.Recurrence)
		}
	}
}

func TestParseWhen_Recurring(t *testing.T) {
	got, err := ParseWhen("every monday at 10:00", "UTC")
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if !strings.Contains(got.Recurrence, "FREQ=WEEKLY") || !strings.Contains(got.Recurrence, "MO") {
		t.Errorf("expected weekly Monday recurrence, got %q", got.Recurrence)
	}
	if got.At.Weekday() != time.Monday {
		t.Errorf("first fire should be a Monday, got %v", got.At.Weekday())
	}
	if got.At.Hour() != 10 {
		t.Errorf("expected hour 10, got %d", got.At.Hour())
	}
}

func TestParseWhen_EveryDay(t *testing.T) {
	got, err := ParseWhen("every day at 9am", "UTC")
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if got.Recurrence != "FREQ=DAILY" {
		t.Errorf("expected FREQ=DAILY, got %q", got.Recurrence)
	}
	if got.At.Hour() != 9 {
		t.Errorf("expected hour 9, got %d", got.At.Hour())
	}
}

func TestParseWhen_TomorrowAt(t *testing.T) {
	got, err := ParseWhen("tomorrow at 3pm", "UTC")
	if err != nil {
		t.Fatalf("error: %v", err)
	}
	if got.At.Hour() != 15 {
		t.Errorf("expected hour 15 (3pm), got %d", got.At.Hour())
	}
	if got.At.Before(time.Now()) {
		t.Errorf("tomorrow should be in the future, got %v", got.At)
	}
}

func TestParseWhen_Invalid(t *testing.T) {
	if _, err := ParseWhen("sometime soonish", "UTC"); err == nil {
		t.Errorf("expected error for unparseable phrase")
	}
}

// A deadline phrase names a day counted from today where now is (V-1688): a
// weekday is that day in the coming seven days, today excluded, as a task
// extraction's calendar lists them. 1 Dec 2026 is a Tuesday.
func TestRelativeDay(t *testing.T) {
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Skip("no zone database")
	}
	now := time.Date(2026, 12, 1, 23, 30, 0, 0, ist)
	for phrase, want := range map[string]string{
		"today": "2026-12-01", "Tomorrow": "2026-12-02", "due tomorrow.": "2026-12-02",
		"Friday": "2026-12-04", "by Friday": "2026-12-04", "before  thurs": "2026-12-03", "on Fri,": "2026-12-04",
		"Tuesday": "2026-12-08", "by Monday": "2026-12-07", "until Wednesday": "2026-12-02",
	} {
		day, ok := RelativeDay(phrase, now)
		if !ok || day.Format(time.DateOnly) != want || day.Location() != ist || day.Hour() != 0 {
			t.Errorf("%q: got %v (ok %v), want %s at midnight in Asia/Kolkata", phrase, day, ok, want)
		}
	}
	for _, phrase := range []string{"", "by", "3 Dec", "end of the week", "by fr", "this Friday or Monday", "2026-12-04",
		"the Friday after next", "last Friday", "next week", "Friday this week", "next tomorrow", "Friday Monday"} {
		if day, ok := RelativeDay(phrase, now); ok {
			t.Errorf("%q should be left to the caller, got %v", phrase, day)
		}
	}

	// Where a clock change skips midnight, the day still starts that day, at
	// its first instant (helpers.StartOfDay), not at 23:00 the day before.
	// Havana skips the midnight that starts Sun 8 Mar 2026 (23:59:59 is
	// followed by 01:00), Santiago the one that starts Sun 6 Sep 2026, the
	// Azores the one that starts Sun 29 Mar 2026. Asked at noon.
	for _, c := range []struct{ zone, today, phrase, want string }{
		{"America/Havana", "2026-03-07", "next Sunday", "2026-03-08"},
		{"America/Havana", "2026-03-07", "Sunday", "2026-03-08"},
		{"America/Havana", "2026-03-07", "tomorrow", "2026-03-08"},
		{"America/Havana", "2026-03-08", "today", "2026-03-08"},
		{"America/Havana", "2026-03-08", "tomorrow", "2026-03-09"},
		{"America/Havana", "2026-03-08", "Sunday", "2026-03-15"},
		{"America/Havana", "2026-03-01", "next week Sunday", "2026-03-08"},
		{"America/Santiago", "2026-09-05", "by Sunday", "2026-09-06"},
		{"America/Santiago", "2026-09-01", "this Sunday", "2026-09-06"},
		{"America/Santiago", "2026-08-30", "Sunday next week", "2026-09-06"},
		{"Atlantic/Azores", "2026-03-28", "next Sunday", "2026-03-29"},
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Skip("no zone database")
		}
		day, err := time.Parse(time.DateOnly, c.today)
		if err != nil {
			t.Fatal(err)
		}
		want, err := time.Parse(time.DateOnly, c.want)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := RelativeDay(c.phrase, time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, loc))
		if first := helpers.StartOfDay(want.Year(), want.Month(), want.Day(), loc); !ok || !got.Equal(first) || got.Location() != loc {
			t.Errorf("%s %s: %q got %v (ok %v), want %v", c.zone, c.today, c.phrase, got, ok, first)
		}
	}

	// Every weekday phrase is counted on the asker's own clock, in a zone
	// behind UTC (22:30 in Honolulu, the next day in UTC) and one ahead (00:30
	// in Kiritimati, the day before in UTC), asked on the weekday itself, on
	// the day before and on a Sunday. coming is the day "Friday", "by Friday",
	// "this Friday" and "next Friday" all name: the weekday's first day after
	// today, one to seven days on. nextWeek is the day "next week Friday"
	// names: that weekday in the week after today's, weeks starting on Monday.
	// 6 Dec 2026 is a Sunday, 7 Dec a Monday.
	coming := []string{"%s", "on %s", "by %s", "due %s", "this %s", "next %s", "by next %s", "on this %s",
		"due by next %s", "until the next %s", "this coming %s", "before the coming %s,"}
	nextWeek := []string{"next week %s", "by next week %s", "%s next week", "due %s next week.", "next week on %s"}
	for _, zone := range []struct {
		name       string
		hour, mins int
	}{{"Pacific/Honolulu", 22, 30}, {"Pacific/Kiritimati", 0, 30}} {
		loc, err := time.LoadLocation(zone.name)
		if err != nil {
			t.Skip("no zone database")
		}
		for _, c := range []struct{ weekday, today, coming, nextWeek string }{
			// the weekday itself
			{"Monday", "2026-12-07", "2026-12-14", "2026-12-14"}, {"Tuesday", "2026-12-08", "2026-12-15", "2026-12-15"},
			{"Wednesday", "2026-12-09", "2026-12-16", "2026-12-16"}, {"Thursday", "2026-12-10", "2026-12-17", "2026-12-17"},
			{"Friday", "2026-12-11", "2026-12-18", "2026-12-18"}, {"Saturday", "2026-12-12", "2026-12-19", "2026-12-19"},
			{"Sunday", "2026-12-13", "2026-12-20", "2026-12-20"},
			// the day before: a Sunday ends its week, so next week's Monday is the next day
			{"Monday", "2026-12-06", "2026-12-07", "2026-12-07"}, {"Tuesday", "2026-12-07", "2026-12-08", "2026-12-15"},
			{"Wednesday", "2026-12-08", "2026-12-09", "2026-12-16"}, {"Thursday", "2026-12-09", "2026-12-10", "2026-12-17"},
			{"Friday", "2026-12-10", "2026-12-11", "2026-12-18"}, {"Saturday", "2026-12-11", "2026-12-12", "2026-12-19"},
			{"Sunday", "2026-12-12", "2026-12-13", "2026-12-20"},
			// a Sunday: next week is the coming seven days
			{"Tuesday", "2026-12-06", "2026-12-08", "2026-12-08"}, {"Wednesday", "2026-12-06", "2026-12-09", "2026-12-09"},
			{"Thursday", "2026-12-06", "2026-12-10", "2026-12-10"}, {"Friday", "2026-12-06", "2026-12-11", "2026-12-11"},
			{"Saturday", "2026-12-06", "2026-12-12", "2026-12-12"}, {"Sunday", "2026-12-06", "2026-12-13", "2026-12-13"},
		} {
			day, err := time.Parse(time.DateOnly, c.today)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(day.Year(), day.Month(), day.Day(), zone.hour, zone.mins, 0, 0, loc)
			for _, class := range []struct {
				shapes []string
				want   string
			}{{coming, c.coming}, {nextWeek, c.nextWeek}} {
				want := class.want
				for _, shape := range class.shapes {
					for _, name := range []string{c.weekday, strings.ToLower(c.weekday), strings.ToUpper(c.weekday), c.weekday[:3]} {
						phrase := strings.Replace(shape, "%s", name, 1)
						for _, p := range []string{phrase, strings.ToUpper(phrase)} {
							got, ok := RelativeDay(p, now)
							if !ok || got.Format(time.DateOnly) != want || got.Location() != loc || got.Hour() != 0 {
								t.Errorf("%s %s %s: %q got %v (ok %v), want %s at midnight", zone.name, c.today, now.Weekday(), p, got, ok, want)
							}
						}
					}
				}
			}
		}
	}
}

// A recurring reminder's first weekday ("every Friday") is today while its
// time is still to come, else that weekday's next day, one to seven days on.
func TestNextWeekdayAtTime(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) // Tuesday 10:00
	for _, c := range []struct {
		wd         time.Weekday
		hour, want int // want: the day of December
	}{
		{time.Tuesday, 11, 1}, {time.Tuesday, 9, 8}, {time.Wednesday, 9, 2}, {time.Monday, 9, 7}, {time.Friday, 17, 4},
	} {
		got := nextWeekdayAtTime(now, c.wd, c.hour, 0, time.UTC)
		if got.Day() != c.want || got.Month() != time.December || got.Hour() != c.hour {
			t.Errorf("%v at %d: got %v, want 2026-12-%02d", c.wd, c.hour, got, c.want)
		}
	}
}
