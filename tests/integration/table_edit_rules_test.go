//go:build integration
// +build integration

package integration_test

// A table's column and row edit rules, against Postgres 12 with every
// migration (gsheets-collab-05 + airtable-15's write side, migration 618).
//
// Whoever edited a table's rows edited every cell of every row. Its owner and
// admins now lock a column to the members they name, and may leave each row
// to whoever added it and the people in its assignee column. The rule is one
// function in every row write's transaction, on what the write changed: the
// grid, a paste, the API and forms (the row ledger), an agent (AlsoFor),
// links, undo, the trash and put back are each refused the same way, in words
// that say what is locked and who can change it. The owner and admins are
// never locked out.
//
// Run: go test -tags=integration ./tests/integration/ -run TestTableEditRules -v

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	dataTableController "github.com/akashc777/OneCamp/controllers/DataTable"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

func TestTableEditRules(t *testing.T) {
	w := newTableWorld(t, "ana", "ben", "cal", "dee")
	ana, ben, cal := w.people["ana"], w.people["ben"], w.people["cal"]
	dee := w.people["dee"]
	dee.IsAdmin = true
	w.people["dee"] = dee // her requests too, not only her business calls
	vendors := w.table("ana", "Vendors")
	vName := w.field("ana", vendors, "Name", dataTableModel.FieldText, nil)
	budget := w.table("ana", "Budget")
	item := w.field("ana", budget, "Item", dataTableModel.FieldText, nil)
	amount := w.field("ana", budget, "Amount", dataTableModel.FieldNumber, nil)
	owner := w.field("ana", budget, "Owner", dataTableModel.FieldPeople, nil)
	vendor := w.field("ana", budget, "Vendor", dataTableModel.FieldRelation,
		map[string]interface{}{"relation_target": "table", "table_id": vendors.Id.String()})
	acme, err := dataTableBusiness.CreateRow(w.ctx, vendors.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{vName: "Acme"}}, ana)
	if err != nil {
		t.Fatalf("seed vendor: %v", err)
	}
	make1 := func(t *testing.T, who dataTableBusiness.Actor, values map[string]interface{}) uuid.UUID {
		t.Helper()
		r, err := dataTableBusiness.CreateRow(w.ctx, budget.Id, dataTableBusiness.RowInput{Values: values}, who)
		if err != nil {
			t.Fatalf("make a row: %v", err)
		}
		return r.Id
	}
	chairs := make1(t, ana, map[string]interface{}{item: "Chairs", amount: 100, owner: []string{cal.UserID.String()}})
	desks := make1(t, ben, map[string]interface{}{item: "Desks", amount: 50})
	// Ben's change to Chairs before any rule, for undo and put back.
	before, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{amount: 120}, ben)
	if err != nil {
		t.Fatalf("ben's change before the rules: %v", err)
	}

	base := "/tables/" + budget.Id.String()
	setRules := func(who, body string) (int, map[string]interface{}) {
		return w.call(who, http.MethodPut, "/tables/{id}/edit-rules", base+"/edit-rules", dataTableController.SetTableEditRules, body)
	}
	locked := func(t *testing.T, name string, err error, want string) {
		t.Helper()
		words, ok := tableAccess.RefusalWords(err)
		if !ok || words != want || !dataTableBusiness.IsForbidden(err) {
			t.Fatalf("%s: %v (refusal %v), want the refusal %q", name, err, ok, want)
		}
	}
	columnWords := `The "Amount" column is locked: only cal edit it. ana (the table's owner) or an admin can change that.`
	rowWords := `This row is locked: only the person who added it, or the people in its "Owner" column, edit it. ana (the table's owner) or an admin can change that.`
	amountOf := func(row uuid.UUID) float64 {
		v, _ := w.stored(budget, row)[amount].(float64)
		return v
	}

	t.Run("only the table's owner and admins set its rules", func(t *testing.T) {
		body := `{"rows_by":"anyone","columns":{"` + amount + `":["` + cal.UserID.String() + `"]}}`
		if code, out := setRules("ben", body); code != http.StatusForbidden {
			t.Fatalf("a member setting the rules: %d %v", code, out)
		}
		if code, out := setRules("ana", body); code != http.StatusOK || out["changed"] != true {
			t.Fatalf("the owner setting the rules: %d %v", code, out)
		}
		if code, out := setRules("ana", body); code != http.StatusOK || out["changed"] != false {
			t.Fatalf("the same rules again: %d %v", code, out)
		}
		var n int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM admin_audit_log WHERE action = 'table.edit_rules.changed'
			AND metadata::jsonb->>'table_id' = $1`, budget.Id.String()).Scan(&n); err != nil || n != 1 {
			t.Fatalf("audit rows %d (%v), want 1", n, err)
		}
		code, out := w.call("ben", http.MethodGet, "/tables/{id}", base, dataTableController.GetTable, "")
		data, _ := out["data"].(map[string]interface{})
		if data == nil {
			data = out
		}
		if code != http.StatusOK || data["edit_rules"] == nil {
			t.Fatalf("a member's bundle carries the rules: %d %v", code, data["edit_rules"])
		}
	})

	t.Run("a rule names only members and the table's own columns", func(t *testing.T) {
		if code, _ := setRules("ana", `{"columns":{"`+uuid.NewString()+`":[]}}`); code != http.StatusBadRequest {
			t.Fatalf("a column of no table: %d", code)
		}
		if code, _ := setRules("ana", `{"columns":{"`+amount+`":["`+uuid.NewString()+`"]}}`); code != http.StatusBadRequest {
			t.Fatalf("a person who isn't a member: %d", code)
		}
		if code, _ := setRules("ana", `{"rows_by":"owner_or_assignee","assignee_field":"`+item+`"}`); code != http.StatusBadRequest {
			t.Fatalf("a text column as the assignee: %d", code)
		}
	})

	t.Run("a locked column refuses a member's cell edit in plain words", func(t *testing.T) {
		code, out := w.call("ben", http.MethodPost, "/tables/{id}/rows/{rowId}/patch", base+"/rows/"+chairs.String()+"/patch",
			dataTableController.PatchRow, `{"values":{"`+amount+`":5}}`)
		if code != http.StatusForbidden || out["locked"] != true || out["msg"] != columnWords {
			t.Fatalf("ben's grid edit of Amount: %d %v, want 403 %q", code, out, columnWords)
		}
		if got := amountOf(chairs); got != 120 {
			t.Fatalf("Amount after a refused edit = %v, want 120", got)
		}
		if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{item: "Chairs (oak)"}, ben); err != nil {
			t.Fatalf("an unlocked column stays his to edit: %v", err)
		}
	})

	t.Run("the people a column names, its owner and an admin edit it", func(t *testing.T) {
		for name, who := range map[string]dataTableBusiness.Actor{"cal": cal, "ana": ana, "dee": dee} {
			if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{amount: 130}, who); err != nil {
				t.Fatalf("%s editing Amount: %v", name, err)
			}
		}
	})

	t.Run("a cell sent back as it was is no edit", func(t *testing.T) {
		if _, err := dataTableBusiness.UpdateRow(w.ctx, budget.Id, desks, dataTableBusiness.RowInput{Values: map[string]interface{}{item: "Desks (pine)", amount: 50}}, ben); err != nil {
			t.Fatalf("a whole row sent back with Amount as it was: %v", err)
		}
		_, err := dataTableBusiness.UpdateRow(w.ctx, budget.Id, desks, dataTableBusiness.RowInput{Values: map[string]interface{}{item: "Desks", amount: 55}}, ben)
		locked(t, "a whole row with Amount changed", err, columnWords)
	})

	t.Run("a new row takes a locked column's default but not a value", func(t *testing.T) {
		_, err := dataTableBusiness.CreateRow(w.ctx, budget.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{item: "Lamps", amount: 9}}, ben)
		locked(t, "a new row with Amount", err, columnWords)
		make1(t, ben, map[string]interface{}{item: "Lamps"})
	})

	t.Run("a paste is refused whole", func(t *testing.T) {
		_, err := dataTableBusiness.Batch(w.ctx, budget.Id, dataTableBusiness.BatchInput{Patch: []dataTableBusiness.PatchInput{
			{Row: desks, Values: map[string]interface{}{item: "Pasted"}}, {Row: chairs, Values: map[string]interface{}{amount: 1}},
		}}, ben)
		locked(t, "a paste across Item and Amount", err, columnWords)
		if got := w.cell(t, budget, desks, item); got == "Pasted" {
			t.Fatal("a refused paste wrote its other cells")
		}
	})

	t.Run("the row ledger's writers, the API's and forms', are refused in the same words", func(t *testing.T) {
		by := rowLedger.By{Who: tableAccess.Who{User: ben.UserID}, Kind: rowLedger.ActorAPI}
		_, err := rowLedger.Rows.Patch(w.ctx, by, budget.Id, []rowLedger.RowPatch{{Row: chairs, Cells: map[string]interface{}{amount: 2}}})
		locked(t, "the API's patch", err, columnWords)
		_, err = rowLedger.Rows.Create(w.ctx, rowLedger.By{Who: tableAccess.Who{User: ben.UserID}, Kind: rowLedger.ActorForm}, budget.Id,
			[]rowLedger.RowInput{{Cells: map[string]interface{}{amount: 3}}}, rowLedger.Position{})
		locked(t, "a form's row", err, columnWords)
	})

	t.Run("an agent asked by a member is refused what the member may not do", func(t *testing.T) {
		_, err := dataTableBusiness.PatchRow(dataTableBusiness.AlsoFor(w.ctx, ben), budget.Id, chairs, map[string]interface{}{amount: 7}, ana)
		locked(t, "ana's agent asked by ben", err, columnWords)
		if _, err := dataTableBusiness.PatchRow(dataTableBusiness.AlsoFor(w.ctx, cal), budget.Id, chairs, map[string]interface{}{amount: 140}, ana); err != nil {
			t.Fatalf("ana's agent asked by cal, whom the column names: %v", err)
		}
	})

	t.Run("undo and put back are refused a locked column", func(t *testing.T) {
		// Amount is 140 now: putting Chairs back to ben's 120 would write it.
		_, err := dataTableBusiness.PutBackRow(w.ctx, budget.Id, chairs, dataTableBusiness.PutBackRowInput{ChangeSet: *before.ChangeSet}, ben)
		locked(t, "ben's put back of Chairs", err, columnWords)
		// An undo puts a cell back only while it holds what the change wrote, so
		// cal sets ben's 120 again: his undo would now write 100.
		if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{amount: 120}, cal); err != nil {
			t.Fatalf("cal, whom the column names, setting 120 again: %v", err)
		}
		_, err = dataTableBusiness.Undo(w.ctx, budget.Id, before.ChangeSet, ben)
		locked(t, "ben's undo of his Amount change", err, columnWords)
	})

	t.Run("a locked link column's links are locked", func(t *testing.T) {
		if code, out := setRules("ana", `{"columns":{"`+amount+`":["`+cal.UserID.String()+`"],"`+vendor+`":[]}}`); code != http.StatusOK {
			t.Fatalf("locking Vendor: %d %v", code, out)
		}
		_, _, err := dataTableBusiness.ChangeLinks(w.ctx, budget.Id, desks, uuid.MustParse(vendor), []uuid.UUID{acme.Id}, nil, ben)
		locked(t, "ben linking Desks to Acme", err, `The "Vendor" column is locked: only the table's owner and admins edit it. They can change that.`)
		if _, _, err := dataTableBusiness.ChangeLinks(w.ctx, budget.Id, desks, uuid.MustParse(vendor), []uuid.UUID{acme.Id}, nil, ana); err != nil {
			t.Fatalf("the owner linking: %v", err)
		}
	})

	t.Run("a row rule leaves a row to whoever added it and its assignees", func(t *testing.T) {
		if code, out := setRules("ana", `{"rows_by":"owner_or_assignee","assignee_field":"`+owner+`","columns":{}}`); code != http.StatusOK {
			t.Fatalf("setting the row rule: %d %v", code, out)
		}
		mine := make1(t, ben, map[string]interface{}{item: "Rugs"})
		if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, mine, map[string]interface{}{amount: 4}, ben); err != nil {
			t.Fatalf("ben editing the row he added: %v", err)
		}
		_, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{item: "Mine now"}, ben)
		locked(t, "ben editing ana's row", err, rowWords)
		_, err = dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{owner: []string{ben.UserID.String()}}, ben)
		locked(t, "ben making himself its assignee", err, rowWords)
		if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{item: "Chairs (cal's)"}, cal); err != nil {
			t.Fatalf("cal, in its Owner column, editing it: %v", err)
		}
		_, err = dataTableBusiness.DeleteRow(w.ctx, budget.Id, chairs, ben)
		locked(t, "ben deleting ana's row", err, rowWords)
		if _, err := dataTableBusiness.DeleteRow(w.ctx, budget.Id, chairs, ana); err != nil {
			t.Fatalf("the owner deleting it: %v", err)
		}
		_, err = dataTableBusiness.RestoreFromTrash(w.ctx, budget.Id, dataTableBusiness.RestoreInput{Rows: []uuid.UUID{chairs}}, ben)
		locked(t, "ben bringing ana's row back", err, rowWords)
		if _, err := dataTableBusiness.RestoreFromTrash(w.ctx, budget.Id, dataTableBusiness.RestoreInput{Rows: []uuid.UUID{chairs}}, cal); err != nil {
			t.Fatalf("cal, its assignee, bringing it back: %v", err)
		}
		if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, desks, map[string]interface{}{item: "Desks (dee)"}, dee); err != nil {
			t.Fatalf("an admin editing ben's row: %v", err)
		}
	})

	t.Run("rules cleared leave every row and column to whoever edits rows", func(t *testing.T) {
		if code, out := setRules("dee", `{"rows_by":"anyone","columns":{}}`); code != http.StatusOK {
			t.Fatalf("an admin clearing the rules: %d %v", code, out)
		}
		if _, err := dataTableBusiness.PatchRow(w.ctx, budget.Id, chairs, map[string]interface{}{amount: 9}, ben); err != nil {
			t.Fatalf("ben editing Amount on ana's row with no rules: %v", err)
		}
		var n int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM data_table_edit_rules WHERE table_id = $1`, budget.Id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rules cleared are an update, never a delete: %d rows (%v)", n, err)
		}
	})

	t.Run("a private table takes no rules", func(t *testing.T) {
		mine, err := dataTableBusiness.CreateTable(w.ctx, dataTableBusiness.TableInput{Name: "Mine", Visibility: "private"}, ana)
		if err != nil {
			t.Fatal(err)
		}
		code, out := w.call("ana", http.MethodPut, "/tables/{id}/edit-rules", "/tables/"+mine.Id.String()+"/edit-rules",
			dataTableController.SetTableEditRules, `{"rows_by":"owner_or_assignee"}`)
		msg, _ := out["msg"].(string)
		if code != http.StatusBadRequest || !strings.Contains(msg, "private table") {
			t.Fatalf("rules on a private table: %d %v", code, out)
		}
	})
}
