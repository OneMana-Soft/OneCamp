// Package controllers (ChatSection) answers a person's changes to their own
// sidebar sections (slack-02 B1). The sections themselves arrive on the
// sidebar's one read (/user/sidebarNav); business/ChatSection says who may
// change what.
package controllers

import (
	"errors"
	"net/http"

	business "github.com/akashc777/OneCamp/business/ChatSection"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/go-chi/chi/v5"
)

// bodyLimit is how big a section change's body may be.
const bodyLimit = 4 << 10

// notFound is what a section that isn't the person's, or a conversation
// they aren't in, answers: the same words for both, naming nothing.
const notFound = "That section or conversation isn't one of yours."

// answer writes err's answer and reports whether there was one.
func answer(w http.ResponseWriter, r *http.Request, err error, couldnt string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, business.ErrNotFound) {
		helpers.WriteNotFound(w, notFound)
		return true
	}
	helpers.WriteWriteFailure(w, r, err, couldnt, "controllers/ChatSection")
	return true
}

func person(w http.ResponseWriter, r *http.Request) (business.Person, bool) {
	info, ok := httpx.MustUser(w, r)
	if !ok {
		return business.Person{}, false
	}
	return business.Person{UID: info.UserDgraphInfo.Uid}, true
}

// Create makes a section: {"name"} for a custom one, {"rule"} for Unread,
// External, Agents or Starred's place.
func Create(w http.ResponseWriter, r *http.Request) {
	me, ok := person(w, r)
	if !ok {
		return
	}
	var in struct {
		Name string `json:"name"`
		Rule string `json:"rule"`
	}
	if !httpx.ReadJSON(w, r, bodyLimit, &in) {
		return
	}
	s, err := business.Create(r.Context(), me, in.Name, in.Rule)
	if answer(w, r, err, "Couldn't make the section.") {
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success", "data": s})
}

// Update renames, folds, moves or sets "only show here" on a section.
func Update(w http.ResponseWriter, r *http.Request) {
	me, ok := person(w, r)
	if !ok {
		return
	}
	var p business.Patch
	if !httpx.ReadJSON(w, r, bodyLimit, &p) {
		return
	}
	err := business.Update(r.Context(), me, chi.URLParam(r, "section_uuid"), p)
	if answer(w, r, err, "Couldn't change the section.") {
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success"})
}

// Delete takes a section away; its conversations go back where they were.
func Delete(w http.ResponseWriter, r *http.Request) {
	me, ok := person(w, r)
	if !ok {
		return
	}
	err := business.Delete(r.Context(), me, chi.URLParam(r, "section_uuid"))
	if answer(w, r, err, "Couldn't delete the section.") {
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success"})
}

// Move files a conversation: {"kind": "channel"|"dm", "id", "to": a
// section's uuid, "starred", or "" for Channels or Direct messages}.
func Move(w http.ResponseWriter, r *http.Request) {
	me, ok := person(w, r)
	if !ok {
		return
	}
	var in struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
		To   string `json:"to"`
	}
	if !httpx.ReadJSON(w, r, bodyLimit, &in) {
		return
	}
	err := business.Move(r.Context(), me, in.Kind, in.ID, in.To)
	if answer(w, r, err, "Couldn't move the conversation.") {
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"status": "success"})
}
