package controllers

import (
	"testing"

	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
)

// The ring door refuses what a call can't ring (CR-586 NOTE 4): a channel's
// call rings whom it names, one to InviteMax (7, as the web's Ring offers);
// a DM's or group's rings its own people and names nobody.
func TestTheRingDoorRefusesWhatACallCantRing(t *testing.T) {
	for _, c := range []struct {
		channel bool
		people  int
		want    string
	}{
		{true, 0, "Choose who to ring."},
		{true, 1, ""},
		{true, chatBusiness.InviteMax, ""},
		{true, chatBusiness.InviteMax + 1, "Ring up to 7 people at a time."},
		{false, 0, ""},
		{false, 1, "This call rings its people; it can't ring someone else."},
	} {
		if got := ringRefusal(c.channel, c.people); got != c.want {
			t.Errorf("a channel's call %v naming %d: %q, want %q", c.channel, c.people, got, c.want)
		}
	}
}
