package domain

import (
	"os"
	"strings"
	"testing"
)

// The name arm of DAVNamed repeats the bound 612's partial index carries
// (octet_length(dav_name) <= 255), so the planner may read that index for a
// name; without it Postgres can't prove the predicate and scans the whole
// calendar (gcal-8 H6, CR-500 F7).
func TestTheNameArmCarriesTheIndexBound(t *testing.T) {
	up, err := os.ReadFile("../../migrations/612_calendar_event_dav_name_key.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(up), "octet_length(dav_name) <= 255") {
		t.Fatalf("612's index no longer carries the bound this test checks: %s", up)
	}
	if !strings.Contains(DAVNamed, "(e.dav_name = ANY($2::text[]) AND octet_length(e.dav_name) <= 255)") {
		t.Errorf("DAVNamed's name arm lacks 612's bound: %s", DAVNamed)
	}
	// SetDeleted's restore asks whether a live row holds the name again: a
	// row with no name skips it, and a named one reads 612's index (CR-515 F1).
	for _, part := range []string{"events.dav_name IS NOT NULL AND EXISTS", "l.dav_name = events.dav_name AND octet_length(l.dav_name) <= 255"} {
		if !strings.Contains(SetDeleted, part) {
			t.Errorf("SetDeleted's name check lacks %q: %s", part, SetDeleted)
		}
	}
}
