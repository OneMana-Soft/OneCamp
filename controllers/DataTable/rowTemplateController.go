package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	business "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// Record templates (airtable-17): a table's named row templates, and a new
// row made from one. business/DataTable rowTemplates.go decides who may:
// those who edit the table's rows list and use them, those who manage it
// make, change and delete them.

// maxRowTemplateBody is the most a template's request may hold: a row's
// cells (100 KiB) and room for the rest.
const maxRowTemplateBody = 128 << 10

// templateIDs reads a template route's table id and template id; false
// once it has answered.
func templateIDs(w http.ResponseWriter, r *http.Request, withTemplate bool) (table, tpl uuid.UUID, ok bool) {
	table, ok = idParam(r, "id")
	if !ok {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "invalid table id"})
		return
	}
	if !withTemplate {
		return
	}
	if tpl, ok = idParam(r, "tid"); !ok {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "template not found"})
	}
	return
}

// decodeTemplate reads a template request's body into v; false once it has
// answered.
func decodeTemplate(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRowTemplateBody)).Decode(v); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "invalid request body"})
		return false
	}
	return true
}

// writeTemplateErr answers a template's refusal: one that isn't there 404,
// the rest as every table route (writeErr).
func writeTemplateErr(w http.ResponseWriter, err error) {
	if business.IsRowTemplateNotFound(err) {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "template not found"})
		return
	}
	writeErr(w, err)
}

// ListRowTemplates GET /tables/{id}/row-templates: the table's templates in
// their order, for whoever edits its rows.
func ListRowTemplates(w http.ResponseWriter, r *http.Request) {
	id, _, ok := templateIDs(w, r, false)
	if !ok {
		return
	}
	out, err := business.ListRowTemplates(readerCtx(r), id, actorFrom(r))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// CreateRowTemplate POST /tables/{id}/row-templates {name, cells?, position?}:
// a template of the table, for whoever manages it (201).
func CreateRowTemplate(w http.ResponseWriter, r *http.Request) {
	id, _, ok := templateIDs(w, r, false)
	if !ok {
		return
	}
	var in business.RowTemplateInput
	if !decodeTemplate(w, r, &in) {
		return
	}
	out, err := business.CreateRowTemplate(readerCtx(r), id, in, actorFrom(r))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": out})
}

// UpdateRowTemplate POST /tables/{id}/row-templates/{tid}/update {name?,
// cells?, position?}: changes what it gives, for whoever manages the table.
func UpdateRowTemplate(w http.ResponseWriter, r *http.Request) {
	id, tpl, ok := templateIDs(w, r, true)
	if !ok {
		return
	}
	var in business.RowTemplateInput
	if !decodeTemplate(w, r, &in) {
		return
	}
	out, err := business.UpdateRowTemplate(readerCtx(r), id, tpl, in, actorFrom(r))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// DeleteRowTemplate POST /tables/{id}/row-templates/{tid}/delete: the
// template to the trash, for whoever manages the table.
func DeleteRowTemplate(w http.ResponseWriter, r *http.Request) {
	id, tpl, ok := templateIDs(w, r, true)
	if !ok {
		return
	}
	out, err := business.DeleteRowTemplate(readerCtx(r), id, tpl, actorFrom(r))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// UseRowTemplate POST /tables/{id}/row-templates/{tid}/use {values?,
// position?}: a new row from the template, the cells given written over its
// own, for whoever edits the table's rows (201, the row as CreateRow answers).
func UseRowTemplate(w http.ResponseWriter, r *http.Request) {
	id, tpl, ok := templateIDs(w, r, true)
	if !ok {
		return
	}
	var in business.RowInput // a body is optional: none uses the template as it is
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRowTemplateBody)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "invalid request body"})
		return
	}
	row, err := business.UseRowTemplate(readerCtx(r), id, tpl, in, actorFrom(r))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": row})
}
