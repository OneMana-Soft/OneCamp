package email

import (
	"fmt"

	"github.com/akashc777/OneCamp/helpers"
)

// BootLine is the line the server logs about email once at boot, so an
// operator can see whether invitations and password resets will go out; on
// is whether it is good news (logged as info, else as a warning). On is the
// one send rule (EssentialEmailEnabled); the key alone (IsEmailEnabled) only
// says why it is off. The sender is tagged, never written out
// (helpers.AddressTag).
func BootLine() (on bool, line string) {
	switch {
	case EssentialEmailEnabled():
		return true, fmt.Sprintf("Email subsystem ENABLED, sender=%s", helpers.AddressTag(SenderAddress()))
	case IsEmailEnabled():
		// A key is set and the rule still says no: the public demo.
		return false, "Email subsystem DISABLED: this is the public demo (DEMO_MODE), which sends no email " +
			"whatever key is set. Password reset and invitation emails will not be sent."
	default:
		return false, "Email subsystem DISABLED: no key in Admin > Email or RESEND_API_KEY. " +
			"Password reset and invitation emails will not be sent."
	}
}
