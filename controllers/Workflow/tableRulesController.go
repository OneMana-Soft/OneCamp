package controllers

// A table's rules (#83, rules83; business/Workflow tableRules.go), beside the
// table's routes: whoever can open the table reads its rules and their runs;
// its creator or an admin keeps them. The business layer decides both, so
// these only read the request and answer: a table the caller can't open is
// not there (404) on every route, whatever they asked.

import (
	"encoding/json"
	"errors"
	"net/http"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	workflowBusiness "github.com/akashc777/OneCamp/business/Workflow"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// tableParam is the route's table, or a 404 when it isn't a table's id.
func tableParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "That table isn't there."})
		return uuid.Nil, false
	}
	return id, true
}

// writeTableRuleErr answers a table rule's refusal or failure: a table the
// caller can't open, or a rule not in it, isn't there (404); one they open
// but may not change is a 403.
func writeTableRuleErr(w http.ResponseWriter, err error) {
	switch {
	case workflowBusiness.IsNoTable(err):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "That table isn't there."})
	case dataTableBusiness.IsForbidden(err):
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "Only the table's owner or an admin changes its rules."})
	case workflowBusiness.IsNotThisTable(err):
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "That isn't in this table."})
	case errors.Is(err, workflowBusiness.ErrTooManyTableRules):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": err.Error()})
	default:
		writeRuleErr(w, err)
	}
}

// ListTableRules handles GET /tables/{id}/rules.
func ListTableRules(w http.ResponseWriter, r *http.Request) {
	table, ok := tableParam(w, r)
	if !ok {
		return
	}
	rules, err := workflowBusiness.ListTableRules(r.Context(), caller(r), table)
	if err != nil {
		writeTableRuleErr(w, err)
		return
	}
	out := make([]ruleView, 0, len(rules))
	for _, rule := range rules {
		out = append(out, viewOf(rule))
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": out})
}

// CreateTableRule handles POST /tables/{id}/rules.
func CreateTableRule(w http.ResponseWriter, r *http.Request) {
	table, ok := tableParam(w, r)
	if !ok {
		return
	}
	var req ruleRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That rule didn't read."})
		return
	}
	rule, err := workflowBusiness.CreateTableRule(r.Context(), caller(r), table, req.toInput())
	if err != nil {
		writeTableRuleErr(w, err)
		return
	}
	auditBusiness.Record(r, "table.rule.create", auditBusiness.CategorySettings, "Made rule: "+rule.Name,
		map[string]interface{}{"rule_id": rule.Id.String(), "table_id": table.String()})
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{"data": viewOf(rule)})
}

// UpdateTableRule handles POST /tables/{id}/rules/{rule_id}.
func UpdateTableRule(w http.ResponseWriter, r *http.Request) {
	table, ok := tableParam(w, r)
	if !ok {
		return
	}
	id, ok := ruleID(w, r, "rule_id")
	if !ok {
		return
	}
	var req ruleRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "That rule didn't read."})
		return
	}
	rule, err := workflowBusiness.UpdateTableRule(r.Context(), caller(r), table, id, req.toInput())
	if err != nil {
		writeTableRuleErr(w, err)
		return
	}
	auditBusiness.Record(r, "table.rule.update", auditBusiness.CategorySettings, "Changed rule: "+rule.Name,
		map[string]interface{}{"rule_id": id.String(), "table_id": table.String()})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": viewOf(rule)})
}

// SetTableRuleActive handles POST /tables/{id}/rules/{rule_id}/active.
func SetTableRuleActive(w http.ResponseWriter, r *http.Request) {
	table, ok := tableParam(w, r)
	if !ok {
		return
	}
	id, ok := ruleID(w, r, "rule_id")
	if !ok {
		return
	}
	var req struct {
		IsActive bool `json:"is_active"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Say on or off."})
		return
	}
	if err := workflowBusiness.SetTableRuleActive(r.Context(), caller(r), table, id, req.IsActive); err != nil {
		writeTableRuleErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]bool{"is_active": req.IsActive}})
}

// DeleteTableRule handles POST /tables/{id}/rules/{rule_id}/delete.
func DeleteTableRule(w http.ResponseWriter, r *http.Request) {
	table, ok := tableParam(w, r)
	if !ok {
		return
	}
	id, ok := ruleID(w, r, "rule_id")
	if !ok {
		return
	}
	if err := workflowBusiness.DeleteTableRule(r.Context(), caller(r), table, id); err != nil {
		writeTableRuleErr(w, err)
		return
	}
	auditBusiness.Record(r, "table.rule.delete", auditBusiness.CategorySettings, "Deleted a table's rule",
		map[string]interface{}{"rule_id": id.String(), "table_id": table.String()})
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": map[string]bool{"deleted": true}})
}

// ListTableRuleRuns handles GET /tables/{id}/rules/runs (?rule=, ?before=).
func ListTableRuleRuns(w http.ResponseWriter, r *http.Request) {
	table, ok := tableParam(w, r)
	if !ok {
		return
	}
	rule, before, ok := runsQuery(w, r)
	if !ok {
		return
	}
	runs, err := workflowBusiness.ListTableRuns(r.Context(), caller(r), table, rule, before, helpers.LimitParam(r.URL.Query(), 50, 100))
	if err != nil {
		writeTableRuleErr(w, err)
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"data": runs})
}
