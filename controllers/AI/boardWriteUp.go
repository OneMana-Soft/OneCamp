package controllers

// "Write this up" (claude-boards-09 item 1, miro-30 item 2): the board's
// preview and create routes, POST /board/aiWriteUp and /board/aiWriteUpDoc.
// AI edition only: the AI-free edition has neither route. Who may, the
// label, the scope and the doc are business/AI's (boardWriteUp.go).

import (
	"encoding/json"
	"errors"
	"net/http"

	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// writeUpBody is both routes' body: the scope, and the outline to write.
type writeUpBody struct {
	BoardID    string                   `json:"boardId"`
	Scope      string                   `json:"scope"`
	FrameID    string                   `json:"frameId"`
	ElementIDs []string                 `json:"elementIds"`
	Outline    *aiBusiness.BoardWriteUp `json:"outline"`
}

func (b writeUpBody) scope() aiBusiness.WriteUpScope {
	return aiBusiness.WriteUpScope{BoardUUID: b.BoardID, Scope: b.Scope, FrameID: b.FrameID, ElementIDs: b.ElementIDs}
}

// readWriteUp reads a write-up request's person and body: false once it has
// answered (401 with no person, 400 for a body it can't read).
func readWriteUp(w http.ResponseWriter, r *http.Request) (writeUpBody, userModels.UserInfo, bool) {
	var body writeUpBody
	userInfo, ok := httpx.MustUser(w, r)
	if !ok {
		return body, userInfo, false
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		helpers.WriteRefusal(w, &helpers.Refusal{Code: "bad_request", Msg: "That request couldn't be read.", Status: http.StatusBadRequest})
		return body, userInfo, false
	}
	return body, userInfo, true
}

// answerWriteUpFailure answers what a write-up ran into: its refusal (403 who
// may or the label's own words, 400 a scope not on the board, 503 the model or
// the store), 404 for a board the person can't read, 429 for a rate limit or
// an open circuit; anything else is ours, logged, 500.
func answerWriteUpFailure(w http.ResponseWriter, r *http.Request, where string, err error) {
	switch {
	case helpers.WriteRefusal(w, err):
	case errors.Is(err, helpers.ErrNotFound):
		helpers.WriteReadFailure(w, r, err, "board", where)
	case errors.Is(err, ai.ErrRateLimited) || errors.Is(err, ai.ErrCircuitOpen):
		helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"msg": ai.FriendlyProviderError(err)})
	default:
		helpers.LogErrorWithContext(r.Context(), "%s failed: %+v", where, err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"msg": "The write-up couldn't be made. Try again in a moment."})
	}
}

// WriteUpBoard POST /board/aiWriteUp: the outline of a board, a frame or a
// selection, read from the board's own scene by the workspace's model, and
// where its doc would go. Nothing is written.
func WriteUpBoard(w http.ResponseWriter, r *http.Request) {
	body, userInfo, ok := readWriteUp(w, r)
	if !ok {
		return
	}
	// tz: a due day the items state is that day where the asker is (V-1545).
	out, err := aiBusiness.WriteUpBoard(aiBusiness.WithReaderZone(r.Context(), r.URL.Query().Get("tz")), &userInfo, body.scope())
	if err != nil {
		answerWriteUpFailure(w, r, "controllers/WriteUpBoard", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, out)
}

// WriteUpBoardDoc POST /board/aiWriteUpDoc: the outline the person kept,
// written into one doc where the preview said, with no second model call.
func WriteUpBoardDoc(w http.ResponseWriter, r *http.Request) {
	body, userInfo, ok := readWriteUp(w, r)
	if !ok {
		return
	}
	if body.Outline == nil {
		helpers.WriteRefusal(w, &helpers.Refusal{Code: "bad_request", Msg: "There's nothing in this write-up to put in a doc.", Status: http.StatusBadRequest})
		return
	}
	// tz: a due day the outline states is that day where the asker is (V-1545).
	out, err := aiBusiness.WriteUpBoardDoc(aiBusiness.WithReaderZone(r.Context(), r.URL.Query().Get("tz")), &userInfo, body.scope(), *body.Outline)
	if err != nil {
		answerWriteUpFailure(w, r, "controllers/WriteUpBoardDoc", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, out)
}
