package email

import (
	"strings"
	"testing"
)

// The public demo sends no email whatever key is set (V-1261), so its boot
// line never says email is enabled: an operator reading it would expect
// invitations and resets to arrive. It says why instead.
func TestTheBootLineSaysEmailIsOffOnTheDemo(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "re_test")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	t.Setenv("DEMO_MODE", "")
	if on, line := BootLine(); !on || !strings.Contains(line, "ENABLED") {
		t.Fatalf("a key and not the demo: email is on, got on=%v %q", on, line)
	}

	t.Setenv("DEMO_MODE", "true")
	on, line := BootLine()
	if on || strings.Contains(line, "ENABLED") {
		t.Errorf("the demo sends no email, but its boot line says on=%v %q", on, line)
	}
	if !strings.Contains(line, "demo") {
		t.Errorf("the demo's boot line says why email is off: %q", line)
	}

	t.Setenv("DEMO_MODE", "")
	t.Setenv("RESEND_API_KEY", "")
	if on, line := BootLine(); on || !strings.Contains(line, "no key") {
		t.Errorf("no key: email is off and the line says so, got on=%v %q", on, line)
	}
}
