package controllers

import (
	"net/http"

	business "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// A table's named versions (tables B1): names on times of its row ledger. The
// table goes back to one through PutBackTable (restore-to) with its at; there
// is no route of its own for that.

// Versions GET /tables/{id}/versions?cursor=: newest first, a page at a time;
// cursor is the next of the page before (400 for one no page handed out).
func Versions(w http.ResponseWriter, r *http.Request) {
	id, ok := tableID(w, r)
	if !ok {
		return
	}
	out, err := business.ListVersions(r.Context(), id, r.URL.Query().Get("cursor"), actorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// NameVersion POST /tables/{id}/versions {name, at?}: at is now when not sent.
func NameVersion(w http.ResponseWriter, r *http.Request) {
	id, ok := tableID(w, r)
	if !ok {
		return
	}
	var in business.VersionInput
	if !decode(w, r, &in) {
		return
	}
	out, err := business.NameVersion(r.Context(), id, in, actorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": out})
}

// RenameVersion PATCH /tables/{id}/versions/{versionId} {name}.
func RenameVersion(w http.ResponseWriter, r *http.Request) {
	id, version, ok := versionIDs(w, r)
	if !ok {
		return
	}
	var in business.VersionInput
	if !decode(w, r, &in) {
		return
	}
	out, err := business.RenameVersion(r.Context(), id, version, in, actorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// DeleteVersion DELETE /tables/{id}/versions/{versionId}: softly.
func DeleteVersion(w http.ResponseWriter, r *http.Request) {
	id, version, ok := versionIDs(w, r)
	if !ok {
		return
	}
	out, err := business.DeleteVersion(r.Context(), id, version, actorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

func versionIDs(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	id, ok := tableID(w, r)
	if !ok {
		return uuid.Nil, uuid.Nil, false
	}
	version, ok := idParam(r, "versionId")
	if !ok {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "invalid version id"})
	}
	return id, version, ok
}
