package business

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/akashc777/OneCamp/business/Access/level"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	auditModels "github.com/akashc777/OneCamp/models/postgres/AdminAudit"
)

// EndRefusal is the one rule a person's "Access ends" answers to on a board:
// the end is a moment still to come, and a co-owner's end is the owner's
// alone to set, as making and taking co-owners is. byOwner is whether the
// board's owner sets it, ofCoOwner whether the person is a co-owner. Pure.
func EndRefusal(byOwner, ofCoOwner bool, until, now time.Time) error {
	if ofCoOwner && !byOwner {
		return ErrCoOwnersOwnerOnly
	}
	if !until.After(now) {
		return ErrEndPassed
	}
	return nil
}

// ErrEndPassed is an "Access ends" moment that isn't still to come: 400.
var ErrEndPassed = &helpers.Refusal{Code: "end_passed", Status: http.StatusBadRequest,
	Msg: "Pick a moment still to come for their access to end."}

// ErrEndNotOnBoard is an end for someone the change leaves without a role on
// the board: 400.
var ErrEndNotOnBoard = &helpers.Refusal{Code: "end_not_on_board", Status: http.StatusBadRequest,
	Msg: "Only someone with a role on the board can have their access end."}

// ErrGuestRole is a role a guest invited to a board doesn't take: 400.
var ErrGuestRole = &helpers.Refusal{Code: "guest_role", Status: http.StatusBadRequest,
	Msg: "A guest can view, comment or edit."}

// InviteRoleRefusal is the HTTP status an invite's asked role is refused
// with, 0 when it may be given: someone at edit or more invites a guest to
// view, comment or edit at most at their own level; an editor asking
// co-owner is above their level (403); anyone else asking co-owner, or any
// other role, is told a guest takes no such role (400); below edit, 403.
// The level rule is the one every invite answers to (level.InviteRefusal).
// Pure.
func InviteRoleRefusal(inviter level.Level, asked string) int {
	if !level.MayInvite(inviter) {
		return http.StatusForbidden
	}
	var given level.Level
	switch asked {
	case "view", "comment", "edit":
		given, _ = level.Named(asked)
	case "co-owner":
		given = level.Full
	default:
		return http.StatusBadRequest
	}
	switch level.InviteRefusal(inviter, true, []level.Level{given}) {
	case level.InviteAllowed:
	case level.InviteForbidden, level.InviteAboveYourLevel:
		return http.StatusForbidden
	default:
		return http.StatusBadRequest
	}
	if given == level.Full {
		// Within the inviter's level, but a guest is never a co-owner.
		return http.StatusBadRequest
	}
	return 0
}

// GuestInviteRefusal is why userUUID may not invite a guest to board as role,
// nil when they may: whoever may share it (MayShare: its owner and co-owners,
// its editors while the switch is on) invites at most at their own level
// (InviteRoleRefusal: a co-owner's Full, an editor's Edit). Pure.
func GuestInviteRefusal(board *dgraphStruct.DgraphBoard, userUUID, role string) error {
	if !MayShare(board, userUUID) {
		if CanEdit(board, userUUID) {
			return ErrEditorsMayNotShare
		}
		return ErrNotManager
	}
	inviter := level.Edit
	if CanManage(board, userUUID) {
		inviter = level.Full
	}
	switch InviteRoleRefusal(inviter, role) {
	case 0:
		return nil
	case http.StatusForbidden:
		return ErrAboveYourLevel
	}
	return ErrGuestRole
}

// linkHistoryShown is how many rows of a board's link history are answered.
const linkHistoryShown = 100

// LinkEvent is one row of a board's link history as its owner and co-owners
// read it: what happened, who did it (a member's address; a guest's use
// names the guest in its details), when, and the row's details (which link or
// invite, by grant_id, and what the row says of it).
type LinkEvent struct {
	Action    string          `json:"action"`
	Summary   string          `json:"summary"`
	ActorKind string          `json:"actor_kind,omitempty"`
	Actor     string          `json:"actor,omitempty"`
	At        time.Time       `json:"at"`
	Details   json.RawMessage `json:"details,omitempty"`
}

// LinkHistory is the board's link history (claude-boards-08 + miro-33): its
// links' and invites' rows in the admin audit log, made, changed, used and
// turned off, newest first, at most linkHistoryShown, for its owner and
// co-owners (CanManage). The board is read as ReadableBoard reads it:
// ErrBoardNotFound (a helpers.NotFound) to someone who can't read it, the
// graph's own error when it fails; ErrNotManager to anyone else.
func LinkHistory(ctx context.Context, boardUUID, userUID, userUUID string) ([]LinkEvent, error) {
	board, err := ReadableBoard(ctx, boardUUID, userUID, userUUID)
	if err != nil {
		return nil, err
	}
	if !CanManage(board, userUUID) {
		return nil, ErrNotManager
	}
	rows, err := auditModels.ListBoardLinkEvents(ctx, boardUUID, linkHistoryShown)
	if err != nil {
		return nil, err
	}
	out := make([]LinkEvent, 0, len(rows))
	for _, r := range rows {
		if r == nil {
			continue
		}
		e := LinkEvent{Action: r.Action, Summary: r.Summary, ActorKind: r.ActorKind, Actor: r.ActorEmail, At: r.CreatedAt}
		if r.Metadata != nil {
			e.Details = json.RawMessage(*r.Metadata)
		}
		out = append(out, e)
	}
	return out, nil
}
