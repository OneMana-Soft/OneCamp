package business

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	timeModels "github.com/akashc777/OneCamp/models/postgres/TimeEntry"
)

// A report whose time logged couldn't be read says so by leaving hours out:
// the reports view then says "Couldn't be read just now" instead of drawing
// zero hours. An empty list (no projects, people or priorities) is still [].
func TestAReportSendsHoursItCouldNotReadAsLeftOut(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	answer := func(hours []timeModels.WeekSeconds) map[string]json.RawMessage {
		t.Helper()
		b, err := json.Marshal(helpers.EmptyListsInResponse(BuildReport(nil, hours, now, time.UTC, 4, nil)))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	unread := answer(nil)
	if h, ok := unread["hours"]; ok {
		t.Errorf("hours that couldn't be read = %s, want it left out (null = does not apply)", h)
	}
	for _, k := range []string{"projects", "people", "priorities", "all_projects"} {
		if got := string(unread[k]); got != "[]" {
			t.Errorf("%s = %s, want []", k, got)
		}
	}
	if got := string(answer([]timeModels.WeekSeconds{})["hours"]); got != "[0,0,0,0]" {
		t.Errorf("hours read with nothing logged = %s, want [0,0,0,0]", got)
	}
}
