package business

import (
	"errors"
	"testing"
)

// The idle rule reads as off unless it is a day count in its range, and a
// day count outside it is refused before anything is saved.
func TestTheIdleRuleIsOffUnlessInRange(t *testing.T) {
	for raw, want := range map[string]int{"": 0, "off": 0, "0": 0, "29": 0, "30": 30, "90": 90, "3650": 3650, "3651": 0, "-90": 0} {
		if got := idleDaysFrom(raw); got != want {
			t.Errorf("idleDaysFrom(%q) = %d, want %d", raw, got, want)
		}
	}
	for _, days := range []int{-1, 1, 29, 3651} {
		if err := SetChannelIdleArchiveDays(days); !errors.Is(err, ErrChannelIdleArchiveDays) {
			t.Errorf("SetChannelIdleArchiveDays(%d) = %v, want the range refusal", days, err)
		}
	}
}
