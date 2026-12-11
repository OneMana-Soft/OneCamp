package controllers

// A guest invited to one board by address (claude-boards-08 + miro-33). Who
// may invite, at which role, for how long and to which address is in
// business/Board/guestInvite.go and business/Guest/invite.go.

import (
	"encoding/json"
	"errors"
	"net/http"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

// Seam for tests: the board as the person may read it.
var readableBoard = boardBusiness.ReadableBoard

// InviteBoardGuest POST /board/inviteGuest {board_uuid, email, role, days,
// never_expires, password}: whoever may share the board (its owner and
// co-owners, its editors while "Editors can share" is on) invites a guest by
// address to view, comment or edit it, at most at their own level, for 7, 14
// (the default), 30 or 90 days, under the workspace's guest policy and link
// cap. The guest is a grant, never a user: its token opens that board alone
// and goes only into the mail. Someone who can't read the board 404, and a
// board read that fails 503 (boardBusiness.ReadableBoard); a member's
// address (live or deactivated: guestBusiness's addressRefusal asks the one
// member check), or one with a live invite here, 409; a mail the mailer refuses
// revokes the invite, 503; the demo mails no one.
func InviteBoardGuest(w http.ResponseWriter, r *http.Request) {
	userInfo, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	var body struct {
		BoardUUID    string `json:"board_uuid"`
		Email        string `json:"email"`
		Role         string `json:"role"`
		Days         int    `json:"days"`
		NeverExpires bool   `json:"never_expires"`
		Password     string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Invalid request body"})
		return
	}
	if !settingsBusiness.GuestAccessEnabled() {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Guest access is disabled for this workspace."})
		return
	}
	ctx := r.Context()
	b, err := readableBoard(ctx, body.BoardUUID, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/Guest/InviteBoardGuest")
		return
	}
	invited, err := guestBusiness.InviteToBoard(ctx, guestBusiness.BoardInvite{
		Board: b, ByID: userInfo.UserPostgresInfo.Id, ByUUID: userInfo.UserDgraphInfo.Uuid,
		ByName: userBusiness.NameOnRecord(userInfo.UserDgraphInfo), ByEmail: userInfo.UserPostgresInfo.EmailID,
		Email: body.Email, Role: body.Role, Days: body.Days, Never: body.NeverExpires, Password: body.Password,
	})
	if err != nil {
		writeInviteRefusal(w, r, err)
		return
	}
	grant := invited.Grant
	auditBusiness.Record(r, "guest.link.create", auditBusiness.CategorySecurity, "Invited a guest to a board",
		map[string]interface{}{"resource_type": grant.ResourceType, "resource_id": grant.ResourceID, "grant_id": grant.GrantID.String(),
			"capability": grant.Capability, "password": body.Password != "", "expires_at": grant.ExpiresAt,
			"invite": true, "invitee_email": invited.Email})
	recordItemLinkRow(r, linkInvited, grant.ResourceType, grant.ResourceID, grant.GrantID, &invited.Email)

	msg := "Invited " + invited.Email + "."
	if !invited.Mailed {
		msg = "Invited " + invited.Email + ". The invite was not sent on the demo, which mails no one."
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": msg, "data": map[string]interface{}{
		"grant_id":      grant.GrantID.String(),
		"invitee_email": invited.Email,
		"capability":    grant.Capability,
		"expires_at":    grant.ExpiresAt,
		"mailed":        invited.Mailed,
	}})
}

// writeInviteRefusal answers an invite InviteToBoard refused.
func writeInviteRefusal(w http.ResponseWriter, r *http.Request, err error) {
	var refusal boardBusiness.Refusal
	var invalid *guestBusiness.PublishInvalid
	var unsent *guestBusiness.InviteUnsent
	switch {
	case errors.As(err, &refusal):
		helpers.WriteForbidden(w, refusal.Error())
	case errors.As(err, &invalid):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": invalid.Reason})
	case errors.Is(err, guestBusiness.ErrGuestDisabled):
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Guest access is disabled for this workspace."})
	case errors.Is(err, guestBusiness.ErrInviteMember):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": "That address is a member's: add them to the board as a person."})
	case errors.Is(err, guestBusiness.ErrInviteDeactivated):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": "That address is a deactivated member's: an admin can reactivate them under Users."})
	case errors.Is(err, guestBusiness.ErrInviteLive):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": "That address already has a live invite to this board."})
	case errors.As(err, &unsent):
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "The invite couldn't be sent, so it was turned off: " + unsent.Reason + "."})
	case helpers.WriteRefusal(w, err):
		// The role a guest doesn't take, or a sensitivity label with
		// no_guest_links (business/Label), in its words, as a link gets.
	default:
		helpers.LogErrorWithContext(r.Context(), "controllers/Guest/InviteBoardGuest err: %+v", err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Couldn't invite the guest. Try again."})
	}
}

// boardSharer is whether the caller manages a board's links and invites (its
// owner and co-owners) or, false, may share it and so manage the invites they
// made (its editors while the switch is on); it answers and reports !ok to
// anyone else: 404 to someone who can't read it, 403 to someone who can, and
// 503 when the board read fails (boardBusiness.ReadableBoard).
func boardSharer(w http.ResponseWriter, r *http.Request, userInfo userModels.UserInfo, boardID string) (manages, ok bool) {
	me := userInfo.UserDgraphInfo.Uuid
	b, err := readableBoard(r.Context(), boardID, userInfo.UserDgraphInfo.Uid, me)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "board", "controllers/Guest/boardSharer")
		return false, false
	}
	if !boardBusiness.MayShare(b, me) {
		helpers.WriteForbidden(w, boardBusiness.ErrNotManager.Error())
		return false, false
	}
	return boardBusiness.CanManage(b, me), true
}

// BoardGuestLinkHistory GET /board/guestLinkHistory?board_uuid= - the board's
// link history (boardBusiness.LinkHistory: its links' and invites' rows,
// made, changed, used and turned off, newest first) to its owner and
// co-owners; 403 in words to anyone else who can read it, the board's 404 to
// someone who can't.
func BoardGuestLinkHistory(w http.ResponseWriter, r *http.Request) {
	userInfo, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	boardID := r.URL.Query().Get("board_uuid")
	if !helpers.IsCanonicalUUID(boardID) {
		helpers.WriteBadRequest(w, "Send the board's id.")
		return
	}
	rows, err := boardBusiness.LinkHistory(r.Context(), boardID, userInfo.UserDgraphInfo.Uid, userInfo.UserDgraphInfo.Uuid)
	var refused boardBusiness.Refusal
	switch {
	case err == nil:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Success", "data": rows})
	case errors.Is(err, helpers.ErrNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Board not found"})
	case errors.As(err, &refused):
		helpers.WriteForbidden(w, refused.Error())
	default:
		helpers.LogErrorWithContext(r.Context(), "controllers/Guest/BoardGuestLinkHistory err: %+v", err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": "Couldn't read the board's link history. Try again."})
	}
}
