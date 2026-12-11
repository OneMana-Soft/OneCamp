// Package controllers is a workspace's own emoji over HTTP (chat B25b,
// business/Emoji): the list every member's apps draw them from, an add, and a
// delete. Their pictures are served beside profile pictures
// (controllers/User ServeEmoji).
package controllers

import (
	"context"
	"io"
	"net/http"
	"strings"

	business "github.com/akashc777/OneCamp/business/Emoji"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
)

// Seams for tests: the business calls.
var (
	list   = business.List
	add    = business.Add
	remove = business.Delete
)

// answer writes err: a refusal in its words and status, anything else a
// fault to try again.
func answer(ctx context.Context, w http.ResponseWriter, err error, what string) {
	if r, ok := business.AsRefusal(err); ok {
		helpers.WriteJSON(w, r.Status, helpers.Envolope{"msg": r.Msg})
		return
	}
	helpers.LogErrorWithContext(ctx, "controllers/Emoji %s err: %+v", what, err)
	helpers.WriteRetryLater(w, "Couldn't "+what+" just now.")
}

// List is GET /emoji: every live custom emoji, in name order, for any member
// (the apps draw ":name:" and reactions from it), with whether the reader may
// add one.
func List(w http.ResponseWriter, r *http.Request) {
	u, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	got, err := list(r.Context(), u.UserPostgresInfo.Id)
	if err != nil {
		answer(r.Context(), w, err, "load the custom emoji")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": got, "may_add": business.MayAdd(r.Context(), u.UserPostgresInfo.Id)})
}

// Add is POST /emoji, a multipart form: name, aliases (comma separated, or
// the field repeated) and the picture as file. Any member, or only admins
// when the admins said so (chat.custom_emoji_admins_only).
func Add(w http.ResponseWriter, r *http.Request) {
	u, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	// The picture plus the form's few words: a body larger than that is too
	// big a picture, said in the same words as one that parsed; a form that
	// can't be read is a 400 that says so.
	if !httpx.ParseUpload(w, r, business.MaxBytes+64<<10, helpers.Envolope{"msg": business.ErrTooBig.Msg}) {
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Choose a picture for the emoji."})
		return
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, business.MaxBytes+1))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Couldn't read the picture."})
		return
	}
	var aliases []string
	for _, field := range r.MultipartForm.Value["aliases"] {
		aliases = append(aliases, strings.Split(field, ",")...)
	}
	got, err := add(r.Context(), u.UserPostgresInfo.Id, r.FormValue("name"), aliases, body, header.Filename)
	if err != nil {
		answer(r.Context(), w, err, "add the emoji")
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": got})
}

// Delete is DELETE /emoji/{id}: whoever added it, or a workspace admin.
func Delete(w http.ResponseWriter, r *http.Request) {
	u, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	id, ok := helpers.UUIDParam(w, r, "id")
	if !ok {
		return
	}
	if err := remove(r.Context(), u.UserPostgresInfo.Id, id); err != nil {
		answer(r.Context(), w, err, "delete the emoji")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Deleted"})
}
