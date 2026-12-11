package business

import "testing"

// An import offers to email invitations only when they can arrive. The public
// demo sends none whatever key is set (V-1261), so there its email room is off.
func TestOnTheDemoAnImportHasNoRoomForEmail(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "re_test")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	t.Setenv("DEMO_MODE", "")
	if !emailRoom().On {
		t.Fatal("a key and not the demo: invitations can be emailed")
	}
	t.Setenv("DEMO_MODE", "true")
	if emailRoom().On {
		t.Error("the demo sends no invitation, but the import offers to email them")
	}
}
