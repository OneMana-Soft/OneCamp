package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// remindAt is what /remind makes of the text after its target, asked at now:
// the reminder's body and when it fires, read as handleRemind reads them.
func remindAt(text string, now time.Time) (string, *ParsedWhen, error) {
	what, when, ok := splitWhatWhen(text)
	if !ok {
		return "", nil, fmt.Errorf("no time in %q", text)
	}
	got, err := parseWhenAt(when, now)
	return what, got, err
}

// A reminder for a day at a time fires at that time on that day, the day
// counted as RelativeDay counts it for drafts (one meaning per phrase), on the
// asker's clock: in a zone behind UTC (22:30 in Honolulu, the next day in UTC)
// and one ahead (00:30 in Kiritimati, the day before in UTC), asked on the
// weekday itself, on the day before and on a Sunday. It used to keep only "at
// 11:45pm" and fire today. 6 Dec 2026 is a Sunday.
func TestARemindersDayAndTime(t *testing.T) {
	phrases := []string{"tomorrow", "today", "Friday", "this Friday", "next Friday", "next week Friday", "on Monday"}
	for _, zone := range []struct {
		name       string
		hour, mins int
	}{{"Pacific/Honolulu", 22, 30}, {"Pacific/Kiritimati", 0, 30}} {
		loc, err := time.LoadLocation(zone.name)
		if err != nil {
			t.Skip("no zone database")
		}
		for _, c := range []struct {
			today string
			want  [7]int // the day of December each of phrases names
		}{
			{"2026-12-11", [7]int{12, 11, 18, 18, 18, 18, 14}}, // a Friday
			{"2026-12-10", [7]int{11, 10, 11, 11, 11, 18, 14}}, // the day before a Friday
			{"2026-12-07", [7]int{8, 7, 11, 11, 11, 18, 14}},   // a Monday
			{"2026-12-06", [7]int{7, 6, 11, 11, 11, 11, 7}},    // a Sunday, the day before a Monday
		} {
			day, err := time.Parse(time.DateOnly, c.today)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(day.Year(), day.Month(), day.Day(), zone.hour, zone.mins, 0, 0, loc)
			for i, phrase := range phrases {
				text := "to review the deck " + phrase + " at 11:45pm"
				want := time.Date(2026, time.December, c.want[i], 23, 45, 0, 0, loc)
				what, got, err := remindAt(text, now)
				if err != nil {
					t.Errorf("%s %s %s: %q refused: %v", zone.name, c.today, now.Weekday(), text, err)
					continue
				}
				if what != "review the deck" || !got.At.Equal(want) || got.Recurrence != "" {
					t.Errorf("%s %s %s: %q got %q at %v (%q), want %q at %v", zone.name, c.today, now.Weekday(), text,
						what, got.At.In(loc), got.Recurrence, "review the deck", want)
				}
			}
		}
	}
}

// A time already gone today: "today at 9am" asked at 22:30 is refused, not
// fired at once or moved to tomorrow, and "Friday at 9am" asked on a Friday is
// the Friday a week on (it was the next day). A time before its day, a
// deadline word and "every" keep the day too. What a reminder already read
// keeps its meaning, and what it refused (a repeat it can't read among them)
// it still refuses.
func TestARemindersTimeAlreadyGone(t *testing.T) {
	loc, err := time.LoadLocation("Pacific/Honolulu")
	if err != nil {
		t.Skip("no zone database")
	}
	now := time.Date(2026, 12, 11, 22, 30, 0, 0, loc) // a Friday
	on := func(day, hour int) time.Time { return time.Date(2026, time.December, day, hour, 0, 0, 0, loc) }
	for _, text := range []string{"to call the bank today at 9am", "to stretch sometime soon", "to stretch at noon", "to stretch every other Monday"} {
		if what, got, err := remindAt(text, now); err == nil {
			t.Errorf("%q should be refused, got %q at %v", text, what, got.At.In(loc))
		}
	}
	for _, c := range []struct {
		text, what string
		want       time.Time
		rule       string
	}{
		{"to call the bank Friday at 9am", "call the bank", on(18, 9), ""},
		{"to stretch in 2 hours", "stretch", now.Add(2 * time.Hour), ""},
		{"to stretch at 5pm", "stretch", on(12, 17), ""},
		{"to stretch tomorrow", "stretch", on(12, 9), ""},
		{"to stretch tomorrow morning", "stretch", on(12, 9), ""},
		{"to stretch at 5pm tomorrow", "stretch", on(12, 17), ""},
		{"to submit by next Fri at 5pm", "submit", on(18, 17), ""},
		{"to send the notes every Monday at 10:00", "send the notes", on(14, 10), "FREQ=WEEKLY;BYDAY=MO"},
	} {
		what, got, err := remindAt(c.text, now)
		if err != nil {
			t.Errorf("%q refused: %v", c.text, err)
			continue
		}
		if what != c.what || !got.At.Equal(c.want) || got.Recurrence != c.rule {
			t.Errorf("%q got %q at %v (%q), want %q at %v (%q)", c.text, what, got.At.In(loc), got.Recurrence, c.what, c.want, c.rule)
		}
	}
}

// Words that only look like days stay words. "sun", "sat", "wed" and "mon"
// are also everyday words, so a reminder reads one as a day only right after
// a word that marks a day ("on sat", "next wed", "every sun"); a day counted
// from another ("a week from Friday", "two days after Monday") is not that
// day. Both keep the reading they had before days were split from times.
// Asked Fri 11 Dec 2026 10:30 in Honolulu.
func TestARemindersDayWordsInPlainText(t *testing.T) {
	loc, err := time.LoadLocation("Pacific/Honolulu")
	if err != nil {
		t.Skip("no zone database")
	}
	now := time.Date(2026, 12, 11, 10, 30, 0, 0, loc)
	on := func(day, hour int) time.Time { return time.Date(2026, time.December, day, hour, 0, 0, 0, loc) }
	for _, text := range []string{"to sit in the sun", "to lie on the sun lounger", "to stretch a week from friday"} {
		if what, got, err := remindAt(text, now); err == nil {
			t.Errorf("%q should be refused, got %q at %v", text, what, got.At.In(loc))
		}
	}
	for _, c := range []struct {
		text, what string
		want       time.Time
		rule       string
	}{
		// words: the time alone, today or (once gone) tomorrow
		{"to sit in the sun at 2pm", "sit in the sun", on(11, 14), ""},
		{"to check where I sat at 3pm", "check where I sat", on(11, 15), ""},
		{"to congratulate the newly wed at 4pm", "congratulate the newly wed", on(11, 16), ""},
		{"to email Mr Mon at 3pm", "email Mr Mon", on(11, 15), ""},
		{"to put the laundry out before the sun at 6am", "put the laundry out before the sun", on(12, 6), ""},
		{"to stretch two days after monday at 9am", "stretch two days after monday", on(12, 9), ""},
		{"to stretch a week from next Friday at 5pm", "stretch a week from next Friday", on(11, 17), ""},
		// days
		{"to stretch on sun at 2pm", "stretch", on(13, 14), ""},
		{"to stretch on sat at 10am", "stretch", on(12, 10), ""},
		{"to stretch next wed at 9am", "stretch", on(16, 9), ""},
		{"to stretch by mon at 9am", "stretch", on(14, 9), ""},
		{"to stretch every wed at 9", "stretch", on(16, 9), "FREQ=WEEKLY;BYDAY=WE"},
		{"to stretch every sun", "stretch", on(13, 9), "FREQ=WEEKLY;BYDAY=SU"},
	} {
		what, got, err := remindAt(c.text, now)
		if err != nil {
			t.Errorf("%q refused: %v", c.text, err)
			continue
		}
		if what != c.what || !got.At.Equal(c.want) || got.Recurrence != c.rule {
			t.Errorf("%q got %q at %v (%q), want %q at %v (%q)", c.text, what, got.At.In(loc), got.Recurrence, c.what, c.want, c.rule)
		}
	}
}

// "today" with no time means 9:00, and once that has gone the refusal says
// so and what to type; with a time the refusal names it.
func TestARemindersTodayWithNoTime(t *testing.T) {
	loc, err := time.LoadLocation("Pacific/Honolulu")
	if err != nil {
		t.Skip("no zone database")
	}
	if _, got, err := remindAt("to stretch today", time.Date(2026, 12, 11, 10, 30, 0, 0, loc)); !errors.Is(err, errTimePassed) {
		t.Errorf("\"today\" at 10:30 should be refused as passed, got %v (%v)", got, err)
	}
	// /remind reads its clock, so ask in a zone where 9:00 has gone.
	zone := ""
	for h := -12; h <= 14 && zone == ""; h++ {
		name := fmt.Sprintf("Etc/GMT%+d", -h)
		if h == 0 {
			name = "Etc/GMT"
		}
		if l, err := time.LoadLocation(name); err == nil && time.Now().In(l).Hour() >= 10 && time.Now().In(l).Hour() <= 22 {
			zone = name
		}
	}
	if zone == "" {
		t.Skip("no zone database")
	}
	for text, want := range map[string]string{
		"me to stretch today":            "“today” means 9:00 AM, which has already passed. Try `today at 5pm`, `in 2 hours`, or `tomorrow`.",
		"me to stretch today at 12:00am": "“today at 12:00am” has already passed. Try a later time, or `tomorrow`.",
	} {
		resp, err := handleRemind(context.Background(), CommandContext{Command: "remind", Text: text, Timezone: zone})
		if err != nil || resp == nil || !strings.Contains(resp.Text, want) {
			t.Errorf("%s %q: got %+v (%v), want it to say %q", zone, text, resp, err, want)
		}
	}
}

// A day keeps its day when a clock change skips the time said: Havana skips
// 00:00-01:00 on Sun 8 Mar 2026, so "tomorrow at 0:30" asked on 7 Mar fires
// as 8 Mar starts (01:00), not at 23:30 on the 7th, nor refused as passed
// when asked after 23:30 that night.
func TestARemindersDayInASkippedHour(t *testing.T) {
	loc, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Skip("no zone database")
	}
	want := time.Date(2026, time.March, 8, 1, 0, 0, 0, loc)
	for _, now := range []time.Time{time.Date(2026, 3, 7, 12, 0, 0, 0, loc), time.Date(2026, 3, 7, 23, 45, 0, 0, loc)} {
		what, got, err := remindAt("to stretch tomorrow at 0:30", now)
		if err != nil {
			t.Errorf("asked %v: refused: %v", now, err)
			continue
		}
		if what != "stretch" || !got.At.Equal(want) {
			t.Errorf("asked %v: got %q at %v, want \"stretch\" at %v", now, what, got.At.In(loc), want)
		}
	}
}
