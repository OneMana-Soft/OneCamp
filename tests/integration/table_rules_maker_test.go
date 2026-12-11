//go:build integration
// +build integration

package integration_test

// A rule runs as its maker, never as the writer (business/Workflow
// asItsMaker), against Postgres 12 with every migration:
//   - a row written through an API token runs an admin's rule on a private
//     table the admin opens only as an admin: the rule writes, stays on, and
//     the ledger names the admin, kind automation, and no agent; its
//     condition, "Paid is not ticked", holds for a box nobody ticked;
//   - a task an API token made runs a project's rule, whose change the Work
//     Change Log keeps as the app's, not the API's;
//   - a maker who may still open the table but no longer change its rows
//     writes nothing: the run fails and the rule stays on;
//   - a table's runs list holds its own rules' runs only.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestATokens|TestARuleWhoseMakerMayOnlyView|TestATablesRunsListHoldsOnlyItsOwn' -v

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	workflowBusiness "github.com/akashc777/OneCamp/business/Workflow"
	workflowController "github.com/akashc777/OneCamp/controllers/Workflow"
	"github.com/akashc777/OneCamp/helpers"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
)

// throughAToken is ctx as a request through an API token carries it: the
// token's mark, its id and the agent bound to it.
func throughAToken(ctx context.Context) context.Context {
	ctx = context.WithValue(helpers.WithActsThroughToken(ctx), helpers.ApiTokenIDContextKey, uuid.NewString())
	return context.WithValue(ctx, helpers.ApiAgentIDContextKey, uuid.NewString())
}

// makesRule has who make a table's rule through its route, and answers its id.
func (w *tableWorld) makesRule(who string, tb *dataTableModel.DataTable, body string) uuid.UUID {
	w.t.Helper()
	base := "/tables/" + tb.Id.String() + "/rules"
	code, out := w.call(who, http.MethodPost, "/tables/{id}/rules", base, workflowController.CreateTableRule, body)
	data, _ := out["data"].(map[string]interface{})
	idText, _ := data["id"].(string)
	id, err := uuid.Parse(idText)
	if code != http.StatusCreated || err != nil {
		w.t.Fatalf("%s makes a rule: %d %v", who, code, out)
	}
	return id
}

// makeAdmin makes who a workspace admin, or no longer one.
func (w *tableWorld) makeAdmin(who string, admin bool) {
	w.t.Helper()
	q := `DELETE FROM admin_users WHERE email_id = (SELECT email_id FROM users WHERE id = $1)`
	if admin {
		q = `INSERT INTO admin_users (email_id) SELECT email_id FROM users WHERE id = $1`
	}
	p := w.people[who]
	if _, err := w.env.PG.Exec(q, p.UserID); err != nil {
		w.t.Fatal(err)
	}
	p.IsAdmin = admin
	w.people[who] = p
}

// lastAgent is the agent the newest change set of tb names, uuid.Nil for none.
func (w *tableWorld) lastAgent(t *testing.T, tb *dataTableModel.DataTable) uuid.UUID {
	t.Helper()
	var agent uuid.NullUUID
	if err := w.env.PG.QueryRow(`SELECT agent FROM data_table_change_sets WHERE table_id = $1 ORDER BY at DESC, id DESC LIMIT 1`, tb.Id).Scan(&agent); err != nil {
		t.Fatal(err)
	}
	return agent.UUID
}

func TestATokensRowRunsAnAdminsTableRuleAsTheAdmin(t *testing.T) {
	w := newTableWorld(t, "amara", "cy")
	w.makeAdmin("cy", true)
	workflowBusiness.Start(w.ctx)
	deals := w.table("amara", "Deals")
	status := w.field("amara", deals, "Status", "text", nil)
	notes := w.field("amara", deals, "Notes", "text", nil)
	paid := w.field("amara", deals, "Paid", "checkbox", nil)
	private := "private"
	if _, _, err := dataTableBusiness.UpdateTable(w.ctx, deals.Id, dataTableBusiness.TablePatch{Visibility: &private}, w.people["amara"]); err != nil {
		t.Fatalf("amara makes the table private: %v", err)
	}
	// cy opens the private table only as an admin; the rule sets Status on
	// every new row whose Paid box isn't ticked.
	rule := w.makesRule("cy", deals, `{"name":"New unpaid deals","is_active":true,"trigger_type":"row_created",
		"conditions":{"match":"all","items":[{"field":"cell:`+paid+`","op":"is","value":"false"}]},
		"actions":[{"type":"set_cells","cells":{"`+status+`":"New"}}]}`)
	cy := w.people["cy"].UserID

	// In the app: the rule writes as cy.
	first, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{notes: "Acme"}}, w.people["amara"])
	if err != nil {
		t.Fatalf("amara makes a row: %v", err)
	}
	if r := tableRunsOf(t, w, deals.Id, rule, 1)[0]; r.Status != workflowModel.RunOK || r.Branch != "then" {
		t.Fatalf("the in-app row's run: %+v", r)
	}
	if v := w.stored(deals, first.Id); v[status] != "New" || v[paid] != nil {
		t.Fatalf("after the rule the in-app row holds %v", v)
	}

	// Through a token: the same, as cy, naming no agent; the rule stays on.
	second, err := dataTableBusiness.CreateRow(throughAToken(w.ctx), deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{notes: "Globex"}}, w.people["amara"])
	if err != nil {
		t.Fatalf("amara makes a row through a token: %v", err)
	}
	if r := tableRunsOf(t, w, deals.Id, rule, 2)[0]; r.Status != workflowModel.RunOK || r.SubjectID != second.Id.String() {
		t.Fatalf("the token row's run: %+v", r)
	}
	if v := w.stored(deals, second.Id); v[status] != "New" {
		t.Fatalf("after the rule the token row holds %v", v)
	}
	if actor, kind := w.lastHow(t, deals); actor != cy || kind != "automation" {
		t.Errorf("the rule wrote as %s, %s; want cy, automation", actor, kind)
	}
	if agent := w.lastAgent(t, deals); agent != uuid.Nil {
		t.Errorf("the rule's write names the token's agent %s", agent)
	}
	if wf, err := workflowModel.GetWorkflowByID(w.ctx, rule); err != nil || !wf.IsActive || wf.PausedReason != nil {
		t.Fatalf("the rule after the token row: %+v %v", wf, err)
	}

	// A row made with Paid ticked takes the otherwise branch: none, so
	// nothing runs.
	third, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{notes: "Initech", paid: true}}, w.people["amara"])
	if err != nil {
		t.Fatalf("amara makes a paid row: %v", err)
	}
	time.Sleep(time.Second)
	tableRunsOf(t, w, deals.Id, rule, 2)
	if v := w.stored(deals, third.Id); v[status] != nil {
		t.Errorf("a ticked box's row holds %v", v)
	}
}

func TestATokensTaskRunsAProjectRuleAsItsOwner(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	workflowBusiness.Start(ctx)
	ana := w.account("ana")
	project := uuid.MustParse(w.project)
	rule, err := workflowBusiness.CreateProjectRule(ctx, &ana, project, workflowBusiness.WorkflowInput{
		Name: "Raise new work", IsActive: true, TriggerType: workflowModel.TriggerTaskCreated,
		Actions: []workflowBusiness.WorkflowAction{{Type: workflowBusiness.ActionSetPriority, Priority: "high"}},
	})
	if err != nil {
		t.Fatalf("an admin makes a rule: %v", err)
	}
	created := map[string]interface{}{"task_id": w.task, "project_id": w.project, "name": "Write the launch post", "created_by": w.people["ben"].String()}
	webhookBusiness.DispatchEvent(throughAToken(ctx), "task.created", created)
	if run := runsOf(t, project, rule.Id, 1)[0]; run.Status != workflowModel.RunOK || len(run.Steps) != 1 {
		t.Fatalf("the run: %+v", run)
	}
	// The rule's change is its owner's in the app, never the API's.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var api, all int
		if err := w.env.PG.QueryRow(`SELECT count(*) FILTER (WHERE source = 'api'), count(*) FROM task_changes WHERE resource_uuid = $1`, w.task).Scan(&api, &all); err != nil {
			t.Fatal(err)
		}
		if api != 0 {
			t.Fatalf("the rule's change was logged as the API's (%d of %d)", api, all)
		}
		if all > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the rule's change was never logged")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestARuleWhoseMakerMayOnlyViewTheTableWritesNothing(t *testing.T) {
	w := newTableWorld(t, "amara", "cy")
	w.makeAdmin("cy", true)
	workflowBusiness.Start(w.ctx)
	deals := w.table("amara", "Deals")
	status := w.field("amara", deals, "Status", "text", nil)
	notes := w.field("amara", deals, "Notes", "text", nil)
	rule := w.makesRule("cy", deals, `{"name":"New deals","is_active":true,"trigger_type":"row_created",
		"actions":[{"type":"set_cells","cells":{"`+status+`":"New"}}]}`)

	// cy is no longer an admin, and the workspace may only view the table:
	// cy still opens it, and may no longer change its rows.
	w.makeAdmin("cy", false)
	if _, err := w.env.PG.Exec(`UPDATE data_tables SET general_level = 'view' WHERE id = $1`, deals.Id); err != nil {
		t.Fatal(err)
	}
	row, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{notes: "Acme"}}, w.people["amara"])
	if err != nil {
		t.Fatalf("amara makes a row: %v", err)
	}
	if r := tableRunsOf(t, w, deals.Id, rule, 1)[0]; r.Status != workflowModel.RunFailed || r.SubjectID != row.Id.String() {
		t.Fatalf("the run of a maker who may only view: %+v", r)
	}
	if v := w.stored(deals, row.Id); v[status] != nil {
		t.Errorf("a maker who may only view wrote %v", v)
	}
	if wf, err := workflowModel.GetWorkflowByID(w.ctx, rule); err != nil || !wf.IsActive {
		t.Fatalf("the rule went off: %+v %v", wf, err)
	}
}

func TestATablesRunsListHoldsOnlyItsOwnRulesRuns(t *testing.T) {
	w := newTableWorld(t, "amara", "bo")
	workflowBusiness.Start(w.ctx)
	deals := w.table("amara", "Deals")
	leads := w.table("amara", "Leads")
	status := w.field("amara", deals, "Status", "text", nil)
	rule := w.makesRule("amara", deals, `{"name":"New deals","is_active":true,"trigger_type":"row_created",
		"actions":[{"type":"set_cells","cells":{"`+status+`":"New"}}]}`)
	if _, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{}, w.people["amara"]); err != nil {
		t.Fatalf("amara makes a row: %v", err)
	}
	tableRunsOf(t, w, deals.Id, rule, 1)

	// bo opens both tables: Leads has no runs, whichever rule he names.
	runs := func(path string) []interface{} {
		t.Helper()
		code, out := w.call("bo", http.MethodGet, "/tables/{id}/rules/runs", path, workflowController.ListTableRuleRuns, "")
		list, ok := out["data"].([]interface{})
		if code != http.StatusOK || !ok {
			t.Fatalf("bo reads %s: %d %v", path, code, out)
		}
		return list
	}
	if got := runs("/tables/" + deals.Id.String() + "/rules/runs"); len(got) != 1 {
		t.Fatalf("Deals' runs: %v", got)
	}
	leadsRuns := "/tables/" + leads.Id.String() + "/rules/runs"
	for _, path := range []string{leadsRuns, leadsRuns + "?rule=" + rule.String()} {
		if got := runs(path); len(got) != 0 {
			t.Errorf("%s answers another table's runs: %v", path, got)
		}
	}
}
