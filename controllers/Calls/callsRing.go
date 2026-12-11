package controllers

// POST /calls/{session_id}/ring (router/callsSessions.go): someone in a DM's
// or group's call rings its people again (slack-06 H2), from the call's
// "Ring again"; someone in a channel's call rings whom they invite, body
// {"people": [user uuid, ...]} (V-1436: the one door that names people for
// a channel's huddle). Call State decides who may; business/Chat rings
// whoever isn't in the call (of a channel's, its members among people), a
// decliner too, and tells the asker whom.
//   - 200 {session, rung}: rung (0 when everyone is in already, or nobody
//     named is a member).
//   - 400: a channel's call with no people or more than InviteMax; people
//     for a DM's or group's call, which rings its people.
//   - 404: no such call going on, not a DM's, group's or channel's, or one
//     in a conversation the asker isn't in (the words GetCall answers).
//   - 409 not_in_call: the asker isn't in the call.
//   - 429 still_ringing: its last ring still rings; 429 ring_limit: it was
//     rung again RingAgainMax times.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	callStateBusiness "github.com/akashc777/OneCamp/business/CallState"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/go-chi/chi/v5"
)

// RingCall POST /calls/{session_id}/ring — someone in a DM's or group's call
// rings its people again; someone in a channel's call rings whom they invite.
func RingCall(w http.ResponseWriter, r *http.Request) {
	userInfo, ok := signedIn(w, r)
	if !ok {
		return
	}
	s, err := callStateBusiness.MayRingAgain(r.Context(), &userInfo, chi.URLParam(r, "session_id"))
	switch {
	case errors.Is(err, callStateBusiness.ErrNothingToDecline):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "There's no call here you can see."})
		return
	case errors.Is(err, callStateBusiness.ErrRingNotInCall):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"code": "not_in_call", "msg": "Join the call to ring its people."})
		return
	case err != nil:
		helpers.LogErrorWithContext(r.Context(), "controllers/Calls/RingCall failed: %+v", err)
		helpers.WriteRetryLater(w, "The server couldn't answer just now.")
		return
	}
	var ask struct {
		People []string `json:"people"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<14)).Decode(&ask); err != nil && !errors.Is(err, io.EOF) {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a list of people."})
		return
	}
	if msg := ringRefusal(s.Resource.Kind == "channel", len(ask.People)); msg != "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": msg})
		return
	}
	in := make([]string, 0, len(s.People))
	for _, p := range s.InCall() {
		if p.UserUUID != "" {
			in = append(in, p.UserUUID)
		}
	}
	call := chatBusiness.RingingCall{Session: s.ID, Kind: s.Resource.Kind, Resource: s.Resource.ID, StartedBy: s.StartedBy, StartedAt: s.StartedAt,
		InCall: in, Invited: ask.People}
	n, err := chatBusiness.RingAgain(r.Context(), call, userInfo.UserPostgresInfo.Id.String(), time.Now())
	switch {
	case errors.Is(err, chatBusiness.ErrStillRinging):
		helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"code": "still_ringing", "msg": "It's still ringing."})
		return
	case errors.Is(err, chatBusiness.ErrRingLimit):
		helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"code": "ring_limit", "msg": "You've rung them again as often as a call can."})
		return
	case err != nil:
		helpers.LogErrorWithContext(r.Context(), "controllers/Calls/RingCall failed: %+v", err)
		helpers.WriteRetryLater(w, "The server couldn't answer just now.")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]any{"session": s.ID, "rung": n}})
}

// ringRefusal is why the ring door refuses an ask naming people people (in
// user words), or "" when it may ring: a channel's call rings whom it names,
// one to InviteMax at a time; a DM's or group's rings its own people and
// names nobody. Pure.
func ringRefusal(channel bool, people int) string {
	switch {
	case channel && people == 0:
		return "Choose who to ring."
	case channel && people > chatBusiness.InviteMax:
		return fmt.Sprintf("Ring up to %d people at a time.", chatBusiness.InviteMax)
	case !channel && people > 0:
		return "This call rings its people; it can't ring someone else."
	}
	return ""
}
