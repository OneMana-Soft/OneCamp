// Package controller (Base) answers bases (airtable-17): make, list, open,
// change, share and delete one, move a table into one, and take, list and
// restore its snapshots. business/Base decides who may; a base someone
// can't open answers 404 as one that isn't there.
package controller

import (
	"encoding/json"
	"fmt"
	"net/http"

	adminAuditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	baseBusiness "github.com/akashc777/OneCamp/business/Base"
	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableController "github.com/akashc777/OneCamp/controllers/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// maxBody is the most a base request's body may hold.
const maxBody = 16 << 10

func idParam(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "base not found"})
		return uuid.Nil, false
	}
	return id, true
}

func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(into); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "invalid request body"})
		return false
	}
	return true
}

// writeErr answers a base's refusal in its words (400), one that needs a
// confirmation with what it would close (409, loses), and the rest as every
// table route does (tableController.WriteErr: 403, 404, 503).
func writeErr(w http.ResponseWriter, err error) {
	if ref, ok := baseBusiness.RefusalOf(err); ok {
		if ref.Loses != nil {
			helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": ref.Words, "loses": ref.Loses})
			return
		}
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": ref.Words})
		return
	}
	tableController.WriteErr(w, err)
}

// ListBases GET /bases: the bases the member opens.
func ListBases(w http.ResponseWriter, r *http.Request) {
	out, err := baseBusiness.List(tableController.ReaderCtx(r), tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// CreateBase POST /bases {name, description, icon, visibility, general_level}.
func CreateBase(w http.ResponseWriter, r *http.Request) {
	var in baseBusiness.Input
	if !decode(w, r, &in) {
		return
	}
	out, err := baseBusiness.Create(r.Context(), in, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": out})
}

// GetBase GET /bases/{id}: the base and the tables the member opens in it.
func GetBase(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	out, err := baseBusiness.Get(tableController.ReaderCtx(r), id, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// UpdateBase POST /bases/{id}/update: what the patch names (its owner or an
// admin); closing it to the workspace answers 409 with what it closes until
// confirmed.
func UpdateBase(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	var p baseBusiness.Patch
	if !decode(w, r, &p) {
		return
	}
	out, err := baseBusiness.Update(r.Context(), id, p, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if out.WasVisibility != "" {
		// Who opens every table in it changed, as a table's own visibility
		// change does (table.visibility).
		adminAuditBusiness.Record(r, "base.visibility", adminAuditBusiness.CategorySecurity,
			fmt.Sprintf("Changed who can see base %q from %s to %s", out.Name, out.WasVisibility, out.Visibility),
			map[string]interface{}{"base_id": out.Id.String(), "from": out.WasVisibility, "to": out.Visibility, "tables": out.Tables})
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// DeleteBase POST /bases/{id}/delete: an empty base to the trash.
func DeleteBase(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	if err := baseBusiness.Delete(r.Context(), id, tableController.ActorFrom(r)); err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "deleted"})
}

// MoveTable POST /tables/{id}/move {base_id, confirm}: a 409 says who the
// move closes the table to, until confirmed.
func MoveTable(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		tableController.WriteErr(w, tableBusiness.ErrNotFound)
		return
	}
	var in baseBusiness.MoveInput
	if !decode(w, r, &in) {
		return
	}
	out, err := baseBusiness.MoveTable(r.Context(), id, in, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if out.From != out.BaseID {
		// A move can open or close the table, as its visibility can.
		adminAuditBusiness.Record(r, "table.base", adminAuditBusiness.CategorySecurity,
			fmt.Sprintf("Moved table %q to another base", out.Name),
			map[string]interface{}{"table_id": out.Id.String(), "from": out.From.String(), "to": out.BaseID.String(), "loses": out.Loses})
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// ListSnapshots GET /bases/{id}/snapshots: newest first.
func ListSnapshots(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	out, err := baseBusiness.Snapshots(r.Context(), id, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// TakeSnapshot POST /bases/{id}/snapshots {name}.
func TakeSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	var in baseBusiness.SnapshotInput
	if !decode(w, r, &in) {
		return
	}
	out, err := baseBusiness.TakeSnapshot(r.Context(), id, in, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": out})
}

// RestoreSnapshot POST /bases/{id}/snapshots/{snapshot_id}/restore {preview}.
func RestoreSnapshot(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	snapshot, ok := idParam(w, r, "snapshot_id")
	if !ok {
		return
	}
	var in baseBusiness.RestoreInput
	if !decode(w, r, &in) {
		return
	}
	out, err := baseBusiness.RestoreSnapshot(r.Context(), id, snapshot, in, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// DuplicateBase POST /bases/{id}/duplicate {name?, with_rows?}: a copy of
// the base's tables the member opens, into a new base of theirs, private;
// 404 for a base they don't open, 400 for a copy with more rows than one
// brings.
func DuplicateBase(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r, "id")
	if !ok {
		return
	}
	var in baseBusiness.DuplicateInput
	if !decode(w, r, &in) {
		return
	}
	out, err := baseBusiness.Duplicate(r.Context(), id, in, tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.WithRows {
		// The rows of every table its maker opens, copied: data leaving its
		// tables, as an export's does (table.exported).
		adminAuditBusiness.Record(r, "base.duplicated", adminAuditBusiness.CategoryTables,
			fmt.Sprintf("Copied a base with its rows (%d tables, %d rows)", len(out.Tables), out.Rows),
			map[string]interface{}{"base_id": id.String(), "copy_id": out.Base.Id.String(), "with_rows": true, "tables": len(out.Tables), "rows": out.Rows})
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": out})
}

// GenerateBase POST /bases/generate {prompt}: a base drafted from a sentence
// (the AI edition): two to four linked tables with a few example rows, in a
// new base of the member's, private (201 {base, tables, rows, notes}); the
// refusal's words (400) when the AI is off or the answer can't be read.
// Grounded in what the member can read, best effort, as GenerateTable.
func GenerateBase(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Prompt string `json:"prompt"`
	}
	if !decode(w, r, &body) {
		return
	}
	out, err := baseBusiness.Generate(tableController.ReaderCtx(r), body.Prompt, tableController.WorkspaceContext(r, body.Prompt), tableController.ActorFrom(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": out})
}
