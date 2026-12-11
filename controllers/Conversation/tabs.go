package controllers

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	tabBusiness "github.com/akashc777/OneCamp/business/ConversationTab"
	"github.com/akashc777/OneCamp/helpers"
)

// answerTabs answers a conversation's tabs, or why they couldn't be read or
// changed (chat B16).
func answerTabs(w http.ResponseWriter, r *http.Request, tabs tabBusiness.Tabs, err error, where string) {
	if err != nil {
		answerFailure(w, r, err, where)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": tabs})
}

// GetTabs answers a conversation's tabs as the asker sees them, and whether
// they may add one.
func GetTabs(w http.ResponseWriter, r *http.Request) {
	tabs, err := tabBusiness.List(r.Context(), who(r), refOf(r))
	answerTabs(w, r, tabs, err, "controllers/GetTabs")
}

// AddTab pins a doc, whiteboard, table, project or link to the conversation
// as a tab, and answers its tabs as they are now.
func AddTab(w http.ResponseWriter, r *http.Request) {
	var in tabBusiness.AddInput
	if !decode(w, r, &in) {
		return
	}
	tabs, err := tabBusiness.Add(r.Context(), who(r), refOf(r), in)
	answerTabs(w, r, tabs, err, "controllers/AddTab")
}

// RenameTab names a tab ("" for its item's own title).
func RenameTab(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Label string `json:"label"`
	}
	if !decode(w, r, &in) {
		return
	}
	tabs, err := tabBusiness.Rename(r.Context(), who(r), refOf(r), chi.URLParam(r, "tab"), in.Label)
	answerTabs(w, r, tabs, err, "controllers/RenameTab")
}

// RemoveTab takes a tab out of the conversation.
func RemoveTab(w http.ResponseWriter, r *http.Request) {
	tabs, err := tabBusiness.Remove(r.Context(), who(r), refOf(r), chi.URLParam(r, "tab"))
	answerTabs(w, r, tabs, err, "controllers/RemoveTab")
}

// OrderTabs puts the conversation's tabs in the order given.
func OrderTabs(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if !decode(w, r, &in) {
		return
	}
	tabs, err := tabBusiness.Reorder(r.Context(), who(r), refOf(r), in.IDs)
	answerTabs(w, r, tabs, err, "controllers/OrderTabs")
}
