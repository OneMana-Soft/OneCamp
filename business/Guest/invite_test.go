package business

import (
	"testing"
	"time"
)

// An invite's days: 7, 14 (the default), 30 or 90; never and any other number refused.
func TestInviteDays(t *testing.T) {
	day := 24 * time.Hour
	for _, c := range []struct {
		days  int
		never bool
		want  time.Duration
		ok    bool
	}{
		{0, false, 14 * day, true}, {7, false, 7 * day, true}, {14, false, 14 * day, true},
		{30, false, 30 * day, true}, {90, false, 90 * day, true},
		{5, false, 0, false}, {365, false, 0, false}, {-7, false, 0, false},
		{0, true, 0, false}, {30, true, 0, false},
	} {
		got, err := InviteDays(c.days, c.never)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("InviteDays(%d, never=%v) = %v, %v; want %v, ok=%v", c.days, c.never, got, err, c.want, c.ok)
		}
	}
}

// An invite's address as kept and compared: trimmed, lower case, "" when none.
func TestNormalInviteAddress(t *testing.T) {
	for in, want := range map[string]string{
		"priya@example.com":          "priya@example.com",
		"  Priya.Guest@Example.COM ": "priya.guest@example.com",
		"\tRAE@EXAMPLE.ORG\n":        "rae@example.org",
		"":                           "",
		"   ":                        "",
		"not an address":             "",
		"two@@example.com":           "",
		"@example.com":               "",
	} {
		if got := NormalInviteAddress(in); got != want {
			t.Errorf("NormalInviteAddress(%q) = %q, want %q", in, got, want)
		}
	}
}
