//go:build integration
// +build integration

package integration_test

// V-1482, V-1489: a deactivated member is neither offered nor listed. The
// "add someone" pickers (a team's, a project's, a channel's, a group DM's),
// the workspace people list behind /user/allUsers (the @mention, new-DM,
// goal-owner and person-cell pickers) and the member lists behind
// /project/membersInfo (the assignee pickers) and /team/membersInfo used to
// offer a deactivated member, who could then be added or given work they
// can't sign in to do. One rule: dgraphquery.Live("user_deleted_at") inside
// each query's @filter, as the typed people search has it (V-1471).
//
// A live member's node carries the zero deletion time or none at all; both
// must stay.
//
// Run: go test -tags=integration ./tests/integration/ -run '^(TestPeoplePickersOfferNoDeactivatedMember|TestMemberListsOfferNoDeactivatedMember)$' -v

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	teamBusiness "github.com/akashc777/OneCamp/business/Team"
	projectDomain "github.com/akashc777/OneCamp/domain/Project"
	teamDomain "github.com/akashc777/OneCamp/domain/Team"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/tests/integration"
)

const pickersZeroTime = "0001-01-01T00:00:00Z"

func pickersHas(users []*dgraphStruct.DgraphUser, id string) bool {
	for _, u := range users {
		if u != nil && u.Uuid == id {
			return true
		}
	}
	return false
}

func pickersPerson(blank, id, name string, deleted any) map[string]any {
	m := map[string]any{"uid": "_:" + blank, "dgraph.type": "User", "user_uuid": id,
		"user_name": name, "user_full_name": name, "user_email_id": name + "@example.test", "is_external": false, "is_bot": false}
	if deleted != nil {
		m["user_deleted_at"] = deleted
	}
	return m
}

func TestPeoplePickersOfferNoDeactivatedMember(t *testing.T) {
	ctx := context.Background()
	dg := integration.SetupDgraph(t)
	live, noStamp, gone := uuid.NewString(), uuid.NewString(), uuid.NewString()
	team, team2, project, channel := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	off := time.Now().UTC().Format(time.RFC3339)
	// Three members: live with the zero time, live with no deletion time,
	// deactivated. A team holds all three, a second team only the first; a
	// project of the first team, a channel and a group DM hold only the first.
	uids := dg.Mutate(t, []map[string]any{
		pickersPerson("a", live, "pickers-live", pickersZeroTime),
		pickersPerson("b", noStamp, "pickers-nostamp", nil),
		pickersPerson("d", gone, "pickers-gone", off),
		{"uid": "_:t", "dgraph.type": "Team", "team_uuid": team, "team_name": "pickers-team", "team_deleted_at": pickersZeroTime,
			"team_members": []map[string]string{{"uid": "_:a"}, {"uid": "_:b"}, {"uid": "_:d"}}},
		{"uid": "_:t2", "dgraph.type": "Team", "team_uuid": team2, "team_name": "pickers-team2", "team_deleted_at": pickersZeroTime,
			"team_members": []map[string]string{{"uid": "_:a"}}},
		{"uid": "_:p", "dgraph.type": "Project", "project_uuid": project, "project_name": "pickers-project", "project_deleted_at": pickersZeroTime,
			"project_team": map[string]string{"uid": "_:t"}, "project_members": []map[string]string{{"uid": "_:a"}}},
		{"uid": "_:c", "dgraph.type": "Channel", "ch_uuid": channel, "ch_name": "pickers-channel", "ch_deleted_at": pickersZeroTime,
			"ch_members": []map[string]string{{"uid": "_:a"}}},
		{"uid": "_:g", "dgraph.type": "DM", "dm_grouping_id": "pickers-" + live,
			"dm_participants": []map[string]string{{"uid": "_:a"}}},
	})

	// Each list must offer the live member it should (both kinds of live
	// node) and never the deactivated one.
	check := func(what string, users []*dgraphStruct.DgraphUser, err error, wantLive ...string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		for _, id := range wantLive {
			if !pickersHas(users, id) {
				t.Errorf("%s: the live member %s is missing", what, id)
			}
		}
		if pickersHas(users, gone) {
			t.Errorf("%s: offers the DEACTIVATED member", what)
		}
	}
	all, err := userDomain.GetDgraphUsersFirst(ctx, 5000)
	check("GetDgraphUsersFirst (/user/allUsers)", all, err, live, noStamp)
	inTeam, err := userDomain.GetUsersListWhoDontBelongToTheTeam(ctx, team2)
	check("GetUsersListWhoDontBelongToTheTeam", inTeam, err, noStamp)
	inProject, err := userDomain.GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam(ctx, team, project)
	check("GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam", inProject, err, noStamp)
	inChannel, err := userDomain.DgraphUsersListNotExistInGivenChannel(ctx, channel)
	check("DgraphUsersListNotExistInGivenChannel", inChannel, err, noStamp)
	inDM, err := userDomain.GetUsersListWhoDontBelongToTheDM(ctx, uids["g"])
	check("GetUsersListWhoDontBelongToTheDM", inDM, err, noStamp)
}

// The member lists, through the business calls the routes make: the
// deactivated member is not listed, and an admin among the live members is
// still marked one, whether or not the deactivated member was an admin too.
func TestMemberListsOfferNoDeactivatedMember(t *testing.T) {
	ctx := context.Background()
	dg := integration.SetupDgraph(t)
	ann, zed, gone := uuid.NewString(), uuid.NewString(), uuid.NewString()
	team, project := uuid.NewString(), uuid.NewString()
	off := time.Now().UTC().Format(time.RFC3339)
	// Names sort gone < zed: the deactivated admin comes first among the
	// admins, as the in-step admin walk read them.
	both := []map[string]string{{"uid": "_:a"}, {"uid": "_:z"}, {"uid": "_:d"}}
	admins := []map[string]string{{"uid": "_:d"}, {"uid": "_:z"}}
	uids := dg.Mutate(t, []map[string]any{
		pickersPerson("a", ann, "ann", pickersZeroTime),
		pickersPerson("z", zed, "zed", nil),
		pickersPerson("d", gone, "gone", off),
		{"uid": "_:t", "dgraph.type": "Team", "team_uuid": team, "team_name": "lists-team", "team_deleted_at": pickersZeroTime,
			"team_members": both, "team_admins": admins},
		{"uid": "_:p", "dgraph.type": "Project", "project_uuid": project, "project_name": "lists-project", "project_deleted_at": pickersZeroTime,
			"project_team": map[string]string{"uid": "_:t"}, "project_members": both, "project_admins": admins},
	})
	check := func(what string, members []*dgraphStruct.DgraphUser) {
		t.Helper()
		if !pickersHas(members, ann) || !pickersHas(members, zed) {
			t.Errorf("%s: a live member is missing", what)
		}
		if pickersHas(members, gone) {
			t.Errorf("%s: lists the DEACTIVATED member", what)
		}
		for _, m := range members {
			if m != nil && m.Uuid == zed && !m.IsAdmin {
				t.Errorf("%s: the live admin is not marked an admin", what)
			}
			if m != nil && m.Uuid == ann && m.IsAdmin {
				t.Errorf("%s: a member is marked an admin", what)
			}
		}
	}
	p, err := projectBusiness.GetDgraphProjectMemberInfo(ctx, project, uids["a"])
	if err != nil || p == nil {
		t.Fatalf("project members: %v", err)
	}
	check("GetDgraphProjectMemberInfo (/project/membersInfo)", p.Members)
	pc, err := projectBusiness.GetDgraphProjectCombinedMemberInfo(ctx, project, uids["a"])
	if err != nil || pc == nil {
		t.Fatalf("project combined members: %v", err)
	}
	check("GetDgraphProjectCombinedMemberInfo", pc.Members)
	tm, err := teamBusiness.GetDgraphTeamMemberListByTeamUUID(ctx, team, uids["a"])
	if err != nil || tm == nil {
		t.Fatalf("team members: %v", err)
	}
	check("GetDgraphTeamMemberListByTeamUUID (/team/membersInfo)", tm.Members)

	// The admins edges themselves, as the domain reads them: the business
	// calls above mark admins by set, so a deactivated admin left on the
	// admins edge would not show there. Search's @my_team reads this team
	// list's admins too.
	adminsLeave := func(what string, list []*dgraphStruct.DgraphUser) {
		t.Helper()
		if !pickersHas(list, zed) {
			t.Errorf("%s: the live admin is missing from the admins", what)
		}
		if pickersHas(list, gone) {
			t.Errorf("%s: lists the DEACTIVATED admin among the admins", what)
		}
	}
	dp, err := projectDomain.GetDgraphProjectMemberInfo(ctx, project, uids["a"])
	if err != nil || dp == nil {
		t.Fatalf("project domain read: %v", err)
	}
	adminsLeave("projectDomain.GetDgraphProjectMemberInfo", dp.Admins)
	dt, err := teamDomain.GetDgraphTeamMemberListByTeamUUID(ctx, team, uids["a"])
	if err != nil || dt == nil {
		t.Fatalf("team domain read: %v", err)
	}
	adminsLeave("teamDomain.GetDgraphTeamMemberListByTeamUUID", dt.Admins)
}
