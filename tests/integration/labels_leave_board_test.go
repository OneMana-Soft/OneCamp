//go:build integration

package integration_test

// A board on the stage of a call that admits guests is shown outside the
// workspace (business/Label MayLeave, external-share): one whose label keeps
// it in doesn't take that stage, and a guest's grant on the board on the
// stage asks its label again on every open.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestContentLeaves' -v

import (
	"context"
	"testing"

	"github.com/google/uuid"

	callControlBusiness "github.com/akashc777/OneCamp/business/CallControl"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestContentLeavesToACallsGuestsAsTheBoardsLabelSays(t *testing.T) {
	ctx := context.Background()
	pg := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, pg.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	dg := integration.SetupDgraph(t)
	integration.StubMqttClient(t)
	lk := integration.SetupLiveKit(t)
	t.Setenv("JWT_SECRET", "call-board-label-integration-secret")
	if err := settingsBusiness.SetGuestAccessEnabled(true); err != nil {
		t.Fatal(err)
	}
	people := seedChannel(t, pg, dg, uuid.NewString(), "maya")
	meeting, err := guestBusiness.CreateInstantMeeting(ctx, people["maya"], "")
	if err != nil {
		t.Fatal(err)
	}
	host := join(t, lk, meeting.HostToken)
	t.Cleanup(host.room.Disconnect)
	joinSettled(t, meeting.Room, people["maya"].Uid, host)
	connected(t, ctx, meeting.Room, people["maya"].Uid)
	door, err := guestBusiness.OpenDoor(ctx, meeting.GuestToken)
	if err != nil {
		t.Fatal(err)
	}
	guestToken, _, err := guestBusiness.IssueGuestMeetingToken(ctx, door, "Gia", "")
	if err != nil {
		t.Fatal(err)
	}
	gia := join(t, lk, guestToken)
	t.Cleanup(gia.room.Disconnect)
	identity, _, err := callControlBusiness.GuestOf(guestToken)
	if err != nil {
		t.Fatal(err)
	}
	joinSettled(t, meeting.Room, identity, gia)
	connected(t, ctx, meeting.Room, identity)
	s, err := callStateBusiness.Current(ctx, callStateBusiness.Ref{Kind: callStateBusiness.KindMeeting, ID: meeting.MeetingID})
	if err != nil || s == nil {
		t.Fatalf("no meeting recorded: %v", err)
	}

	maya := labelBusiness.Who{UserUID: people["maya"].Uid, UserUUID: people["maya"].Uuid, UserID: uuid.MustParse(people["maya"].Uuid), Admin: true}
	name, rules := "Internal", []string{labelBusiness.RuleNoGuestLinks}
	internal, err := labelBusiness.Define(ctx, maya, labelBusiness.Input{Name: &name, Rules: &rules})
	if err != nil {
		t.Fatal(err)
	}

	made, err := callControlBusiness.Act(ctx, people["maya"], s.ID, callControlBusiness.Action{Action: callControlBusiness.ActNewBoard})
	if err != nil || made.Board == "" {
		t.Fatalf("Maya's new board on the stage: %+v, %v", made, err)
	}
	got, err := callControlBusiness.GuestBoardToken(ctx, "Bearer "+guestToken)
	if err != nil {
		t.Fatalf("Gia's board token with Maya's board on the stage: %v", err)
	}
	if _, err := guestBusiness.AuthorizeGuestCallBoard(ctx, got.CollabToken, made.Board); err != nil {
		t.Fatalf("Gia opens the unlabelled board on the stage: %v", err)
	}

	if _, err := labelBusiness.Put(ctx, maya, "board", made.Board, &internal.ID); err != nil {
		t.Fatalf("Maya labels her board Internal: %v", err)
	}
	if _, err := guestBusiness.AuthorizeGuestCallBoard(ctx, got.CollabToken, made.Board); err == nil {
		t.Errorf("Gia opens the board labelled Internal on the stage, want it refused")
	}

	if _, err := callControlBusiness.Act(ctx, people["maya"], s.ID, callControlBusiness.Action{Action: callControlBusiness.ActStopBoard}); err != nil {
		t.Fatalf("Maya taking her board down: %v", err)
	}
	_, err = callControlBusiness.Act(ctx, people["maya"], s.ID, callControlBusiness.Action{Action: callControlBusiness.ActPresentBoard, Board: made.Board})
	labelRefusal(t, "Maya puts her board labelled Internal on the stage of a meeting that admits guests", err, "Internal")

	t.Run("a board whose label keeps only its exports in goes on a meeting's stage", func(t *testing.T) {
		name, rules := "Drafts", []string{labelBusiness.RuleNoExport}
		drafts, err := labelBusiness.Define(ctx, maya, labelBusiness.Input{Name: &name, Rules: &rules})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := labelBusiness.Put(ctx, maya, "board", made.Board, &drafts.ID); err != nil {
			t.Fatalf("Maya labels her board Drafts: %v", err)
		}
		if _, err := callControlBusiness.Act(ctx, people["maya"], s.ID, callControlBusiness.Action{Action: callControlBusiness.ActPresentBoard, Board: made.Board}); err != nil {
			t.Fatalf("Maya puts her board labelled Drafts on the meeting's stage: %v", err)
		}
		if _, err := guestBusiness.AuthorizeGuestCallBoard(ctx, got.CollabToken, made.Board); err != nil {
			t.Fatalf("Gia opens the board labelled Drafts on the stage: %v", err)
		}
	})
}
