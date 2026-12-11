//go:build integration

package business

// @my_team is the people in the asker's teams, members and admins, as
// teamDomain.GetDgraphTeamMemberListByTeamUUID lists them. A deactivated
// teammate is no longer listed there, so @my_team leaves them out too (V-1489):
// whatever they wrote is still found by every other filter.
//
// Run: PKGS='./business/GlobalSearch/' integ_rel.sh <tree> <log> '^TestMyTeamLeavesADeactivatedTeammateOut$'

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/tests/integration"
)

func TestMyTeamLeavesADeactivatedTeammateOut(t *testing.T) {
	dg := integration.SetupDgraph(t)
	ann, zed, gone := uuid.NewString(), uuid.NewString(), uuid.NewString()
	team := uuid.NewString()
	person := func(blank, id, name string, deleted any) map[string]any {
		m := map[string]any{"uid": "_:" + blank, "dgraph.type": "User", "user_uuid": id, "user_name": name,
			"user_full_name": name, "user_email_id": name + "@example.test", "is_external": false, "is_bot": false}
		if deleted != nil {
			m["user_deleted_at"] = deleted
		}
		return m
	}
	// ann is a live member, zed a live admin, gone a deactivated member and
	// admin: both of the team's people edges hold the deactivated teammate.
	dg.Mutate(t, []map[string]any{
		person("a", ann, "ann", "0001-01-01T00:00:00Z"),
		person("z", zed, "zed", nil),
		person("d", gone, "gone", time.Now().UTC().Format(time.RFC3339)),
		{"uid": "_:t", "dgraph.type": "Team", "team_uuid": team, "team_name": "mates-team", "team_deleted_at": "0001-01-01T00:00:00Z",
			"team_members": []map[string]string{{"uid": "_:a"}, {"uid": "_:d"}},
			"team_admins":  []map[string]string{{"uid": "_:d"}, {"uid": "_:z"}}},
	})
	mates, err := teamMates(context.Background(), "", []string{team})
	if err != nil {
		t.Fatalf("teamMates: %v", err)
	}
	if !slices.Contains(mates, ann) || !slices.Contains(mates, zed) {
		t.Errorf("@my_team lost a live teammate: %v (want %s and %s)", mates, ann, zed)
	}
	if slices.Contains(mates, gone) {
		t.Errorf("@my_team holds the DEACTIVATED teammate %s: %v", gone, mates)
	}
}
