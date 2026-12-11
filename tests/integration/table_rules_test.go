//go:build integration
// +build integration

package integration_test

// A table's rules end to end (#83, rules83; business/Workflow tableRules.go
// and rowTrigger.go), against Postgres 12 with every migration, through the
// table's rule routes and the bus a row write ends in:
//   - bo, who opens the table, reads its rules and their runs, and is refused
//     (403) every change to them;
//   - cy, an admin, makes the rules; a row bo makes runs the first, whose
//     set_cells the ledger records as cy, kind automation; that write starts
//     no rule, while bo's own change to the cell does;
//   - once the table is private and cy no longer an admin, bo and eve find
//     nothing at any of its rule routes (404) and their asking leaves no run;
//     the next row amara makes pauses cy's rule, which writes nothing, and cy
//     is told.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestATablesRulesRunAsTheirMakerForItsViewersOnly$' -v

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	workflowBusiness "github.com/akashc777/OneCamp/business/Workflow"
	workflowController "github.com/akashc777/OneCamp/controllers/Workflow"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
)

// tableRunsOf waits for a table rule's finished runs to reach n and answers
// them, newest first.
func tableRunsOf(t *testing.T, w *tableWorld, table, rule uuid.UUID, n int) []*workflowModel.Run {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		runs, err := workflowModel.ListTableRuns(w.ctx, table, &rule, nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		finished := 0
		for _, r := range runs {
			if r.Status != workflowModel.RunRunning {
				finished++
			}
		}
		if finished >= n || time.Now().After(deadline) {
			if finished != n {
				t.Fatalf("%d finished runs, want %d: %+v", finished, n, runs)
			}
			return runs
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestATablesRulesRunAsTheirMakerForItsViewersOnly(t *testing.T) {
	w := newTableWorld(t, "amara", "bo", "cy", "eve")
	cy := w.people["cy"]
	if _, err := w.env.PG.Exec(`INSERT INTO admin_users (email_id) SELECT email_id FROM users WHERE id = $1`, cy.UserID); err != nil {
		t.Fatal(err)
	}
	cy.IsAdmin = true
	w.people["cy"] = cy
	workflowBusiness.Start(w.ctx)
	deals := w.table("amara", "Deals")
	status := w.field("amara", deals, "Status", "text", nil)
	notes := w.field("amara", deals, "Notes", "text", nil)
	base := "/tables/" + deals.Id.String() + "/rules"

	type route struct {
		method, pattern string
		h               http.HandlerFunc
	}
	list := route{http.MethodGet, "/tables/{id}/rules", workflowController.ListTableRules}
	create := route{http.MethodPost, "/tables/{id}/rules", workflowController.CreateTableRule}
	runs := route{http.MethodGet, "/tables/{id}/rules/runs", workflowController.ListTableRuleRuns}
	update := route{http.MethodPost, "/tables/{id}/rules/{rule_id}", workflowController.UpdateTableRule}
	active := route{http.MethodPost, "/tables/{id}/rules/{rule_id}/active", workflowController.SetTableRuleActive}
	remove := route{http.MethodPost, "/tables/{id}/rules/{rule_id}/delete", workflowController.DeleteTableRule}
	call := func(who string, r route, path, body string) (int, map[string]interface{}) {
		t.Helper()
		return w.call(who, r.method, r.pattern, path, r.h, body)
	}
	// madeOnRow sets Status to New on every row made; movedStatus writes a
	// note when a row's Status changes.
	madeOnRow := `{"name":"New deals","is_active":true,"trigger_type":"row_created",
		"actions":[{"type":"set_cells","cells":{"` + status + `":"New"}}]}`
	movedStatus := `{"name":"Note status moves","is_active":true,"trigger_type":"row_changed",
		"trigger_config":{"fields":["` + status + `"]},
		"conditions":{"match":"all","items":[{"field":"cell:` + status + `","op":"is_set"}]},
		"actions":[{"type":"set_cells","cells":{"` + notes + `":"Status moved"}}]}`
	ruleOf := func(code int, out map[string]interface{}) uuid.UUID {
		t.Helper()
		data, _ := out["data"].(map[string]interface{})
		id, err := uuid.Parse(func() string { s, _ := data["id"].(string); return s }())
		if code != http.StatusCreated || err != nil {
			t.Fatalf("cy makes a rule: %d %v", code, out)
		}
		return id
	}
	made := ruleOf(call("cy", create, base, madeOnRow))
	moved := ruleOf(call("cy", create, base, movedStatus))
	rulePath := base + "/" + made.String()

	// bo opens the table: he reads its rules and runs, and changes none.
	if code, out := call("bo", list, base, ""); code != http.StatusOK || len(out["data"].([]interface{})) != 2 {
		t.Fatalf("bo reads the rules: %d %v", code, out)
	}
	if code, out := call("bo", runs, base+"/runs", ""); code != http.StatusOK {
		t.Fatalf("bo reads the runs: %d %v", code, out)
	}
	for what, c := range map[string]struct {
		r          route
		path, body string
	}{
		"makes a rule":     {create, base, madeOnRow},
		"changes a rule":   {update, rulePath, madeOnRow},
		"turns a rule off": {active, rulePath + "/active", `{"is_active":false}`},
		"deletes a rule":   {remove, rulePath + "/delete", ""},
	} {
		if code, out := call("bo", c.r, c.path, c.body); code != http.StatusForbidden {
			t.Errorf("bo %s: %d %v, want 403", what, code, out)
		}
	}

	// A row bo makes runs cy's rule, which writes as cy, kind automation;
	// its write starts no rule.
	row, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{notes: "Acme"}}, w.people["bo"])
	if err != nil {
		t.Fatalf("bo makes a row: %v", err)
	}
	if r := tableRunsOf(t, w, deals.Id, made, 1)[0]; r.Status != workflowModel.RunOK || r.SubjectID != row.Id.String() {
		t.Fatalf("the run: %+v", r)
	}
	if v := w.stored(deals, row.Id); v[status] != "New" {
		t.Fatalf("after the rule the row holds %v", v)
	}
	if actor, kind := w.lastHow(t, deals); actor != cy.UserID || kind != "automation" {
		t.Errorf("the rule wrote as %s, %s; want cy, automation", actor, kind)
	}
	time.Sleep(time.Second)
	tableRunsOf(t, w, deals.Id, moved, 0)

	// bo's own change to Status starts the other.
	if _, err := dataTableBusiness.PatchRow(w.ctx, deals.Id, row.Id, map[string]interface{}{status: "Won"}, w.people["bo"]); err != nil {
		t.Fatalf("bo changes the status: %v", err)
	}
	if r := tableRunsOf(t, w, deals.Id, moved, 1)[0]; r.Status != workflowModel.RunOK {
		t.Fatalf("the status rule's run: %+v", r)
	}
	if v := w.stored(deals, row.Id); v[notes] != "Status moved" || v[status] != "Won" {
		t.Fatalf("after the status rule the row holds %v", v)
	}

	// The table goes private and cy is no longer an admin: bo and eve find
	// nothing at any route, and their asking leaves no run.
	if _, err := w.env.PG.Exec(`DELETE FROM admin_users WHERE email_id = (SELECT email_id FROM users WHERE id = $1)`, cy.UserID); err != nil {
		t.Fatal(err)
	}
	cy.IsAdmin = false
	w.people["cy"] = cy
	private := "private"
	if _, _, err := dataTableBusiness.UpdateTable(w.ctx, deals.Id, dataTableBusiness.TablePatch{Visibility: &private}, w.people["amara"]); err != nil {
		t.Fatalf("amara makes the table private: %v", err)
	}
	every := map[string]struct {
		r          route
		path, body string
	}{
		"reads the rules":     {list, base, ""},
		"reads the runs":      {runs, base + "/runs", ""},
		"reads a rule's runs": {runs, base + "/runs?rule=" + made.String(), ""},
		"makes a rule":        {create, base, madeOnRow},
		"changes a rule":      {update, rulePath, madeOnRow},
		"turns a rule off":    {active, rulePath + "/active", `{"is_active":false}`},
		"deletes a rule":      {remove, rulePath + "/delete", ""},
	}
	for _, who := range []string{"bo", "eve"} {
		for what, c := range every {
			code, out := call(who, c.r, c.path, c.body)
			if code != http.StatusNotFound || out["data"] != nil || strings.Contains(strings.ToLower(asText(out)), "deals") {
				t.Errorf("%s %s: %d %v, want 404 and nothing", who, what, code, out)
			}
		}
	}
	tableRunsOf(t, w, deals.Id, made, 1)
	tableRunsOf(t, w, deals.Id, moved, 1)
	if code, _ := call("amara", list, base, ""); code != http.StatusOK {
		t.Fatalf("amara, whose table it is, reads its rules: %d", code)
	}

	// The next row made pauses cy's rule, which writes nothing, and tells cy.
	next, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{notes: "Globex"}}, w.people["amara"])
	if err != nil {
		t.Fatalf("amara makes a row: %v", err)
	}
	r := tableRunsOf(t, w, deals.Id, made, 2)[0]
	if r.Status != workflowModel.RunSkipped || r.Error != "Paused: the rule's owner can't open the table any more" {
		t.Fatalf("the run after cy lost the table: %+v", r)
	}
	if v := w.stored(deals, next.Id); v[status] != nil {
		t.Errorf("a paused rule wrote %v", v)
	}
	rule, err := workflowModel.GetWorkflowByID(w.ctx, made)
	if err != nil || rule.IsActive {
		t.Fatalf("the rule is still on: %+v %v", rule, err)
	}
	var told int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE user_uuid = $1 AND resource_uuid = $2`, cy.UserID, made).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if told != 1 {
		t.Errorf("cy was told %d times, want once", told)
	}
}

// asText is a response's words, for a check that it names nothing.
func asText(out map[string]interface{}) string {
	s, _ := out["msg"].(string)
	return s
}
