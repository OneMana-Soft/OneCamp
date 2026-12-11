//go:build integration

package integration_test

// A recording keeps the board on the stage (UXA6-2, item 26a). The recording
// stage's entrance hands the recorder, beside its LiveKit token, a board
// token of its own: read-only, for the board on the stage of the one call it
// is recording, while that call goes on, a recording of it runs and the
// recorder is in its room, as a real LiveKit sees it. Here it is asked as the
// collaboration service asks it (POST /boardColab/guestAuthorize), and as the
// board's pictures do.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	lka "github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"

	callControlBusiness "github.com/akashc777/OneCamp/business/CallControl"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	guestController "github.com/akashc777/OneCamp/controllers/Guest"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/akashc777/OneCamp/tests/integration"
)

// boardAnswer is what the API answers the collaboration service for a guest
// marker's token on board: its status, and whether it may draw.
func boardAnswer(t *testing.T, token, board string) (int, bool) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/boardColab/guestAuthorize", strings.NewReader(`{"board_uuid":"`+board+`"}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	guestController.GuestBoardColabAuthorize(w, r)
	var out struct {
		CanEdit *bool `json:"canEdit"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.CanEdit != nil && *out.CanEdit
}

// docAnswer is the same for a doc (POST /docColab/guestAuthorize).
func docAnswer(token, doc string) int {
	r := httptest.NewRequest(http.MethodPost, "/docColab/guestAuthorize", strings.NewReader(`{"doc_uuid":"`+doc+`"}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	guestController.GuestDocColabAuthorize(w, r)
	return w.Code
}

// boardOnStage puts Asha's new board on the stage of a channel's call in a
// room of its own, with everyone in the call drawing on it (the default).
// Whatever guests may do too, the recorder only reads: the recorder's path
// answers read-only before it reads the call's drawing rules
// (business/Guest's TestTheRecorderReadsTheBoardOnItsCallsStageAndNeverDraws;
// "Guests can draw" needs the collaboration service, which no test here runs).
func boardOnStage(t *testing.T, ctx context.Context, room string, people map[string]*dgraphStruct.DgraphUser, s string) string {
	t.Helper()
	made, err := callControlBusiness.Act(ctx, people["Asha"], s, callControlBusiness.Action{Action: callControlBusiness.ActNewBoard})
	if err != nil || made.Board == "" {
		t.Fatalf("Asha's new board on the stage of %s: %+v, %v", room, made, err)
	}
	return made.Board
}

// entrance opens the recording stage with the ticket of the recording info,
// as its recorder does, and answers the 302's fragment: what the page is
// handed.
func entrance(t *testing.T, info *livekit.EgressInfo) url.Values {
	t.Helper()
	rec := openStage(ticketOf(t, info))
	page, fragment, _ := strings.Cut(rec.Header().Get("Location"), "#")
	q, err := url.ParseQuery(fragment)
	if rec.Code != http.StatusFound || err != nil || page != "https://team.example.test/call-recording-layout" {
		t.Fatalf("the stage answered %d to %q (%v), want a 302 to the layout page", rec.Code, page, err)
	}
	return q
}

// enters is entrance's fragment as the recorder reads it: its board token
// (b), its LiveKit token (t) and that token's identity.
func enters(t *testing.T, info *livekit.EgressInfo) (board, lkToken, identity string) {
	t.Helper()
	q := entrance(t, info)
	if q.Get("b") == "" {
		t.Fatal("the recorder came in with no board token: its recording draws the people without the board")
	}
	v, err := lka.ParseAPIToken(q.Get("t"))
	if err != nil {
		t.Fatal(err)
	}
	return q.Get("b"), q.Get("t"), v.Identity()
}

// recorderTokenNaming signs a recorder's board token as the server would
// (business/LiveKit recorderBoardToken's claims), naming call, room and
// identity as given: a token whose call and room disagree, which only a
// forger holds, so the stage query's own room check is what refuses it.
func recorderTokenNaming(t *testing.T, call, room, identity string) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub": identity, "name": "Recording", "guest": true, "rec": true, "call": call, "room": room,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString([]byte(os.Getenv("JWT_SECRET")))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestTheRecordersBoardTokenReadsItsCallsBoardAloneWhileTheCallItsRecordingAndItsRecorderAreThere(t *testing.T) {
	ctx, pg, dg, lk := breakoutEnv(t)
	egress := lk.UseFakeEgress(t)
	t.Setenv("FE_HOST_DOMAIN", "")
	t.Setenv("FRONTEND_DOMAIN", "team.example.test")
	t.Setenv("BACKEND_DOMAIN", "api.example.test")
	t.Setenv("JWT_SECRET", "the integration server's secret")

	room := uuid.NewString()
	people := stageChannel(t, pg, dg, room)
	s, _ := enterCall(t, ctx, lk, room, people, "Asha", "Ben")
	board := boardOnStage(t, ctx, room, people, s.ID)
	info := startRecordingOf(t, egress, room, people["Asha"])

	// Another call, in a room of its own, with a board of its own on its stage.
	other := uuid.NewString()
	otherPeople := stageChannel(t, pg, dg, other)
	o, _ := enterCall(t, ctx, lk, other, otherPeople, "Asha", "Ben")
	otherBoard := boardOnStage(t, ctx, other, otherPeople, o.ID)

	// Each call's recorder, as the recording stage's entrance sends it on: its LiveKit token (t) and its board token (b).
	token, lkToken, identity := enters(t, info)
	otherInfo := startRecordingOf(t, egress, other, otherPeople["Asha"])
	otherToken, otherLK, otherIdentity := enters(t, otherInfo)

	t.Run("a browser can't get one", func(t *testing.T) {
		// Everyone in the call reads the room's metadata; the token is in none of it.
		r, err := livekitInit.LiveKitService.GetRoom(ctx, room)
		if err != nil || strings.Contains(r.Metadata, token) {
			t.Errorf("the room's metadata carries the recorder's board token (%v)", err)
		}
		// The guests' route answers a guest's call token alone: the recorder's LiveKit token buys nothing there.
		if _, err := callControlBusiness.GuestBoardToken(ctx, "Bearer "+lkToken); !errors.Is(err, callControlBusiness.ErrNotInCall) {
			t.Errorf("the recorder's LiveKit token at the guests' board-token route: %v, want ErrNotInCall", err)
		}
		// The ticket is used: no second recorder, and no second board token.
		if why := stageRefused(openStage(ticketOf(t, info))); why != "" {
			t.Errorf("the used ticket is answered with %s, want a bare 404", why)
		}
	})

	// Each recorder in its room, as egress's Chrome is once the page connects. Each step that expects a refusal
	// first sees its recorder still there, so the refusal is for the reason the step names.
	recorder := join(t, lk, lkToken)
	otherRecorder := join(t, lk, otherLK)
	here := func(t *testing.T, room, identity string, want bool) {
		t.Helper()
		eventually(t, fmt.Sprintf("recorder %s in %s to be %v", identity, room, want), func() bool {
			h, _ := livekitInit.LiveKitService.RoomHasParticipant(ctx, room, identity)
			return h == want
		})
	}
	here(t, room, identity, true)
	here(t, other, otherIdentity, true)
	// Why a recorder left, for whoever reads a failure.
	gone := func(j *joined) any { return j.disconnected.Load() }

	t.Run("it reads its board, and never draws on it", func(t *testing.T) {
		if code, edit := boardAnswer(t, token, board); code != http.StatusOK || edit {
			t.Fatalf("the recorder on its call's board (everyone draws): %d, draws %v; want 200 read-only", code, edit)
		}
		if on, err := guestBusiness.GuestCallBoardOf(ctx, token); err != nil || on != board {
			t.Errorf("its pictures open %q (%v), want its call's board", on, err)
		}
		if code, edit := boardAnswer(t, otherToken, otherBoard); code != http.StatusOK || edit {
			t.Errorf("the other call's recorder on its own board: %d, draws %v; want 200 read-only", code, edit)
		}
	})

	t.Run("another board, another call's board, or a doc is refused", func(t *testing.T) {
		if code, _ := boardAnswer(t, token, otherBoard); code != http.StatusUnauthorized {
			t.Errorf("the board on another call's stage: %d, want 401", code)
		}
		if code, _ := boardAnswer(t, otherToken, board); code != http.StatusUnauthorized {
			t.Errorf("the other call's recorder on this call's board: %d, want 401", code)
		}
		if code, _ := boardAnswer(t, token, uuid.NewString()); code != http.StatusUnauthorized {
			t.Errorf("a board on no stage: %d, want 401", code)
		}
		if code := docAnswer(token, board); code != http.StatusUnauthorized {
			t.Errorf("as a doc: %d, want 401", code)
		}
		// This call named with another room, where a recorder of its own is (the other call's, recording it): the
		// call is asked in its own room alone (RecorderStageQuery's s.room = $2).
		if code, _ := boardAnswer(t, recorderTokenNaming(t, s.ID, other, otherIdentity), board); code != http.StatusUnauthorized {
			t.Errorf("this call's board through a token naming another room and the recorder there: %d, want 401", code)
		}
	})

	t.Run("only while its board is on the stage", func(t *testing.T) {
		if _, err := callControlBusiness.Act(ctx, people["Asha"], s.ID, callControlBusiness.Action{Action: callControlBusiness.ActStopBoard}); err != nil {
			t.Fatal(err)
		}
		if code, _ := boardAnswer(t, token, board); code != http.StatusUnauthorized {
			t.Errorf("the board taken off the stage: %d, want 401", code)
		}
		if _, err := callControlBusiness.Act(ctx, people["Asha"], s.ID, callControlBusiness.Action{Action: callControlBusiness.ActPresentBoard, Board: board}); err != nil {
			t.Fatal(err)
		}
		if code, edit := boardAnswer(t, token, board); code != http.StatusOK || edit {
			t.Errorf("the board back on the stage: %d, draws %v; want 200 read-only", code, edit)
		}
	})

	t.Run("only while its own recorder is in the room", func(t *testing.T) {
		otherRecorder.room.Disconnect()
		here(t, other, otherIdentity, false)
		if code, _ := boardAnswer(t, otherToken, otherBoard); code != http.StatusUnauthorized {
			t.Errorf("its recorder gone, its call and recording going on: %d, want 401", code)
		}
	})

	t.Run("only while a recording of its call runs", func(t *testing.T) {
		endRecording(t, lk, egress, info.EgressId)
		settle(t)
		here(t, room, identity, true)
		if code, _ := boardAnswer(t, token, board); code != http.StatusUnauthorized {
			t.Errorf("the recording stopped, its recorder still there: %d, want 401", code)
		}
		again := startRecordingOf(t, egress, room, people["Asha"])
		if again.EgressId == info.EgressId {
			t.Fatal("no second recording started")
		}
		if code, _ := boardAnswer(t, token, board); code != http.StatusOK {
			// Why, for whoever reads the failure: the call's recordings as Call State has them, and the recorder as LiveKit sees it.
			rs, err := callStateModel.Recordings(ctx, uuid.MustParse(s.ID))
			h, herr := livekitInit.LiveKitService.RoomHasParticipant(ctx, room, identity)
			var ended []bool
			for _, r := range rs {
				ended = append(ended, r.EndedAt != nil)
			}
			t.Errorf("recorded again, its recorder still there: %d, want 200 (recordings ended %v, %v; recorder here %v, %v, left %v)", code, ended, err, h, herr, gone(recorder))
		}
	})

	t.Run("not after the call ends", func(t *testing.T) {
		here(t, room, identity, true)
		r, err := livekitInit.LiveKitService.GetRoom(ctx, room)
		if err != nil {
			t.Fatal(err)
		}
		lkWebhook(t, lk, &livekit.WebhookEvent{Event: "room_finished", Room: &livekit.Room{Name: room, Sid: r.Sid}})
		settle(t)
		if code, _ := boardAnswer(t, token, board); code != http.StatusUnauthorized {
			t.Errorf("after the call ended: %d, want 401", code)
		}
		if _, err := guestBusiness.GuestCallBoardOf(ctx, token); !errors.Is(err, guestBusiness.ErrInvalidGrant) {
			t.Errorf("its pictures after the call ended: %v, want ErrInvalidGrant", err)
		}
	})
}

// stageBoard is the board on room's stage as the room's metadata carries it
// to everyone in the call, the recorder's page too: its id, and whether it is
// marked kept from recordings.
func stageBoard(t *testing.T, ctx context.Context, room string) (string, bool) {
	t.Helper()
	r, err := livekitInit.LiveKitService.GetRoom(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Board *struct {
			UUID string `json:"uuid"`
			Kept bool   `json:"kept_from_recordings"`
		} `json:"board"`
	}
	if err := json.Unmarshal([]byte(r.Metadata), &meta); err != nil || meta.Board == nil {
		t.Fatalf("no board in %s's metadata (%v)", room, err)
	}
	return meta.Board.UUID, meta.Board.Kept
}

// refusalRows is how many rows in the log say a label refused something of board.
func refusalRows(t *testing.T, pg *integration.Env, board string) int {
	t.Helper()
	var n int
	if err := pg.PG.QueryRow(`SELECT COUNT(*) FROM admin_audit_log WHERE action = 'board.label_refused' AND metadata->>'item_id' = $1`, board).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A recording is an export of the call (CR 4990): a board whose label keeps
// its exports in never enters one. The entrance mints no board token while
// one is on the stage, so the page draws the people; a token minted with
// none up is refused for one put on the stage later, or labelled while it is
// up, on every use; and the stage's metadata marks such a board, so the page
// draws the people for it rather than a frame its token can't fill. The mark
// is written with the stage, which is no attempt: no row in the log. Each
// refused use is one.
func TestARecordingLeavesOutABoardItsLabelKeepsFromExports(t *testing.T) {
	ctx, pg, dg, lk := breakoutEnv(t)
	egress := lk.UseFakeEgress(t)
	t.Setenv("FE_HOST_DOMAIN", "")
	t.Setenv("FRONTEND_DOMAIN", "team.example.test")
	t.Setenv("BACKEND_DOMAIN", "api.example.test")
	t.Setenv("JWT_SECRET", "the integration server's secret")

	room := uuid.NewString()
	people := stageChannel(t, pg, dg, room)
	s, _ := enterCall(t, ctx, lk, room, people, "Asha", "Ben")
	asha := labelBusiness.Who{UserUID: people["Asha"].Uid, UserUUID: people["Asha"].Uuid, UserID: uuid.MustParse(people["Asha"].Uuid), Admin: true}
	name, rules := "Drafts "+room[:8], []string{labelBusiness.RuleNoExport}
	drafts, err := labelBusiness.Define(ctx, asha, labelBusiness.Input{Name: &name, Rules: &rules})
	if err != nil {
		t.Fatal(err)
	}
	act := func(a callControlBusiness.Action) {
		t.Helper()
		if _, err := callControlBusiness.Act(ctx, people["Asha"], s.ID, a); err != nil {
			t.Fatalf("Asha's %s: %v", a.Action, err)
		}
	}

	// Asha's board, labelled Drafts (no exports), on the stage.
	board := boardOnStage(t, ctx, room, people, s.ID)
	if _, err := labelBusiness.Put(ctx, asha, "board", board, &drafts.ID); err != nil {
		t.Fatal(err)
	}
	act(callControlBusiness.Action{Action: callControlBusiness.ActStopBoard})
	act(callControlBusiness.Action{Action: callControlBusiness.ActPresentBoard, Board: board})

	t.Run("the stage marks it kept from recordings, and writing the mark refuses no one", func(t *testing.T) {
		if on, kept := stageBoard(t, ctx, room); on != board || !kept {
			t.Errorf("the stage's metadata carries board %s kept %v, want Asha's labelled board marked kept from recordings", on, kept)
		}
		if n := refusalRows(t, pg, board); n != 0 {
			t.Errorf("putting the labelled board on the stage wrote %d refusal rows, want none: nothing was refused", n)
		}
	})

	info := startRecordingOf(t, egress, room, people["Asha"])
	t.Run("a recording started while it is up gets no board token, and draws the people", func(t *testing.T) {
		q := entrance(t, info)
		if q.Get("b") != "" || q.Get("t") == "" || q.Get("lk") == "" {
			t.Errorf("the fragment has b %v, t %v, lk %v: want the recorder's LiveKit token and no board token",
				q.Get("b") != "", q.Get("t") != "", q.Get("lk") != "")
		}
		if n := refusalRows(t, pg, board); n != 1 {
			t.Errorf("refusal rows after the entrance: %d, want 1 (the recording was refused the board)", n)
		}
	})

	// A recording that starts with no board on the stage gets a token. The board put up while it runs is asked again.
	act(callControlBusiness.Action{Action: callControlBusiness.ActStopBoard})
	endRecording(t, lk, egress, info.EgressId)
	settle(t)
	again := startRecordingOf(t, egress, room, people["Asha"])
	if again.EgressId == info.EgressId {
		t.Fatal("no second recording started")
	}
	token, lkToken, identity := enters(t, again)
	join(t, lk, lkToken)
	eventually(t, "the recorder in the room", func() bool {
		h, _ := livekitInit.LiveKitService.RoomHasParticipant(ctx, room, identity)
		return h
	})

	t.Run("a labelled board put on the stage later is refused, and marked", func(t *testing.T) {
		act(callControlBusiness.Action{Action: callControlBusiness.ActPresentBoard, Board: board})
		if _, kept := stageBoard(t, ctx, room); !kept {
			t.Error("the labelled board back on the stage is not marked kept from recordings")
		}
		if code, _ := boardAnswer(t, token, board); code != http.StatusUnauthorized {
			t.Errorf("the recorder on the labelled board: %d, want 401", code)
		}
		if _, err := guestBusiness.GuestCallBoardOf(ctx, token); !errors.Is(err, guestBusiness.ErrInvalidGrant) {
			t.Errorf("its pictures: %v, want ErrInvalidGrant", err)
		}
		// The entrance's refusal and these two uses: a row each, none for the stage's writes.
		if n := refusalRows(t, pg, board); n != 3 {
			t.Errorf("refusal rows: %d, want 3", n)
		}
	})

	t.Run("an unlabelled board opens, and is refused once it is labelled while it is up", func(t *testing.T) {
		act(callControlBusiness.Action{Action: callControlBusiness.ActNewBoard})
		fresh, kept := stageBoard(t, ctx, room)
		if fresh == board || kept {
			t.Fatalf("the new board %s on the stage is marked kept %v, want an unmarked new board", fresh, kept)
		}
		if code, edit := boardAnswer(t, token, fresh); code != http.StatusOK || edit {
			t.Fatalf("the recorder on the unlabelled board: %d, draws %v; want 200 read-only", code, edit)
		}
		if _, err := labelBusiness.Put(ctx, asha, "board", fresh, &drafts.ID); err != nil {
			t.Fatal(err)
		}
		if code, _ := boardAnswer(t, token, fresh); code != http.StatusUnauthorized {
			t.Errorf("the recorder on the board labelled while it is up: %d, want 401", code)
		}
		// The stage's next write marks it.
		act(callControlBusiness.Action{Action: callControlBusiness.ActBoardDraw, Draw: callStateBusiness.DrawPresenter})
		if _, kept := stageBoard(t, ctx, room); !kept {
			t.Error("the board labelled while it is up is not marked at the stage's next write")
		}
		if n := refusalRows(t, pg, fresh); n != 1 {
			t.Errorf("refusal rows for the board labelled while it is up: %d, want 1 (its one refused use)", n)
		}
	})
}
