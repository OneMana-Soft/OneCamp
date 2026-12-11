package business

// The recorder's board token (UXA6-2, item 26a): how a recording keeps the
// board on the call's stage, drawn as everyone in the call sees it. The
// recorder's page has no OneCamp session, so the board's canvas, which reads
// the collaboration service, its pictures and its polls, opens with this.
//
// Permission (a rights surface):
//   - Minted only here, by the recording stage's entrance (RecorderEntrance),
//     for the recorder holding the ticket of the recording it is starting,
//     once that ticket is claimed; it goes only into the address's fragment
//     the entrance sends that recorder on with, beside its LiveKit token. No
//     route answers one to anyone else: not a member's session, a guest's
//     call token, an API or MCP token, nor the recorder's LiveKit token.
//   - It names one call (the one going on in the ticket's room when the
//     recorder came in), that room, and the recorder's own LiveKit identity.
//   - It reads, never writes: the collaboration service is answered canEdit
//     false for it (guestBusiness.AuthorizeGuestCallBoard), and the board's
//     pictures and polls are reads.
//   - It opens only the board on that call's stage, and only while the call
//     goes on in its room, a recording of it runs, and its own recorder is in
//     the room as LiveKit, which has the last word, sees it (RecorderBoard):
//     asked on every connect and again while the socket is open (the
//     collaboration service asks every 15 s), so once the call ends, the
//     recording stops or the recorder leaves, it opens nothing. Another
//     board, another call's, or a new call in the same room is refused.
//   - It is signed under the server's secret as the guests' collab tokens
//     are, and carries their marker (guest), so the collaboration service
//     takes it to the guests' authoriser, read-only; its own marker (rec)
//     picks the recorder's path there. A guest's or a share link's token
//     never takes that path, and it never takes theirs (it names no guest
//     and no link).
//   - A recording is an export of the call, so a board whose label keeps its
//     exports in (labelBusiness.RuleNoExport) never enters one
//     (RecordingMayDraw; a label that can't be read keeps it out too): the
//     entrance mints no board token while one is on the stage, so the page
//     draws the people; every use asks again (guestBusiness's
//     recorderCallBoard), so one put on the stage later, or labelled while it
//     is up, is refused; and the stage's metadata marks such a board
//     (KeptFromRecordings, business/CallControl), so the page draws the
//     people for it rather than a frame its token can't fill. Each refusal is
//     a row in the log, as every label's is; the mark, written with the stage
//     and refusing no one, writes none, and the page asks nothing for a board
//     it marks, nor again once a board is refused, so a refused board is a
//     row or a few (the collaboration client's own retries), never a stream.
//   - RecorderBoardTokenTTL is a backstop, not its bound: the collaboration
//     service asks again with the token a socket opened with, and the
//     recorder holds no credential to fetch another, so a token that ran out
//     before the recording ended would take the board off it. Its bound is
//     the call, the recording and the recorder, above.
//   - The agent inventory lists agents and API tokens (api_tokens). This is
//     neither: like the recorder's LiveKit token, it is the recording's own
//     stateless credential, bound to no agent, so BoundAgent has nothing to
//     check, and no API token's member rights (helpers.ActsThroughToken)
//     reach anything it opens.

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	callStateModel "github.com/akashc777/OneCamp/models/postgres/CallState"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// RecorderBoardTokenTTL is the most a recorder's board token is ever good
// for, whatever the call: a working day. Its bound is the call, the
// recording and the recorder (RecorderBoard).
const RecorderBoardTokenTTL = 12 * time.Hour

// recorderName is what the collaboration service calls the recorder: it
// draws nothing, so no one on the board ever sees it.
const recorderName = "Recording"

// ErrRecorderBoard is a recorder's board token that opens nothing now: forged,
// run out, not a recorder's, or for a call that ended, a recording that
// stopped, a recorder that left, or a stage with no board. It says nothing of
// which.
var ErrRecorderBoard = errors.New("not a board a recording may draw now")

// Seams for tests: the call's stage while it is recorded (Call State),
// whether LiveKit sees the recorder in the room, the call going on in a room,
// and whether a recording may draw a board (its label).
var (
	recorderStage = callStateModel.RecorderStage
	recorderHere  = func(ctx context.Context, room, identity string) (bool, error) {
		return livekitInit.LiveKitService.RoomHasParticipant(ctx, room, identity)
	}
	openSessionOf    = callStateModel.OpenSessionOf
	recordingMayDraw = RecordingMayDraw
)

// boardKind is the kind a board's label is read under (business/Board
// KindBoard, which imports this package).
const boardKind = "board"

// RecordingMayDraw is whether a call's recording may draw board: nil when its
// label lets it leave in an export, which a recording is (a file of the call,
// downloaded and shared where the workspace's rules don't reach); else the
// label's refusal (helpers.Refusal, a row in the log), or the error of a
// label that can't be read. Either keeps the board out of the recording.
func RecordingMayDraw(ctx context.Context, board string) error {
	return labelBusiness.Allows(ctx, boardKind, board, labelBusiness.RuleNoExport)
}

// KeptFromRecordings is whether a call's recording leaves board out, as
// RecordingMayDraw answers, with no row in the log: the stage's mark,
// written whenever the board on it changes, which is no attempt to record
// it. A label that can't be read keeps it out.
func KeptFromRecordings(ctx context.Context, board string) bool {
	kept, err := labelBusiness.Forbids(ctx, boardKind, board, labelBusiness.RuleNoExport)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/LiveKit could not read board %s's label, so the call's recordings leave it out: %v", board, err)
	}
	return kept
}

// recorderBoardClaims is the verified payload of a recorder's board token.
type recorderBoardClaims struct {
	// Identity is the recorder's LiveKit identity (RecorderToken's).
	Identity string
	Call     uuid.UUID
	Room     string
}

// recorderBoardToken mints the board token of the recorder identity, in room,
// recording the call session: signed under the server's secret, for
// RecorderBoardTokenTTL from now at most. RecorderEntrance alone calls it.
func recorderBoardToken(identity, room string, session uuid.UUID, now time.Time) (string, error) {
	if !strings.HasPrefix(identity, livekitInit.RecorderIdentityPrefix) || room == "" || session == uuid.Nil {
		return "", ErrRecorderBoard
	}
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return "", errors.New("server auth not configured")
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":   identity,
		"name":  recorderName,
		"guest": true,
		"rec":   true,
		"call":  session.String(),
		"room":  room,
		"iat":   now.Unix(),
		"exp":   now.Add(RecorderBoardTokenTTL).Unix(),
	}).SignedString([]byte(secret))
}

// IsRecorderBoardToken is whether token says it is a recorder's board token,
// read before its signature: that only picks the path, and RecorderBoard
// judges it. Pure.
func IsRecorderBoardToken(token string) bool {
	named := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(strings.TrimSpace(token), named); err != nil {
		return false
	}
	rec, _ := named["rec"].(bool)
	return rec
}

// parseRecorderBoardClaims verifies a recorder's board token under secret:
// signed with it (HMAC alone), unexpired, a guest's marker and the
// recorder's, a recorder's identity, a call and a room, and no share link's
// grant or board of its own. Pure.
func parseRecorderBoardClaims(token, secret string) (*recorderBoardClaims, error) {
	if secret == "" {
		return nil, errors.New("server auth not configured")
	}
	parsed, err := jwt.Parse(strings.TrimSpace(token), func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(secret), nil
	}, jwt.WithExpirationRequired())
	if err != nil || !parsed.Valid {
		return nil, ErrRecorderBoard
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok {
		return nil, ErrRecorderBoard
	}
	guest, _ := claims["guest"].(bool)
	rec, _ := claims["rec"].(bool)
	sub, _ := claims["sub"].(string)
	room, _ := claims["room"].(string)
	callText, _ := claims["call"].(string)
	call, err := uuid.Parse(callText)
	_, link := claims["gid"]
	_, board := claims["rid"]
	if !guest || !rec || err != nil || call == uuid.Nil || room == "" || link || board ||
		!strings.HasPrefix(sub, livekitInit.RecorderIdentityPrefix) {
		return nil, ErrRecorderBoard
	}
	return &recorderBoardClaims{Identity: sub, Call: call, Room: room}, nil
}

// RecorderBoard answers the board the recorder holding token may draw now,
// read-only: the board on the stage of the call it names, while that call
// goes on in its room, a recording of it runs, and LiveKit sees the recorder
// in the room. ErrRecorderBoard for anything else, saying nothing of why; an
// error of Call State's or LiveKit's when either can't be asked.
func RecorderBoard(ctx context.Context, token string) (string, error) {
	c, err := parseRecorderBoardClaims(token, os.Getenv("JWT_SECRET"))
	if err != nil {
		return "", ErrRecorderBoard
	}
	board, live, err := recorderStage(ctx, c.Call, c.Room)
	if err != nil {
		return "", err
	}
	if !live || board == uuid.Nil {
		return "", ErrRecorderBoard
	}
	here, err := recorderHere(ctx, c.Room, c.Identity)
	if err != nil {
		return "", err
	}
	if !here {
		return "", ErrRecorderBoard
	}
	return board.String(), nil
}

// recorderBoardFor is the board token of the recorder identity, entering the
// stage of the call going on in room: "" when there is none, it can't be
// minted, or the board on the stage now is one the recording may not draw
// (RecordingMayDraw), and the recording draws the people without the board,
// as before.
func recorderBoardFor(ctx context.Context, room, identity string) string {
	s, err := openSessionOf(ctx, room)
	if err != nil || s == nil {
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/RecorderEntrance could not read the call in %s, so its recording draws no board: %v", room, err)
		}
		return ""
	}
	if s.BoardUUID != nil {
		if err := recordingMayDraw(ctx, s.BoardUUID.String()); err != nil {
			var refused *helpers.Refusal
			if !errors.As(err, &refused) {
				helpers.LogErrorWithContext(ctx, "business/RecorderEntrance could not read the label of the board on %s's stage, so its recording draws no board: %v", room, err)
			}
			return ""
		}
	}
	token, err := recorderBoardToken(identity, room, s.ID, time.Now())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RecorderEntrance could not mint the recorder's board token for %s, so its recording draws no board: %v", room, err)
		return ""
	}
	return token
}
