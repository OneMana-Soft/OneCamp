package business

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// The recorder's board token (UXA6-2, item 26a): read-only, one call's board,
// minted for the recorder alone, and good only while the call, its recording
// and the recorder are there. Its end to end, through the collaboration
// service's authoriser and a real LiveKit, is
// tests/integration/calls_recorder_board_test.go.

const recorderBoardSecret = "test-secret-recorder-board"

const ourRecorder = livekitInit.RecorderIdentityPrefix + "a1b2c3d4e5f6"

// signed is claims signed with secret, as anyone holding it could.
func signed(t *testing.T, claims jwt.MapClaims, secret string) string {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// recorderClaims is what recorderBoardToken signs for ourRecorder in room-1 recording call.
func recorderClaims(call uuid.UUID) jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{"sub": ourRecorder, "name": "Recording", "guest": true, "rec": true, "call": call.String(), "room": "room-1",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
}

func TestARecorderBoardTokenNamesItsRecorderItsCallAndItsRoomAndNothingElse(t *testing.T) {
	t.Setenv("JWT_SECRET", recorderBoardSecret)
	call := uuid.New()
	now := time.Now()
	tok, err := recorderBoardToken(ourRecorder, "room-1", call, now)
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseRecorderBoardClaims(tok, recorderBoardSecret)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if c.Identity != ourRecorder || c.Call != call || c.Room != "room-1" {
		t.Fatalf("claims = %+v, want the recorder, its call and its room", c)
	}
	raw := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(tok, raw); err != nil {
		t.Fatal(err)
	}
	if exp, _ := raw.GetExpirationTime(); exp == nil || exp.After(now.Add(RecorderBoardTokenTTL)) || RecorderBoardTokenTTL > 12*time.Hour {
		t.Errorf("the token runs out at %v (TTL %v), want at most a working day from now", exp, RecorderBoardTokenTTL)
	}
	for _, none := range []string{"gid", "rid", "rt", "cap", "uid", "admin"} {
		if _, ok := raw[none]; ok {
			t.Errorf("the token carries %q: a recorder's names no share link, board, user or role", none)
		}
	}
	if !IsRecorderBoardToken(tok) {
		t.Error("IsRecorderBoardToken doesn't pick the recorder's own token")
	}
}

func TestOnlyARecordersIdentityInARoomRecordingACallIsMinted(t *testing.T) {
	t.Setenv("JWT_SECRET", recorderBoardSecret)
	call := uuid.New()
	for name, mint := range map[string]func() (string, error){
		"a member's uid": func() (string, error) { return recorderBoardToken("0x2a", "room-1", call, time.Now()) },
		"a guest":        func() (string, error) { return recorderBoardToken("guest-g1-k3x9", "room-1", call, time.Now()) },
		"no room":        func() (string, error) { return recorderBoardToken(ourRecorder, "", call, time.Now()) },
		"no call":        func() (string, error) { return recorderBoardToken(ourRecorder, "room-1", uuid.Nil, time.Now()) },
		"no server secret": func() (string, error) {
			t.Setenv("JWT_SECRET", "")
			return recorderBoardToken(ourRecorder, "room-1", call, time.Now())
		},
	} {
		if tok, err := mint(); err == nil || tok != "" {
			t.Errorf("%s: minted %d characters (%v), want nothing", name, len(tok), err)
		}
	}
}

func TestARecorderBoardTokenForgedRunOutOrNotARecordersIsRefused(t *testing.T) {
	call := uuid.New()
	with := func(change func(jwt.MapClaims)) string {
		c := recorderClaims(call)
		change(c)
		return signed(t, c, recorderBoardSecret)
	}
	none := jwt.NewWithClaims(jwt.SigningMethodNone, recorderClaims(call))
	unsigned, err := none.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{
		"another secret":    signed(t, recorderClaims(call), "someone else's secret"),
		"unsigned":          unsigned,
		"run out":           with(func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Minute).Unix() }),
		"no end":            with(func(c jwt.MapClaims) { delete(c, "exp") }),
		"no recorder mark":  with(func(c jwt.MapClaims) { delete(c, "rec") }),
		"no guest mark":     with(func(c jwt.MapClaims) { delete(c, "guest") }),
		"a guest's sub":     with(func(c jwt.MapClaims) { c["sub"] = "guest-g1-k3x9" }),
		"a member's sub":    with(func(c jwt.MapClaims) { c["sub"] = "0x2a" }),
		"no call":           with(func(c jwt.MapClaims) { delete(c, "call") }),
		"a call not a uuid": with(func(c jwt.MapClaims) { c["call"] = "room-1" }),
		"no room":           with(func(c jwt.MapClaims) { delete(c, "room") }),
		"a share link's":    with(func(c jwt.MapClaims) { c["gid"] = uuid.NewString() }),
		"a board of its own": with(func(c jwt.MapClaims) {
			c["rid"] = uuid.NewString()
		}),
		"garbage": "not-a-token",
	} {
		if c, err := parseRecorderBoardClaims(tok, recorderBoardSecret); err == nil || c != nil {
			t.Errorf("%s: parsed as %+v, want refused", name, c)
		}
	}
	if _, err := parseRecorderBoardClaims(signed(t, recorderClaims(call), recorderBoardSecret), ""); err == nil {
		t.Error("a server with no secret verified a token")
	}
}

func TestIsRecorderBoardTokenPicksOnlyTheRecordersPath(t *testing.T) {
	guest := signed(t, jwt.MapClaims{"sub": "guest-g1-k3x9", "guest": true, "call": uuid.NewString(), "rt": "board", "rid": uuid.NewString()}, recorderBoardSecret)
	link := signed(t, jwt.MapClaims{"sub": "guest-g1", "guest": true, "gid": uuid.NewString(), "rt": "board", "rid": uuid.NewString()}, recorderBoardSecret)
	for name, tok := range map[string]string{"a call's guest's": guest, "a share link's": link, "garbage": "x.y.z", "none": ""} {
		if IsRecorderBoardToken(tok) {
			t.Errorf("%s token takes the recorder's path", name)
		}
	}
}

// stage is a call's stage as Call State answers the recorder: the board on it
// (uuid.Nil none) while the call goes on in its room and a recording of it
// runs (live).
type stage struct {
	board uuid.UUID
	live  bool
	err   error
}

// asked records what RecorderBoard asked Call State and LiveKit.
type asked struct {
	call     uuid.UUID
	room     string
	identity string
}

func withRecorderSeams(t *testing.T, s stage, here bool, hereErr error) *asked {
	t.Helper()
	got := &asked{}
	oldStage, oldHere := recorderStage, recorderHere
	t.Cleanup(func() { recorderStage, recorderHere = oldStage, oldHere })
	recorderStage = func(_ context.Context, call uuid.UUID, room string) (uuid.UUID, bool, error) {
		got.call, got.room = call, room
		return s.board, s.live, s.err
	}
	recorderHere = func(_ context.Context, room, identity string) (bool, error) {
		got.identity = identity
		if room != got.room {
			t.Errorf("LiveKit was asked about room %q, the stage about %q", room, got.room)
		}
		return here, hereErr
	}
	return got
}

func TestRecorderBoardOpensOnlyTheBoardOnItsCallsStageWhileTheCallItsRecordingAndItsRecorderAreThere(t *testing.T) {
	t.Setenv("JWT_SECRET", recorderBoardSecret)
	call, board := uuid.New(), uuid.New()
	tok, err := recorderBoardToken(ourRecorder, "room-1", call, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	got := withRecorderSeams(t, stage{board: board, live: true}, true, nil)
	open, err := RecorderBoard(context.Background(), tok)
	if err != nil || open != board.String() {
		t.Fatalf("RecorderBoard = %q, %v; want the board on its call's stage", open, err)
	}
	if got.call != call || got.room != "room-1" || got.identity != ourRecorder {
		t.Errorf("asked about call %s in %q for %q: want its own call, room and recorder", got.call, got.room, got.identity)
	}

	for name, c := range map[string]struct {
		s    stage
		here bool
	}{
		"the call ended, or the recording stopped": {stage{board: board, live: false}, true},
		"no board on the stage":                    {stage{board: uuid.Nil, live: true}, true},
		"the recorder left the room":               {stage{board: board, live: true}, false},
	} {
		withRecorderSeams(t, c.s, c.here, nil)
		if open, err := RecorderBoard(context.Background(), tok); !errors.Is(err, ErrRecorderBoard) || open != "" {
			t.Errorf("%s: %q, %v; want ErrRecorderBoard", name, open, err)
		}
	}

	down := errors.New("call state is down")
	withRecorderSeams(t, stage{err: down}, true, nil)
	if _, err := RecorderBoard(context.Background(), tok); !errors.Is(err, down) {
		t.Errorf("Call State down: %v, want its error (asked again), not a refusal", err)
	}
	gone := errors.New("livekit is down")
	withRecorderSeams(t, stage{board: board, live: true}, false, gone)
	if _, err := RecorderBoard(context.Background(), tok); !errors.Is(err, gone) {
		t.Errorf("LiveKit down: %v, want its error (asked again), not a refusal", err)
	}

	withRecorderSeams(t, stage{board: board, live: true}, true, nil)
	forged := signed(t, recorderClaims(call), "someone else's secret")
	if _, err := RecorderBoard(context.Background(), forged); !errors.Is(err, ErrRecorderBoard) {
		t.Errorf("a forged token: %v, want ErrRecorderBoard", err)
	}
}

// A recording is an export of the call (CR 4990): the entrance mints no board
// token while the board on the stage is one whose label keeps its exports
// in, or whose label can't be read, so the page draws the people. With no
// board up, or one its label lets out, it mints one, the label asked of the
// board on the stage alone.
func TestTheEntranceMintsNoBoardTokenWhileTheBoardOnTheStageIsKeptFromRecordings(t *testing.T) {
	t.Setenv("JWT_SECRET", recorderBoardSecret)
	call, board := uuid.New(), uuid.New()
	var asked []string
	entering := func(on *uuid.UUID, label error) string {
		t.Helper()
		oldOpen, oldMay := openSessionOf, recordingMayDraw
		defer func() { openSessionOf, recordingMayDraw = oldOpen, oldMay }()
		asked = nil
		openSessionOf = func(_ context.Context, room string) (*callStateModel.Session, error) {
			if room != "room-1" {
				t.Errorf("the call asked of room %q, want the ticket's", room)
			}
			return &callStateModel.Session{ID: call, Room: room, BoardUUID: on}, nil
		}
		recordingMayDraw = func(_ context.Context, b string) error {
			asked = append(asked, b)
			return label
		}
		return recorderBoardFor(context.Background(), "room-1", ourRecorder)
	}

	tok := entering(nil, errors.New("never asked"))
	if c, err := parseRecorderBoardClaims(tok, recorderBoardSecret); err != nil || c.Call != call || len(asked) != 0 {
		t.Errorf("no board on the stage: token %d chars (%v), labels asked of %v; want a token for its call, no label asked", len(tok), err, asked)
	}
	if tok := entering(&board, nil); tok == "" || !slices.Equal(asked, []string{board.String()}) {
		t.Errorf("a board its label lets out: token %d chars, labels asked of %v; want a token, the label asked of that board", len(tok), asked)
	}
	refused := &helpers.Refusal{Code: "label_forbids", Msg: "This board is labelled Drafts: it can't be exported."}
	if tok := entering(&board, refused); tok != "" {
		t.Errorf("a board its label keeps from exports: a token of %d chars, want none", len(tok))
	}
	if tok := entering(&board, errors.New("labels can't be read")); tok != "" {
		t.Errorf("a board whose label can't be read: a token of %d chars, want none", len(tok))
	}
}

// Minted for the recorder alone: recorderBoardToken is unexported, so only
// this package can call it, and here only recorderBoardFor does, which only
// the recording stage's entrance calls, once its ticket is claimed. A second
// caller would be a second way to get one: it fails here first.
func TestTheRecordersBoardTokenIsMintedAtTheStagesEntranceAlone(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, fn := range []string{"recorderBoardToken", "recorderBoardFor"} {
			for range regexp.MustCompile(`[^\w.]`+fn+`\(`).FindAllIndex(src, -1) {
				calls[fn] = append(calls[fn], f)
			}
		}
	}
	// Each is named once where it is declared ("func name(") and once where it is called.
	if got := calls["recorderBoardToken"]; len(got) != 2 || got[0] != "recorderBoard.go" || got[1] != "recorderBoard.go" {
		t.Errorf("recorderBoardToken is named in %v: want its declaration and recorderBoardFor's call alone", got)
	}
	if got := calls["recorderBoardFor"]; len(got) != 2 || !slices.Contains(got, "recordingStageEntrance.go") {
		t.Errorf("recorderBoardFor is named in %v: want its declaration and RecorderEntrance's call alone", got)
	}
}
