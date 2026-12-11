package business

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers"
)

// ParsedWhen is the result of parsing a natural-language "when" phrase.
type ParsedWhen struct {
	At         time.Time // first fire time
	Recurrence string    // RRULE-lite, empty for one-shot
	Display    string    // human-readable echo, e.g. "tomorrow at 9:00 AM"
}

var (
	reInDuration = regexp.MustCompile(`(?i)^in\s+(\d+)\s*(min|mins|minute|minutes|hour|hours|hr|hrs|day|days|week|weeks|month|months)$`)
	reAtTime     = regexp.MustCompile(`(?i)\bat\s+(\d{1,2})(?::(\d{2}))?\s*(am|pm)?\b`)
	reEveryDay   = regexp.MustCompile(`(?i)^every\s+([a-z]+)\b`)
)

// errTimePassed is ParseWhen's answer for a day's time already gone, which
// only "today" can name.
var errTimePassed = errors.New("that time has already passed")

// ParseWhen turns a phrase like "in 20 minutes", "tomorrow at 9am",
// "every monday at 10:00", "next friday" into a fire time + optional
// recurrence, evaluated in the user's timezone. Returns an error the caller
// can surface as a usage hint when nothing parses.
func ParseWhen(phrase string, tz string) (*ParsedWhen, error) {
	return parseWhenAt(phrase, time.Now().In(loadLocation(tz)))
}

// parseWhenAt is ParseWhen asked at now, in now's zone. Pure.
func parseWhenAt(phrase string, now time.Time) (*ParsedWhen, error) {
	loc := now.Location()
	p := strings.TrimSpace(strings.ToLower(phrase))
	if p == "" {
		return nil, fmt.Errorf("no time given")
	}

	// "in N <unit>"
	if m := reInDuration.FindStringSubmatch(p); m != nil {
		n, _ := strconv.Atoi(m[1])
		at := addUnit(now, n, m[2])
		return &ParsedWhen{At: at, Display: humanize(at, loc)}, nil
	}

	// "every <day|weekday> [at TIME]" → recurring
	if said, rule, firstDay, ok := everyDay(p); ok {
		hour, min := 9, 0 // default 9:00am
		if tm := reAtTime.FindStringSubmatch(p); tm != nil {
			hour, min = parseClock(tm)
		}
		at := nextDateAtTime(now, firstDay, hour, min, loc)
		return &ParsedWhen{At: at, Recurrence: rule, Display: said + " at " + clockString(hour, min)}, nil
	}

	// A day with an optional "at TIME" (9:00 when none is given), the time
	// taken on that day in loc. The day is the one RelativeDay gives drafts,
	// one meaning per phrase (reminderDay): the longest run of words leading
	// what is left once "at TIME" is taken out, so "tomorrow morning" is
	// tomorrow. A time a clock change skips is the day's first instant, never
	// the day before. Only "today" can name a time already gone, and that is
	// refused.
	hour, min, hasTime := 9, 0, false
	day := p
	if tm := reAtTime.FindStringSubmatch(p); tm != nil {
		hour, min = parseClock(tm)
		hasTime = true
		span := reAtTime.FindStringIndex(p)
		day = p[:span[0]] + " " + p[span[1]:]
	}
	words := strings.Fields(day)
	for n := len(words); n > 0; n-- {
		d, ok := reminderDay(strings.Join(words[:n], " "), now)
		if !ok {
			continue
		}
		at := time.Date(d.Year(), d.Month(), d.Day(), hour, min, 0, 0, loc)
		if at.Before(d) {
			at = d
		}
		if !at.After(now) {
			return nil, errTimePassed
		}
		return &ParsedWhen{At: at, Display: humanize(at, loc)}, nil
	}

	// Bare "at TIME" → today if future, else tomorrow.
	if hasTime {
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, loc)
		if !at.After(now) {
			at = at.AddDate(0, 0, 1)
		}
		return &ParsedWhen{At: at, Display: humanize(at, loc)}, nil
	}

	return nil, fmt.Errorf("couldn't understand the time")
}

func loadLocation(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		return loc
	}
	return time.UTC
}

func addUnit(t time.Time, n int, unit string) time.Time {
	switch {
	case strings.HasPrefix(unit, "min"):
		return t.Add(time.Duration(n) * time.Minute)
	case strings.HasPrefix(unit, "hour"), strings.HasPrefix(unit, "hr"):
		return t.Add(time.Duration(n) * time.Hour)
	case strings.HasPrefix(unit, "day"):
		return t.AddDate(0, 0, n)
	case strings.HasPrefix(unit, "week"):
		return t.AddDate(0, 0, 7*n)
	case strings.HasPrefix(unit, "month"):
		return t.AddDate(0, n, 0)
	}
	return t.Add(time.Duration(n) * time.Minute)
}

// parseClock reads hour/minute from an "at TIME" regex match group.
func parseClock(m []string) (int, int) {
	hour, _ := strconv.Atoi(m[1])
	min := 0
	if m[2] != "" {
		min, _ = strconv.Atoi(m[2])
	}
	ampm := strings.ToLower(m[3])
	if ampm == "pm" && hour < 12 {
		hour += 12
	}
	if ampm == "am" && hour == 12 {
		hour = 0
	}
	if hour > 23 {
		hour = 23
	}
	if min > 59 {
		min = 59
	}
	return hour, min
}

func clockString(hour, min int) string {
	ampm := "AM"
	h := hour
	if h >= 12 {
		ampm = "PM"
	}
	if h == 0 {
		h = 12
	} else if h > 12 {
		h -= 12
	}
	return fmt.Sprintf("%d:%02d %s", h, min, ampm)
}

func humanize(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("Mon, Jan 2 at 3:04 PM")
}

var weekdayNames = map[string]time.Weekday{
	"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday,
	"wednesday": time.Wednesday, "thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday,
}

// weekdayNamed is the weekday a word names: its name, or three or more of its
// first letters ("fri", "thurs"). No two weekdays share three first letters,
// so the answer is one whatever order the map gives.
func weekdayNamed(w string) (time.Weekday, bool) {
	if len(w) < 3 {
		return time.Sunday, false
	}
	for name, wd := range weekdayNames {
		if strings.HasPrefix(name, w) {
			return wd, true
		}
	}
	return time.Sunday, false
}

// daysToNext is how many days after a from day the next wd falls, one to
// seven. Pure.
func daysToNext(from, wd time.Weekday) int {
	n := (int(wd) - int(from) + 7) % 7
	if n == 0 {
		n = 7
	}
	return n
}

// nextWeekday is the first day after day that falls on wd, one to seven days
// on, at day's clock time in its zone. Pure.
func nextWeekday(day time.Time, wd time.Weekday) time.Time {
	return day.AddDate(0, 0, daysToNext(day.Weekday(), wd))
}

// nextWeekdayAtTime is the next wd at hour:min in loc: today when it is wd
// and that time is still to come.
func nextWeekdayAtTime(now time.Time, wd time.Weekday, hour, min int, loc *time.Location) time.Time {
	at := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, loc)
	if at.Weekday() == wd && at.After(now) {
		return at
	}
	return nextWeekday(at, wd)
}

// deadlineWords may stand before a day in a deadline ("by Friday", "due
// tomorrow", "until the next Friday") without changing the day it names.
var deadlineWords = map[string]bool{"by": true, "before": true, "on": true, "due": true, "until": true, "till": true, "the": true}

// weekdayShapes are the shapes a weekday deadline takes once its leading
// deadline words are dropped, "%" standing for the one weekday it names
// ("Friday", "fri"), each with one meaning. Every shape but the "next week"
// ones names the weekday's first day after today, one to seven days on:
// "Friday", "this Friday" and "next Friday" asked on a Thursday are the next
// day, asked on a Friday the Friday a week on. That is the rule "by Friday"
// has here, the one the extraction calendar states and the one a reminder's
// day has ("/remind ... Friday at 5pm"); only a recurring "every Friday"
// starts today while its time is still to come. The "next week" shapes
// (true) name that weekday in the week after today's, weeks starting on
// Monday as a search's next_week does: asked on a Sunday, the coming one;
// asked on a Tuesday, Monday six days on.
var weekdayShapes = map[string]bool{
	"%": false, "this %": false, "next %": false, "coming %": false, "this coming %": false,
	"next week %": true, "% next week": true, "next week on %": true,
}

// RelativeDay is the day a deadline phrase names, at its first instant in
// now's zone (helpers.StartOfDay: its midnight, or the first time it has
// where a clock change skips that midnight), counted on the calendar from
// now's date there: "today", "tomorrow", or a weekday in
// one of weekdayShapes; each alone or after any of deadlineWords ("by
// Friday", "due by next Fri"). A task extraction's calendar lists the coming
// seven days (V-1688). ok is false for any other phrase ("3 Dec", "end of
// the week", "the Friday after next"), which the caller keeps as it had it.
// Pure.
func RelativeDay(phrase string, now time.Time) (time.Time, bool) {
	var words []string
	for _, w := range strings.Fields(strings.ToLower(phrase)) {
		words = append(words, strings.Trim(w, `.,;:!?"'`))
	}
	for len(words) > 1 && deadlineWords[words[0]] {
		words = words[1:]
	}
	var wd time.Weekday
	named := 0
	for i, w := range words {
		if d, ok := weekdayNamed(w); ok {
			wd, words[i], named = d, "%", named+1
		}
	}
	y, m, d := now.Date()
	on := func(n int) time.Time { return helpers.StartOfDay(y, m, d+n, now.Location()) }
	shape := strings.Join(words, " ")
	nextWeek, isShape := weekdayShapes[shape]
	switch {
	case shape == "today":
		return on(0), true
	case shape == "tomorrow":
		return on(1), true
	case !isShape || named != 1:
		return time.Time{}, false
	case nextWeek:
		return on(7 - (int(now.Weekday())+6)%7 + (int(wd)+6)%7), true
	}
	return on(daysToNext(now.Weekday(), wd)), true
}

// plainDayWords are weekday names cut short that are also everyday words
// ("sit in the sun", "where I sat", "newly wed", "Mr Mon"). dayMarks are the
// words that make one a day when they stand right before it ("on sat", "next
// wed", "every sun"): the deadline words but "the", those weekdayShapes puts
// before a day, and "every".
var (
	plainDayWords = map[string]bool{"sun": true, "sat": true, "wed": true, "mon": true}
	dayMarks      = map[string]bool{"on": true, "by": true, "before": true, "due": true, "until": true, "till": true, "this": true, "next": true, "coming": true, "week": true, "every": true}
)

// reminderDay is RelativeDay for a reminder's free text. ok is false too when
// a word of plainDayWords stands without a word of dayMarks right before it,
// so "in the sun" is never a Sunday. Pure.
func reminderDay(phrase string, now time.Time) (time.Time, bool) {
	words := strings.Fields(strings.ToLower(phrase))
	for i, w := range words {
		if plainDayWords[strings.Trim(w, `.,;:!?"'`)] && (i == 0 || !dayMarks[words[i-1]]) {
			return time.Time{}, false
		}
	}
	return RelativeDay(phrase, now)
}

func nextDateAtTime(now time.Time, firstWeekday time.Weekday, hour, min int, loc *time.Location) time.Time {
	if firstWeekday < 0 {
		// daily
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, loc)
		if !at.After(now) {
			at = at.AddDate(0, 0, 1)
		}
		return at
	}
	return nextWeekdayAtTime(now, firstWeekday, hour, min, loc)
}

// everyDay reads the "every <day|morning|weekday|weekdays|a weekday>" leading
// p, a weekday as weekdayNamed reads it ("every wed"): the words it takes, its
// RRULE-lite and the weekday to anchor the first occurrence. ok is false for
// any other "every" ("every other Monday"). Pure.
func everyDay(p string) (said, rule string, first time.Weekday, ok bool) {
	m := reEveryDay.FindStringSubmatch(p)
	if m == nil {
		return "", "", 0, false
	}
	rule, first, ok = recurrenceForEvery(strings.ToLower(m[1]))
	return m[0], rule, first, ok
}

// recurrenceForEvery maps "monday"/"wed"/"weekday"/"day" to an RRULE-lite +
// the weekday to anchor the first occurrence (-1 = daily, no specific
// weekday). ok is false for a word that names none.
func recurrenceForEvery(token string) (string, time.Weekday, bool) {
	switch token {
	case "day", "morning":
		return "FREQ=DAILY", time.Weekday(-1), true
	case "weekday", "weekdays":
		return "FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR", time.Monday, true
	}
	if wd, ok := weekdayNamed(token); ok {
		return "FREQ=WEEKLY;BYDAY=" + bydayCode(wd), wd, true
	}
	return "", 0, false
}

func bydayCode(wd time.Weekday) string {
	codes := []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}
	return codes[int(wd)]
}
