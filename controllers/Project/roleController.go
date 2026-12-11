package controllers

// What people may do in a project (Work Access, A1): someone's role, and the
// project's own "Who can change tasks".

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	business "github.com/akashc777/OneCamp/business/Project"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	workRoleBusiness "github.com/akashc777/OneCamp/business/WorkRole"
	projectaccess "github.com/akashc777/OneCamp/controllers/ProjectAccess"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// SetMemberRole gives someone in the project a role: admin, member,
// commenter or viewer, or one of the workspace's own as "custom:<id>"
// (jira-14). POST /project/{project_uuid}/members/{user_uuid}/role {role}.
// For the project's admins and its team's admins; its creator stays one of
// its admins.
func SetMemberRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me, _ := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	var in struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That request couldn't be read."})
		return
	}
	to, custom, ok := parseRoleChoice(strings.TrimSpace(in.Role))
	if !ok {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "A role is admin, member, commenter, viewer or one of the workspace's own."})
		return
	}
	projectID, err := uuid.Parse(chi.URLParam(r, "project_uuid"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a project."})
		return
	}
	member, err := uuid.Parse(chi.URLParam(r, "user_uuid"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That isn't a person."})
		return
	}
	p, err := business.GetBasicDgraphProjectInfoWithGivenMemberUUID(ctx, projectID.String(), me.UserDgraphInfo.Uid, member.String())
	if err != nil {
		helpers.WriteReadFailure(w, r, err, "project", "controllers/SetMemberRole")
		return
	}
	manages, ok := managesPeople(w, r, p)
	if !ok {
		return
	}
	change := changeRole
	if to == workAccess.RoleAdmin {
		change = makeAdmin
	}
	if status, msg := memberChangeRefusal(p, manages, change, me.UserDgraphInfo.Uuid, member.String()); status != 0 {
		helpers.WriteJSON(w, status, helpers.Envolope{"msg": msg})
		return
	}
	target := p.Members[0]
	if target.IsExternal {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "A guest can't have a role here. Share the project with them instead."})
		return
	}
	data := map[string]string{"user_uuid": target.Uuid}
	if custom != uuid.Nil {
		role, err := workRoleBusiness.Get(ctx, custom)
		if errors.Is(err, workRoleBusiness.ErrNotFound) {
			helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": err.Error()})
			return
		}
		if err != nil {
			helpers.WriteReadFailure(w, r, err, "role", "controllers/SetMemberRole")
			return
		}
		to = workAccess.FloorOf(role.Adds)
		err = business.SetCustomRole(ctx, me.UserPostgresInfo.Id, projectID, p.Uid, target, len(p.Admins) > 0, role)
		if errors.Is(err, workRoleBusiness.ErrNotFound) { // removed since the read above: nothing changed
			helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": err.Error()})
			return
		}
		if err != nil {
			helpers.WriteWriteFailure(w, r, err, "Couldn't change their role.", "controllers/SetMemberRole")
			return
		}
		data["custom_role_id"], data["custom_role_name"] = role.ID.String(), role.Name
	} else if err := business.SetRole(ctx, me.UserPostgresInfo.Id, projectID, p.Uid, target, len(p.Admins) > 0, to); err != nil {
		helpers.WriteWriteFailure(w, r, err, "Couldn't change their role.", "controllers/SetMemberRole")
		return
	}
	business.RecordMemberChange(r, resourceEventBusiness.ProjectChanged, "project.member.role", "Changed what someone can do in a project", p.Uuid, target.Uuid, to)
	data["role"] = string(to)
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"msg": doneWords[changeRole], "data": data})
}

// parseRoleChoice reads a role as SetMemberRole takes it: a built-in role, or
// "custom:<id>" for one of the workspace's own (custom is uuid.Nil for a
// built-in one). Pure.
func parseRoleChoice(s string) (workAccess.Role, uuid.UUID, bool) {
	if id, ok := strings.CutPrefix(s, "custom:"); ok {
		custom, err := uuid.Parse(id)
		return workAccess.RoleNone, custom, err == nil && custom != uuid.Nil
	}
	to, ok := workAccess.ParseRole(s)
	return to, uuid.Nil, ok
}

// projectPolicyKeys are the policies a project can set for itself, in the
// order its settings show them.
var projectPolicyKeys = []string{policyBusiness.ProjectsEditWho.Key, policyBusiness.ProjectsTriage.Key, policyBusiness.ProjectsTriagePriority.Key,
	policyBusiness.ProjectsFieldsStatusWho.Key, policyBusiness.ProjectsFieldsDatesWho.Key, policyBusiness.ProjectsFieldsAssigneeWho.Key,
	policyBusiness.ProjectsFieldsValuesWho.Key, policyBusiness.ProjectsFieldsPlanningWho.Key, policyBusiness.ProjectsFieldsContentWho.Key}

// ProjectPolicies is the policies a project can set for itself, as they stand
// for it: "Who can change tasks" and triage. GET /project/{project_uuid}/policies.
// For the people in the project.
func ProjectPolicies(w http.ResponseWriter, r *http.Request) {
	id, _, _, ok := projectaccess.RequireStanding(w, r, workAccess.NeedView, "")
	if !ok {
		return
	}
	out := make([]policyBusiness.Info, 0, len(projectPolicyKeys))
	for _, key := range projectPolicyKeys {
		in, err := policyBusiness.Admin.InfoIn(r.Context(), key, projectScope(id))
		if err != nil {
			helpers.LogErrorWithContext(r.Context(), "controllers/ProjectPolicies err: %+v", err)
			helpers.WriteRetryLater(w, "Couldn't load the project's settings.")
			return
		}
		out = append(out, in)
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// SetProjectPolicy sets one of the project's own policies, or with a null
// value gives it back to the workspace's. PUT /project/{project_uuid}/policies/{key}
// {value}. For the project's admins; recorded in the audit log.
func SetProjectPolicy(w http.ResponseWriter, r *http.Request) {
	key := chi.URLParam(r, "key")
	refusal := "Only the project's admins choose who can change its tasks."
	if key == policyBusiness.ProjectsTriage.Key || key == policyBusiness.ProjectsTriagePriority.Key {
		refusal = "Only the project's admins choose how its triage works."
	}
	id, _, ok := projectaccess.Require(w, r, workAccess.NeedManage, refusal)
	if !ok {
		return
	}
	var in struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That request couldn't be read."})
		return
	}
	me, _ := r.Context().Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	by := policyBusiness.Changer{UserID: me.UserPostgresInfo.Id, Email: me.UserPostgresInfo.EmailID}
	scope := projectScope(id)
	var info policyBusiness.Info
	var err error
	if len(in.Value) == 0 || strings.TrimSpace(string(in.Value)) == "null" {
		info, err = policyBusiness.Admin.ClearIn(r.Context(), key, scope, by)
	} else {
		info, err = policyBusiness.Admin.SetIn(r.Context(), key, scope, in.Value, by)
	}
	switch {
	case err == nil:
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": info})
	case errors.Is(err, policyBusiness.ErrUnknownPolicy), errors.Is(err, policyBusiness.ErrNotScoped):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "A project can't set that."})
	case errors.Is(err, policyBusiness.ErrBadValue) && (key == policyBusiness.ProjectsTriage.Key || key == policyBusiness.ProjectsTriagePriority.Key):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Turn it on or off."})
	case errors.Is(err, policyBusiness.ErrBadValue):
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Choose members, members on the tasks assigned to them, or admins only."})
	case errors.Is(err, policyBusiness.ErrNotRecorded):
		helpers.WriteRetryLater(w, "The change couldn't be recorded, so it wasn't made.")
	default:
		helpers.LogErrorWithContext(r.Context(), "controllers/SetProjectPolicy err: %+v", err)
		helpers.WriteRetryLater(w, "Couldn't save the project's setting.")
	}
}

// projectScope is a project's own policy values.
func projectScope(id uuid.UUID) policyBusiness.Scope {
	return policyBusiness.Scope{Kind: policyBusiness.ScopeProject, ID: id.String()}
}
