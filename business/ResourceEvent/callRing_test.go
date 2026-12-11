package business

import (
	"strings"
	"testing"
)

// A conversation call's ring is named by the call (M9), in the shape every
// ring had (<kind>_call:<place>:<unique>), so its deliveries are who the call
// rang and a rerun of the ring's sink rings nobody twice.
func TestACallsRingIsNamedByTheCall(t *testing.T) {
	if got := CallRingID("channel", "ch-1", "s-1"); got != "channel_call:ch-1:s-1" {
		t.Errorf("a channel's ring is %q", got)
	}
	for _, kind := range []string{"dm", "group"} {
		if got := CallRingID(kind, "g-1", "s-1"); got != "chat_call:g-1:s-1" {
			t.Errorf("a %s's ring is %q", kind, got)
		}
	}
	if got := CallRingID("dm", "g-1", ""); !strings.HasPrefix(got, "chat_call:g-1:") || got == "chat_call:g-1:" {
		t.Errorf("a ring with no session is %q, want it named by when it rang", got)
	}
}
