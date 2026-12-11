package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	taskViewBusiness "github.com/akashc777/OneCamp/business/TaskView"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// Saved task views (business/TaskView): a list's named filters, sort,
// columns, grouping and layout, kept by a person for themselves, their
// project or the workspace, and the view a project opens on. Who may do what
// is the business's one rule; these handlers read requests and say answers.

// viewRefusal is the status and words for a refusal of the business, or
// false when err is no refusal (the store failed).
func viewRefusal(err error) (int, string, bool) {
	switch {
	case errors.Is(err, taskViewBusiness.ErrNotFound):
		return http.StatusNotFound, err.Error(), true
	case errors.Is(err, taskViewBusiness.ErrForbidden), errors.Is(err, taskViewBusiness.ErrVisibility):
		return http.StatusForbidden, err.Error(), true
	case errors.Is(err, taskViewBusiness.ErrNotAList), errors.Is(err, taskViewBusiness.ErrNoName),
		errors.Is(err, taskViewBusiness.ErrLongName), errors.Is(err, taskViewBusiness.ErrBadState),
		errors.Is(err, taskViewBusiness.ErrTooMany):
		return http.StatusBadRequest, err.Error(), true
	}
	return 0, "", false
}

// writeViewError says a refusal as it is, or that the store failed (logged).
func writeViewError(w http.ResponseWriter, r *http.Request, where, failed string, err error) {
	if status, msg, ok := viewRefusal(err); ok {
		helpers.WriteJSON(w, status, helpers.Envolope{"msg": msg})
		return
	}
	helpers.LogErrorWithContext(r.Context(), "controllers/%s err: %+v", where, err)
	helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"msg": failed})
}

// GetTaskViews lists a list's views the person may read, with what they may
// do with each, and what they may do in the list.
// GET /task/views?scope=mine|project:<uuid>
func GetTaskViews(w http.ResponseWriter, r *http.Request) {
	_, who := accessBusiness.RequestSubject(r)
	list, err := taskViewBusiness.ListFor(r.Context(), who, r.URL.Query().Get("scope"))
	if err != nil {
		writeViewError(w, r, "GetTaskViews", "Couldn't load the views. Try again.", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": list.Views, "save": list.Save, "make_default": list.MakeDefault})
}

type taskViewInput struct {
	Scope      string          `json:"scope"`
	Name       string          `json:"name"`
	State      json.RawMessage `json:"state"`
	Visibility string          `json:"visibility"`
}

// SaveTaskView saves a view; the same name in the same list replaces the
// person's own. POST /task/views {scope, name, state, visibility?}
func SaveTaskView(w http.ResponseWriter, r *http.Request) {
	_, who := accessBusiness.RequestSubject(r)
	var in taskViewInput
	if err := json.NewDecoder(io.LimitReader(r.Body, taskViewBusiness.MaxState+1024)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Couldn't read that request."})
		return
	}
	view, err := taskViewBusiness.Save(r.Context(), who, in.Scope, in.Name, in.State, in.Visibility)
	if err != nil {
		writeViewError(w, r, "SaveTaskView", "Couldn't save the view. Try again.", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": view})
}

// UpdateTaskView changes a view the person may change: its name, state or
// who sees it. POST /task/views/update {id, name?, state?, visibility?}
func UpdateTaskView(w http.ResponseWriter, r *http.Request) {
	_, who := accessBusiness.RequestSubject(r)
	var in struct {
		Id string `json:"id"`
		taskViewBusiness.Change
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, taskViewBusiness.MaxState+1024)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Couldn't read that request."})
		return
	}
	id, err := uuid.Parse(in.Id)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a view."})
		return
	}
	view, err := taskViewBusiness.Update(r.Context(), who, id, in.Change)
	if err != nil {
		writeViewError(w, r, "UpdateTaskView", "Couldn't change the view. Try again.", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": view})
}

// DeleteTaskView deletes a view the person may delete.
// POST /task/views/delete {id}
func DeleteTaskView(w http.ResponseWriter, r *http.Request) {
	_, who := accessBusiness.RequestSubject(r)
	var in struct {
		Id string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Couldn't read that request."})
		return
	}
	id, err := uuid.Parse(in.Id)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a view."})
		return
	}
	if err := taskViewBusiness.Delete(r.Context(), who, id); err != nil {
		writeViewError(w, r, "DeleteTaskView", "Couldn't delete the view. Try again.", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Deleted"})
}

// SetDefaultTaskView makes a project view the one the project's list opens
// on, or none (id ""); for the project's admins.
// POST /task/views/default {scope, id}
func SetDefaultTaskView(w http.ResponseWriter, r *http.Request) {
	_, who := accessBusiness.RequestSubject(r)
	var in struct {
		Scope string `json:"scope"`
		Id    string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Couldn't read that request."})
		return
	}
	id := uuid.Nil
	if in.Id != "" {
		var err error
		if id, err = uuid.Parse(in.Id); err != nil {
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a view."})
			return
		}
	}
	if err := taskViewBusiness.SetDefault(r.Context(), who, in.Scope, id); err != nil {
		writeViewError(w, r, "SetDefaultTaskView", "Couldn't set the default view. Try again.", err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Saved"})
}
