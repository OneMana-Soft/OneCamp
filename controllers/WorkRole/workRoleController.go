// Package controllers (WorkRole) is the workspace's own project roles
// (jira-14): every member lists them (GET /workRoles); its admins make,
// change and remove them (/admin/workRoles, behind the admin gate, which an
// API token never passes). business/WorkRole says why each is whose.
package controllers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	business "github.com/akashc777/OneCamp/business/WorkRole"
	"github.com/akashc777/OneCamp/controllers/httpx"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// capabilityNames is every capability a role may add, in the app's order.
func capabilityNames() []string {
	out := make([]string, 0, len(workAccess.Capabilities))
	for _, c := range workAccess.Capabilities {
		out = append(out, c.Name)
	}
	return out
}

// ListWorkRoles is the workspace's own roles and what a role may add. GET
// /workRoles, for its members; a guest holds no project role, so reads none.
func ListWorkRoles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me, ok := httpx.MustUser(w, r)
	if !ok {
		return
	}
	if me.UserPostgresInfo.IsExternal {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Roles are for the workspace's members."})
		return
	}
	roles, err := business.List(ctx)
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "roles", "controllers/ListWorkRoles")
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]any{"roles": helpers.NonNil(roles), "capabilities": capabilityNames(), "most": business.Most}})
}

// CreateWorkRole makes a role. POST /admin/workRoles {name, adds}.
func CreateWorkRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me, ok := httpx.RequireAdmin(w, r)
	if !ok {
		return
	}
	in, ok := readInput(w, r)
	if !ok {
		return
	}
	role, err := business.Create(ctx, in, me.UserPostgresInfo.Id)
	if writeRefusal(w, r, err, "Couldn't make the role.", "controllers/CreateWorkRole") {
		return
	}
	auditBusiness.Record(r, "work_role.create", auditBusiness.CategorySettings, "Made the project role "+role.Name,
		map[string]interface{}{"role_id": role.ID.String(), "name": role.Name, "adds": role.Adds})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Role made.", "data": role})
}

// UpdateWorkRole renames a role and sets what it adds. PUT
// /admin/workRoles/{role_id} {name, adds}.
func UpdateWorkRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me, ok := httpx.RequireAdmin(w, r)
	if !ok {
		return
	}
	id, ok := roleID(w, r)
	if !ok {
		return
	}
	in, ok := readInput(w, r)
	if !ok {
		return
	}
	role, err := business.Update(ctx, id, in, me.UserPostgresInfo.Id)
	if writeRefusal(w, r, err, "Couldn't change the role.", "controllers/UpdateWorkRole") {
		return
	}
	auditBusiness.Record(r, "work_role.update", auditBusiness.CategorySettings, "Changed the project role "+role.Name,
		map[string]interface{}{"role_id": role.ID.String(), "name": role.Name, "adds": role.Adds})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Role saved.", "data": role})
}

// DeleteWorkRole removes a role; those who held it hold their row's role
// again. POST /admin/workRoles/{role_id}/delete.
func DeleteWorkRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me, ok := httpx.RequireAdmin(w, r)
	if !ok {
		return
	}
	id, ok := roleID(w, r)
	if !ok {
		return
	}
	err := business.Remove(ctx, id, me.UserPostgresInfo.Id)
	if writeRefusal(w, r, err, "Couldn't remove the role.", "controllers/DeleteWorkRole") {
		return
	}
	auditBusiness.Record(r, "work_role.delete", auditBusiness.CategorySettings, "Removed a project role",
		map[string]interface{}{"role_id": id.String()})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": "Role removed."})
}

func roleID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "role_id"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a role."})
		return uuid.Nil, false
	}
	return id, true
}

func readInput(w http.ResponseWriter, r *http.Request) (business.Input, bool) {
	var in business.Input
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That request couldn't be read."})
		return in, false
	}
	return in, true
}

// writeRefusal writes err's answer, true when there was one: the role's own
// refusals in their words, anything else as a failed write.
func writeRefusal(w http.ResponseWriter, r *http.Request, err error, couldnt, where string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, business.ErrNotFound):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": err.Error()})
	case errors.Is(err, business.ErrNameTaken):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": err.Error()})
	case errors.Is(err, business.ErrName), errors.Is(err, business.ErrNothingAdded), errors.Is(err, business.ErrNotACapability), errors.Is(err, business.ErrFull):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": err.Error()})
	default:
		helpers.WriteWriteFailure(w, r, err, couldnt, where)
	}
	return true
}
