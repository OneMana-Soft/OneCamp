//go:build integration
// +build integration

package integration_test

// A new place (on a team, in a project, in a group chat) is given only to a
// live member of the workspace. Postgres decides who that is: someone whose
// deactivation has been written there, while the graph's copy of it hasn't
// landed yet, is refused like anyone deactivated, and nothing is written.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestAPlaceIsGivenOnlyToALiveMember|TestAGroupsNewPeopleAreLiveMembers|TestAPrivateChannelFromAGroupAddsOnlyLiveMembers' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	dmAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	sendBusiness "github.com/akashc777/OneCamp/business/Send"
	chatController "github.com/akashc777/OneCamp/controllers/Chat"
	conversationController "github.com/akashc777/OneCamp/controllers/Conversation"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	teamController "github.com/akashc777/OneCamp/controllers/Team"
	conversationDomain "github.com/akashc777/OneCamp/domain/Conversation"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/go-chi/chi/v5"
)

// The team's admin (Dee) and the project's admin (Ana) add someone whose
// account Postgres says is deactivated: Eve to the team, Cy (on the team) to
// the project. Each is refused as deactivated and neither edge is written.
func TestAPlaceIsGivenOnlyToALiveMember(t *testing.T) {
	w := seedWorkWorld(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	eve, cy := w.people["eve"].String(), w.people["cy"].String()
	deactivatedInPostgres(t, w.env, w.people["eve"])
	deactivatedInPostgres(t, w.env, w.people["cy"])
	call := func(h http.HandlerFunc, who string, body map[string]any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
			WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, w.account(who))))
		return rec.Code, rec.Body.String()
	}

	code, body := call(teamController.AddMemberToTeam, "dee", map[string]any{"team_uuid": w.team, "member_uuid": eve})
	refusedAsDeactivated(t, "adding someone deactivated in Postgres alone to a team", code, body)
	if edgeHolders(t, w.dg, "team_uuid", w.team, "team_members")[eve] {
		t.Error("Eve is on the team after the request, want nothing written")
	}

	code, body = call(projectController.AddMemberToProject, "ana", map[string]any{"project_uuid": w.project, "user_uuid": cy})
	refusedAsDeactivated(t, "adding someone deactivated in Postgres alone to a project", code, body)
	if edgeHolders(t, w.dg, "project_uuid", w.project, "project_members")[cy] {
		t.Error("Cy is in the project after the request, want nothing written")
	}
}

// Maya adds Kim, whose account Postgres says is deactivated, to her group
// with Jonas and Noor (a group starts with three): refused as deactivated (409), and no group with Kim is opened.
// Then she adds a mixed batch, Lee (live) with Kim: the whole batch is refused
// the same way, and no group is opened, neither with both nor with Lee alone.
func TestAGroupsNewPeopleAreLiveMembers(t *testing.T) {
	ctx := context.Background()
	w := newIndexWorld(t, "maya", "jonas", "noor", "lee", "kim")
	maya := w.info(t, "maya")
	ids := []string{w.people["maya"].String(), w.people["jonas"].String(), w.people["noor"].String()}
	grp, err := helpers.GenerateGroupID(ids)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(dmAdapter.ChatInfo{Participants: []string{w.uids["maya"], w.uids["jonas"], w.uids["noor"]}, TextHtml: "<p>The plan</p>"})
	rec := httptest.NewRecorder()
	chatController.CreateGroupChat(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
		WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, *maya)))
	if rec.Code != http.StatusOK {
		t.Fatalf("Maya's first message to the group: %d %s", rec.Code, rec.Body.String())
	}
	deactivatedInPostgres(t, w.env, w.people["kim"])

	opened, err := conversationBusiness.AddPeople(ctx, maya, conversationBusiness.Ref{Kind: conversationBusiness.KindGroup, ID: grp},
		[]string{w.people["kim"].String()}, conversationBusiness.ShareNone)
	var rj *sendBusiness.Rejection
	if !errors.As(err, &rj) || rj.Status != http.StatusConflict || rj.Msg != "They can't be added: their account is deactivated." {
		t.Errorf("adding someone deactivated in Postgres alone to a group: opened %+v, err %v; want 409 saying their account is deactivated", opened, err)
	}
	notOpened := func(what string, names ...string) {
		t.Helper()
		with := slices.Clone(ids)
		for _, n := range names {
			with = append(with, w.people[n].String())
		}
		id, err := helpers.GenerateGroupID(with)
		if err != nil {
			t.Fatal(err)
		}
		if people, err := conversationDomain.PeopleOf(ctx, id); !errors.Is(err, conversationDomain.ErrNoConversation) {
			t.Errorf("%s: the group with %v is open (%d people, err %v), want nothing written", what, names, len(people), err)
		}
	}
	notOpened("adding someone deactivated in Postgres alone to a group", "kim")

	opened, err = conversationBusiness.AddPeople(ctx, maya, conversationBusiness.Ref{Kind: conversationBusiness.KindGroup, ID: grp},
		[]string{w.people["lee"].String(), w.people["kim"].String()}, conversationBusiness.ShareNone)
	rj = nil
	if !errors.As(err, &rj) || rj.Status != http.StatusConflict || rj.Msg != "They can't be added: their account is deactivated." {
		t.Errorf("adding a live member with someone deactivated in Postgres alone to a group: opened %+v, err %v; want 409 saying their account is deactivated", opened, err)
	}
	notOpened("adding a live member with someone deactivated in Postgres alone", "lee", "kim")
	notOpened("adding a live member with someone deactivated in Postgres alone", "lee")
}

// Maya makes a private channel from her group with Jonas and Noor, adding Lee
// (live) and Kim, whose account Postgres says is deactivated, through the
// route (POST /conversations/group/{id}/private-channel): refused as
// deactivated (409), and no channel is made, so no one is put on one.
func TestAPrivateChannelFromAGroupAddsOnlyLiveMembers(t *testing.T) {
	ctx := context.Background()
	w := newIndexWorld(t, "maya", "jonas", "noor", "lee", "kim")
	maya := w.info(t, "maya")
	ids := []string{w.people["maya"].String(), w.people["jonas"].String(), w.people["noor"].String()}
	grp, err := helpers.GenerateGroupID(ids)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(dmAdapter.ChatInfo{Participants: []string{w.uids["maya"], w.uids["jonas"], w.uids["noor"]}, TextHtml: "<p>The plan</p>"})
	rec := httptest.NewRecorder()
	chatController.CreateGroupChat(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
		WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, *maya)))
	if rec.Code != http.StatusOK {
		t.Fatalf("Maya's first message to the group: %d %s", rec.Code, rec.Body.String())
	}
	deactivatedInPostgres(t, w.env, w.people["kim"])

	name := "plan-crew"
	raw, _ = json.Marshal(map[string]any{"name": name, "people": []string{w.people["lee"].String(), w.people["kim"].String()}})
	rc := chi.NewRouteContext()
	rc.URLParams.Add("kind", "group")
	rc.URLParams.Add("id", grp)
	rec = httptest.NewRecorder()
	conversationController.MakePrivateChannel(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).
		WithContext(context.WithValue(context.WithValue(ctx, helpers.UserInfoContextKey, *maya), chi.RouteCtxKey, rc)))
	refusedAsDeactivated(t, "making a private channel from a group with someone deactivated in Postgres alone", rec.Code, rec.Body.String())
	made, err := channelBusiness.CheckIfChannelExist(ctx, &name)
	if err != nil {
		t.Fatal(err)
	}
	if made {
		t.Errorf("the channel %q was made after the refusal, want nothing written", name)
	}
}
