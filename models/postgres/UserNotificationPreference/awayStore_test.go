package models

import (
	"strings"
	"testing"
	"time"
)

// Time off holds a person's notifications as focus time does, by the one
// rule (RunningKinds): Holding is focus and time off, Running focus alone (what
// ending focus time ends). Time off can be whole days, read as spanOf reads
// them (business/Calendar): the midnights of its dates in its own zone, a zone
// Postgres doesn't know read as UTC (zone_or_utc), never a lookup that fails
// for everyone, and never pg_timezone_names (a read of every zone file). Each
// shape is its own EXISTS, read by its end, never one OR.
func TestTimeOffRunsByTheFocusRule(t *testing.T) {
	s := FocusStore{moved: true}
	arms := s.RunningKinds("fe", "$1", HoldFocus, HoldAway)
	for _, want := range []string{"'focus', 'out_of_office'", "fe.created_by = $1", "fe.deleted_at IS NULL", "fe.status <> 'cancelled'",
		"fe.end_at > NOW() AND fe.start_at <= NOW()"} {
		if !strings.Contains(arms.Timed, want) {
			t.Errorf("the timed arm has no %s:\n%s", want, arms.Timed)
		}
	}
	for _, want := range []string{"fe.kind IN ('out_of_office')", "fe.end_at IS NULL", "fe.end_date >", "fe.start_date <=",
		"daterange(fe.start_date, fe.end_date) @>", "zone_or_utc(fe.tz)"} {
		if !strings.Contains(arms.Days, want) {
			t.Errorf("the whole-day arm has no %s:\n%s", want, arms.Days)
		}
	}
	hold := s.Holding("$1")
	if strings.Count(hold, "EXISTS (") != 2 || !strings.Contains(hold, arms.Timed) || !strings.Contains(hold, arms.Days) {
		t.Errorf("Holding is not an EXISTS per arm:\n%s", hold)
	}
	for _, sql := range []string{hold, AllColumns()} {
		if strings.Contains(sql, "pg_timezone_names") {
			t.Errorf("a hold read enumerates the zones:\n%s", sql)
		}
	}
	if run := s.Running("fe", "$1"); strings.Contains(run, "out_of_office") || !strings.Contains(run, "'focus'") || strings.Contains(run, "_date") {
		t.Errorf("Running is timed focus time alone (EndFocus ends it):\n%s", run)
	}
	// Before the move time off lived in the graph: the old table holds focus only.
	if old := (FocusStore{}).Holding("$1"); strings.Contains(old, "out_of_office") || !strings.Contains(old, ".is_focus") {
		t.Errorf("the old store's Holding names time off:\n%s", old)
	}
}

// away (when the hold ends, and the day they're back) is read with the row,
// beside focus_until, by one subquery over both shapes of time off.
func TestTheRowReadsTimeOffBesideFocus(t *testing.T) {
	cols := calendarHoldColumns(FocusStore{moved: true}, "u.id")
	if f, a := strings.Index(cols, "AS focus_until"), strings.Index(cols, "AS away"); f < 0 || a < f {
		t.Errorf("no away after focus_until:\n%s", cols)
	}
	if strings.Count(cols, "jsonb_build_object") != 1 || strings.Count(cols, "UNION ALL") != 1 || strings.Count(cols, "out_of_office") != 2 {
		t.Errorf("away is not one subquery over the two arms:\n%s", cols)
	}
	var until *time.Time
	var back string
	if err := (awayScan{&until, &back}).Scan([]byte(`{"until": "2026-11-27T18:30:00.000000Z", "back": "2026-11-28"}`)); err != nil ||
		until == nil || !until.Equal(time.Date(2026, 11, 27, 18, 30, 0, 0, time.UTC)) || back != "2026-11-28" {
		t.Errorf("away read as %v %q %v", until, back, err)
	}
	if err := (awayScan{&until, &back}).Scan([]byte(`{"until": null, "back": ""}`)); err != nil || until != nil || back != "" {
		t.Errorf("no time off read as %v %q %v", until, back, err)
	}
	if err := (awayScan{&until, &back}).Scan(nil); err != nil || until != nil || back != "" {
		t.Errorf("the old store's NULL read as %v %q %v", until, back, err)
	}
}

// Email waits for the end of time off as it waits for a pause and focus time.
func TestQuietUntilHoldsForTimeOff(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	back := time.Date(2026, 11, 27, 18, 30, 0, 0, time.UTC)
	focus := now.Add(time.Hour)
	if got := (&UserNotificationPreference{AwayUntil: &back, FocusUntil: &focus}).QuietUntil(now); got == nil || !got.Equal(back) {
		t.Errorf("time off to %v held to %v", back, got)
	}
	ended := now.Add(-24 * time.Hour)
	if got := (&UserNotificationPreference{AwayUntil: &ended}).QuietUntil(now); got != nil {
		t.Errorf("time off that ended yesterday still holds, to %v", got)
	}
}
