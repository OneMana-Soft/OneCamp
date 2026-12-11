package business

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
)

// The "email" system check tells an admin about to invite their team whether
// invitations and resets go out, and why not when they don't. With no key the
// reason is the missing key, on the demo or off it; with a key, the public demo
// still sends none (V-1261), so the check says so rather than passing in
// silence. Either way it is a note, never a failure.
func TestTheEmailCheckSaysWhyNoEmailIsSent(t *testing.T) {
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	for _, c := range []struct {
		key, demo, want string
	}{
		{"re_test", "", ""},
		{"re_test", "true", "public demo"},
		{"", "", "no email key"},
		{"", "true", "no email key"},
	} {
		t.Setenv("RESEND_API_KEY", c.key)
		t.Setenv("DEMO_MODE", c.demo)
		forget()
		res, found := helpers.SystemCheckResult{}, false
		for _, r := range helpers.RunDependencyChecks(context.Background(), 2*time.Second) {
			if r.Name == "email" {
				res, found = r, true
			}
		}
		if !found {
			t.Fatal("no email check is registered")
		}
		if !res.Healthy {
			t.Errorf("key set=%v, DEMO_MODE=%q: the check failed (%q), want a note at most",
				c.key != "", c.demo, res.Detail)
		}
		if c.want == "" && res.Detail != "" {
			t.Errorf("key set=%v, DEMO_MODE=%q: the check says %q, want it silent",
				c.key != "", c.demo, res.Detail)
		}
		if !strings.Contains(res.Detail, c.want) {
			t.Errorf("key set=%v, DEMO_MODE=%q: the check says %q, want it to say %q",
				c.key != "", c.demo, res.Detail, c.want)
		}
	}
}
