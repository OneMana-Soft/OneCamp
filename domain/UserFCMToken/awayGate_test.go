package domain

import (
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
)

// The push gate holds time off as it holds focus time: NOT the one rule
// (prefModels Holding, an EXISTS per arm: timed focus time and time off, and
// whole days off), in the one query over every recipient.
// A VIP's words and Notify anyway go by ReachableThroughPause, which has no
// part of the hold, so they pass time off as they pass focus time.
func TestTimeOffHoldsThePushAsFocusDoes(t *testing.T) {
	helpers.SetCalendarMoved(func() bool { return true })
	gate := reachableQuery()
	if want := prefModels.FocusStoreNow().Holding("u.id"); !strings.Contains(notPaused("u.id"), want) {
		t.Fatalf("the gate doesn't hold by Holding:\n%s", notPaused("u.id"))
	}
	if strings.Count(gate, "out_of_office") != 2 || strings.Count(gate, "'focus'") != 1 {
		t.Errorf("the gate reads focus time once and time off once an arm, in one query:\n%s", gate)
	}
	if strings.Contains(reachableThroughPauseQuery, "out_of_office") || strings.Contains(reachableThroughPauseQuery, "'focus'") {
		t.Errorf("a VIP's or an urgent push is held by time off or focus:\n%s", reachableThroughPauseQuery)
	}
}
