package models

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// countingScanner records how many targets a scan asks for.
type countingScanner struct{ n int }

func (c *countingScanner) Scan(dest ...any) error { c.n = len(dest); return nil }

// The scanner must ask for exactly one target per column in AllColumns, or
// every query that selects AllColumns fails at run time.
func TestScanRowMatchesColumns(t *testing.T) {
	cols := topLevelColumns(AllColumns())
	var c countingScanner
	if _, err := Scan(&c); err != nil {
		t.Fatal(err)
	}
	if c.n != cols {
		t.Fatalf("Scan reads %d targets, AllColumns has %d", c.n, cols)
	}
}

// Notifications stay quiet until the later of a pause and focus time, and a
// past one of either counts for nothing.
func TestQuietUntilTakesTheLaterOfPauseAndFocus(t *testing.T) {
	now := time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC)
	at := func(h int) *time.Time { v := now.Add(time.Duration(h) * time.Hour); return &v }
	cases := []struct {
		name         string
		pause, focus *time.Time
		want         *time.Time
	}{
		{"neither", nil, nil, nil},
		{"pause only", at(1), nil, at(1)},
		{"focus only", nil, at(2), at(2)},
		{"focus outlasts the pause", at(1), at(2), at(2)},
		{"pause outlasts focus", at(3), at(2), at(3)},
		{"an expired pause is ignored", at(-1), at(2), at(2)},
		{"both over", at(-1), at(-2), nil},
	}
	for _, c := range cases {
		p := &UserNotificationPreference{NotificationsPausedUntil: c.pause, FocusUntil: c.focus}
		got := p.QuietUntil(now)
		if (got == nil) != (c.want == nil) || (got != nil && !got.Equal(*c.want)) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// FromRow reads a row as to_jsonb writes it, keyed by column, through the
// struct's json names: a stored column whose field is named otherwise would
// read as its zero value (an email switch as off), so every stored column
// must be its field's json name. The computed columns and the unsubscribe
// token are never in the row.
func TestEveryStoredColumnIsItsJSONName(t *testing.T) {
	named := map[string]bool{}
	ty := reflect.TypeOf(UserNotificationPreference{})
	for i := 0; i < ty.NumField(); i++ {
		named[strings.Split(ty.Field(i).Tag.Get("json"), ",")[0]] = true
	}
	stored := 0
	for _, c := range strings.Split(AllColumns(), ",") {
		c = strings.TrimSpace(c)
		if !regexp.MustCompile(`^[a-z_]+$`).MatchString(c) || c == "unsubscribe_token" {
			continue // computed (focus_until, notify_schedule), or never read so
		}
		stored++
		if !named[c] {
			t.Errorf("column %s is no field's json name: FromRow reads it as its zero value", c)
		}
	}
	if stored < 20 {
		t.Fatalf("read %d stored columns from AllColumns; the guard no longer sees them", stored)
	}

	p, err := FromRow([]byte(`{"id": "8a3b7f4e-1c2d-4e5f-8a9b-0c1d2e3f4a5b", "email_enabled": true, "email_dms": false,
		"quiet_hours_start": "22:00", "notifications_paused_until": null, "created_at": "2026-11-19T11:07:37.123456+00:00"}`))
	if err != nil || p == nil || !p.EmailEnabled || p.EmailDMs || p.QuietHoursStart == nil || *p.QuietHoursStart != "22:00" ||
		p.NotificationsPausedUntil != nil || !p.CreatedAt.Equal(time.Date(2026, 11, 19, 11, 7, 37, 123456000, time.UTC)) {
		t.Errorf("FromRow read %+v, %v", p, err)
	}
	if p, err := FromRow(nil); p != nil || err != nil {
		t.Errorf("no row read as %+v, %v; want none", p, err)
	}
}

// topLevelColumns is how many columns a select list names: its commas outside
// parentheses, as a column read by a subquery (away_back's) has commas of its own.
func topLevelColumns(list string) int {
	n, depth := 1, 0
	for _, r := range list {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				n++
			}
		}
	}
	return n
}
