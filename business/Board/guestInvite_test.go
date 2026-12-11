package business

import (
	"net/http"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/business/Access/level"
)

// A person's end on a board: a moment still to come, and a co-owner's end
// the owner's alone.
func TestEndRefusal(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name               string
		byOwner, ofCoOwner bool
		until              time.Time
		refused            bool
	}{
		{"past", true, false, now.Add(-time.Minute), true},
		{"now", true, false, now, true},
		{"future", true, false, now.Add(7 * 24 * time.Hour), false},
		{"a co-owner's end by the owner", true, true, now.Add(time.Hour), false},
		{"a co-owner's end by a co-owner", false, true, now.Add(time.Hour), true},
		{"an editor's end by a co-owner", false, false, now.Add(time.Hour), false},
		{"a co-owner's past end by the owner", true, true, now.Add(-time.Hour), true},
	} {
		if err := EndRefusal(c.byOwner, c.ofCoOwner, c.until, now); (err != nil) != c.refused {
			t.Errorf("%s: %v, want refused=%v", c.name, err, c.refused)
		}
	}
}

// The role cap: each inviter level by each asked role.
func TestInviteRoleRefusalTable(t *testing.T) {
	asked := []string{"view", "comment", "edit", "co-owner", "owner", "full", "", "admin"}
	want := map[level.Level][]int{
		level.None:    {403, 403, 403, 403, 403, 403, 403, 403},
		level.View:    {403, 403, 403, 403, 403, 403, 403, 403},
		level.Comment: {403, 403, 403, 403, 403, 403, 403, 403},
		level.Edit:    {0, 0, 0, http.StatusForbidden, 400, 400, 400, 400},
		level.Full:    {0, 0, 0, http.StatusBadRequest, 400, 400, 400, 400},
	}
	for inviter, statuses := range want {
		for i, role := range asked {
			if got := InviteRoleRefusal(inviter, role); got != statuses[i] {
				t.Errorf("an inviter at %v asking %q: %d, want %d", inviter, role, got, statuses[i])
			}
		}
	}
}
