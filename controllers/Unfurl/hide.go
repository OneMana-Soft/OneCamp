package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	linkPreviewBusiness "github.com/akashc777/OneCamp/business/LinkPreview"
	"github.com/akashc777/OneCamp/helpers"
)

// hidePreview is the business call, a seam for tests.
var hidePreview = linkPreviewBusiness.Hide

type hideRequest struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	URL  string `json:"url"`
}

// Hide POST /unfurl/hide {kind: post|chat|comment, id, url} takes a link's
// card off a message (chat P4): the message's sender, still in its place, or
// an admin of its channel. Only that link's data-preview attribute changes in
// the message's HTML, with no "edited" mark, and every reader gets the
// message's new HTML live (business/LinkPreview Hide). It fetches nothing, so
// it is no fetch window's, and it works with link previews switched off too.
func Hide(w http.ResponseWriter, r *http.Request) {
	person, ok := who(w, r)
	if !ok {
		return
	}
	var req hideRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That request couldn't be read."})
		return
	}
	changed, err := hidePreview(r.Context(), linkPreviewBusiness.Viewer{UID: person.UserUID, UUID: person.UserUUID}, req.Kind, req.ID, req.URL)
	switch {
	case err == nil:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]bool{"hidden": true, "changed": changed}})
	case errors.Is(err, linkPreviewBusiness.ErrBadRequest):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Name the message and the link whose preview to remove."})
	case errors.Is(err, helpers.ErrNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "That message isn't there any more."})
	case errors.Is(err, linkPreviewBusiness.ErrRefused):
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Only the person who sent the message, or an admin of its channel, can remove its preview."})
	default:
		helpers.WriteWriteFailure(w, r, err, "Couldn't remove the preview just now. Try again in a moment.", "controllers/Unfurl Hide")
	}
}
