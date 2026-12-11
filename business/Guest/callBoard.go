package business

// A call's guest on the board on the call's stage (calls package B). Their
// call token, which proves they are in the call, buys a collab token for that
// one board (IssueCallBoardToken). The collaboration service asks again on
// every connect (AuthorizeGuestCallBoard): the board must still be on the
// stage of that call and they must still be in it, as the one board grant
// (business/CallState BoardGrant) says, and they draw only under the
// presenter's "Guests can draw" (BoardAccess). The token is never a share
// link's: neither path opens the other's. A board whose label keeps guest
// links off it is never theirs to open (BoardMeetsGuests).
//
// The call's recorder opens the same board the same way, with a board token
// of its own (business/LiveKit's recorder board token, minted only for the
// recorder entering the recording stage): read-only, whatever the call lets
// guests do, and only the board on the stage of the call it names while that
// call, a recording of it and the recorder are there, and never a board whose
// label keeps it out of recordings (recorderCallBoard). It is no guest's:
// neither path opens the other's.

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	liveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	"github.com/akashc777/OneCamp/helpers"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	"github.com/golang-jwt/jwt/v5"
)

// ErrNotCallToken is a token that names no call: a share link's (the raw
// token on its pictures' path, or its collab token), for the link path.
var ErrNotCallToken = errors.New("not a call's board token")

// callBoardClaims is the verified payload of a call's board token.
type callBoardClaims struct {
	// Identity is the guest's call identity, "guest-<grant id>-<random>".
	Identity string
	// Call is the call's session id.
	Call  string
	Board string
	Name  string
}

// IssueCallBoardToken mints the collab token a call's guest (identity, named
// name in the call) opens board with while it is on the stage of the call
// sessionID. The caller has checked they are in the call now.
func IssueCallBoardToken(ctx context.Context, identity, name, sessionID, board string) (string, error) {
	if grantOfGuest(identity) == "" || sessionID == "" || board == "" {
		return "", ErrInvalidGrant
	}
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return "", errors.New("server auth not configured")
	}
	shown := sanitizeGuestName(NameInCall(name))
	if shown == "" {
		shown = "Guest"
	}
	now := time.Now()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":   identity,
		"name":  callNamePrefix + shown,
		"guest": true,
		"call":  sessionID,
		"rt":    guestModel.ResourceBoard,
		"rid":   board,
		"iat":   now.Unix(),
		"exp":   now.Add(guestCollabTokenTTL).Unix(),
	}).SignedString([]byte(secret))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Guest/IssueCallBoardToken sign err: %+v", err)
		return "", err
	}
	return signed, nil
}

// AuthorizeGuestCallBoard answers whether a call's guest draws on board, or
// ErrInvalidGrant when the call doesn't let them open it now, ErrNotFound for
// a deleted board, and ErrNotCallToken for a token that isn't a call's. The
// call's recorder reads the board on its call's stage and never draws.
func AuthorizeGuestCallBoard(ctx context.Context, bearerToken, board string) (bool, error) {
	if liveKitBusiness.IsRecorderBoardToken(bearerToken) {
		on, err := recorderCallBoard(ctx, bearerToken)
		if err != nil {
			return false, err
		}
		if on != strings.TrimSpace(board) {
			return false, ErrInvalidGrant
		}
		return false, nil
	}
	c, edit, err := openCallBoard(ctx, bearerToken)
	if err != nil {
		return false, err
	}
	if c.Board != strings.TrimSpace(board) {
		return false, ErrInvalidGrant
	}
	return edit, nil
}

// GuestCallBoardOf answers the board a call's board token opens now (for its
// pictures), with AuthorizeGuestCallBoard's refusals: a guest's, or the
// call's recorder's.
func GuestCallBoardOf(ctx context.Context, token string) (string, error) {
	if liveKitBusiness.IsRecorderBoardToken(token) {
		return recorderCallBoard(ctx, token)
	}
	c, _, err := openCallBoard(ctx, token)
	if err != nil {
		return "", err
	}
	return c.Board, nil
}

// Seams for tests: the board a recorder's board token opens now, whether a
// board is still there, and whether a recording may draw it (its label).
var (
	recorderBoard    = liveKitBusiness.RecorderBoard
	boardLive        = boardBusiness.Live
	recordingMayDraw = liveKitBusiness.RecordingMayDraw
)

// recorderCallBoard answers the board the call's recorder holding token reads
// now (liveKitBusiness.RecorderBoard: the board on its call's stage while the
// call goes on, a recording of it runs and the recorder is in its room), with
// this file's refusals: ErrInvalidGrant for a token that opens nothing now,
// or for a board whose label keeps it out of recordings
// (liveKitBusiness.RecordingMayDraw, asked on every use: the token outlives
// the board that was up when it was minted, and a label may go on while a
// board is up), ErrNotFound for a deleted board. A label that can't be read
// is its error (asked again), never an open.
func recorderCallBoard(ctx context.Context, token string) (string, error) {
	board, err := recorderBoard(ctx, token)
	if errors.Is(err, liveKitBusiness.ErrRecorderBoard) {
		return "", ErrInvalidGrant
	}
	if err != nil {
		return "", err
	}
	live, err := boardLive(ctx, board)
	if err != nil {
		return "", err
	}
	if !live {
		return "", ErrNotFound
	}
	if err := recordingMayDraw(ctx, board); err != nil {
		var refused *helpers.Refusal
		if errors.As(err, &refused) {
			return "", ErrInvalidGrant
		}
		return "", err
	}
	return board, nil
}

// BoardMeetsGuests is whether the guests a meeting lets in may see board on
// its stage, as its label lets a guest link's holder see it
// (labelBusiness.MayLeave, GuestView): nil when they may, else the label's
// refusal.
func BoardMeetsGuests(ctx context.Context, board string) error {
	return labelBusiness.MayLeave(ctx, labelBusiness.Who{}, guestModel.ResourceBoard, board, labelBusiness.GuestView)
}

// openCallBoard verifies a call's board token and asks the call, now, whether
// its guest may open the board it names, and draw on it. A board its label
// keeps from guests is ErrInvalidGrant, as one off the stage is.
func openCallBoard(ctx context.Context, token string) (*callBoardClaims, bool, error) {
	c, err := parseCallBoardClaims(strings.TrimSpace(token), os.Getenv("JWT_SECRET"))
	if err != nil {
		return nil, false, err
	}
	live, err := boardBusiness.Live(ctx, c.Board)
	if err != nil {
		return nil, false, err
	}
	if !live {
		return nil, false, ErrNotFound
	}
	if err := BoardMeetsGuests(ctx, c.Board); err != nil {
		var refused *helpers.Refusal
		if errors.As(err, &refused) {
			return nil, false, ErrInvalidGrant
		}
		return nil, false, err
	}
	grant, err := callStateBusiness.BoardGrant(ctx, c.Board, c.Identity)
	if err != nil {
		return nil, false, err
	}
	edit, err := callBoardEdit(c, c.Board, grant)
	return c, edit, err
}

// callBoardEdit is whether the guest c draws on board, given what a call they
// are in now grants them on it (nil for nothing): the grant must be theirs, as
// a guest, from the call and for the board their token names. Pure.
func callBoardEdit(c *callBoardClaims, board string, grant *callStateBusiness.Grant) (bool, error) {
	if grant == nil || !grant.Guest || grant.Identity != c.Identity || grant.SessionID != c.Call ||
		grant.Board.UUID != board || c.Board != board {
		return false, ErrInvalidGrant
	}
	_, edit := callStateBusiness.BoardAccess(false, false, grant, false)
	return edit, nil
}

// parseCallBoardClaims verifies a call's board token. A token that names no
// call is a share link's (ErrNotCallToken), read before the signature: that
// only picks the path, the link's path judges it, and a link never needs this
// server's secret. A token that names one is the call's alone to refuse.
func parseCallBoardClaims(tokenString, secret string) (*callBoardClaims, error) {
	named := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(tokenString, named); err != nil {
		return nil, ErrNotCallToken
	}
	if call, _ := named["call"].(string); call == "" {
		return nil, ErrNotCallToken
	}
	if secret == "" {
		return nil, errors.New("server auth not configured")
	}
	claims, err := verifiedGuestClaims(tokenString, secret)
	if err != nil {
		return nil, err
	}
	call, _ := claims["call"].(string)
	sub, _ := claims["sub"].(string)
	rt, _ := claims["rt"].(string)
	rid, _ := claims["rid"].(string)
	name, _ := claims["name"].(string)
	if _, link := claims["gid"]; link || grantOfGuest(sub) == "" || rt != guestModel.ResourceBoard || rid == "" {
		return nil, ErrInvalidGrant
	}
	return &callBoardClaims{Identity: sub, Call: call, Board: rid, Name: name}, nil
}
