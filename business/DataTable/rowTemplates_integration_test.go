//go:build integration

package business

// Record templates (airtable-17, tables B15): those who manage a table make,
// change and delete its templates; those who edit its rows list and use them,
// a row from one checked as the table is now; nobody else gets anything of
// them, a workspace table in someone's private base included.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	baseModel "github.com/akashc777/OneCamp/models/postgres/Base"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

func strp(s string) *string { return &s }

// templateCellsOf is a template's cells, decoded.
func templateCellsOf(t *testing.T, tpl *model.RowTemplate) map[string]any {
	t.Helper()
	out := map[string]any{}
	if err := json.Unmarshal(tpl.Cells, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRowTemplatesAreMadeByManagersAndUsedByEditors(t *testing.T) {
	w := newRelationWorld(t)
	ctx := w.ctx
	deals, name := w.table("Deals")
	value, err := CreateField(ctx, deals.Id, FieldInput{Name: "Value", Type: model.FieldNumber}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	cells := func(n string, v any) map[string]any {
		return map[string]any{name.Id.String(): n, value.Id.String(): v}
	}

	// Its manager makes one; the cells are checked as a row's (a field the
	// table hasn't is left out, a number that isn't one is refused).
	big, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp(" Big deal "), Cells: map[string]any{
		name.Id.String(): "Big", value.Id.String(): 100, uuid.NewString(): "nowhere"}}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	if got := templateCellsOf(t, big); big.Name != "Big deal" || len(got) != 2 || got[name.Id.String()] != "Big" || fmt.Sprint(got[value.Id.String()]) != "100" {
		t.Fatalf("the template is %q with %v", big.Name, got)
	}
	if _, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp("BIG DEAL")}, w.me); err != errRowTemplateNamed {
		t.Fatalf("a second template of the same name: %v", err)
	}
	if _, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp("Bad"), Cells: cells("x", "lots")}, w.me); err == nil {
		t.Fatal("a template whose number isn't one was made")
	}
	if _, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp("  ")}, w.me); err == nil {
		t.Fatal("a template without a name was made")
	}

	// A member who edits the rows lists and uses them, and changes none.
	list, err := ListRowTemplates(ctx, deals.Id, w.member)
	if err != nil || len(list) != 1 || list[0].Id != big.Id {
		t.Fatalf("the editor lists %d templates: %v", len(list), err)
	}
	if _, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp("Mine")}, w.member); !IsForbidden(err) {
		t.Fatalf("an editor made a template: %v", err)
	}
	if _, err := UpdateRowTemplate(ctx, deals.Id, big.Id, RowTemplateInput{Name: strp("Mine")}, w.member); !IsForbidden(err) {
		t.Fatalf("an editor renamed a template: %v", err)
	}
	if _, err := DeleteRowTemplate(ctx, deals.Id, big.Id, w.member); !IsForbidden(err) {
		t.Fatalf("an editor deleted a template: %v", err)
	}
	// Asked by the member (AlsoFor), the manager's agent changes nothing either.
	if _, err := CreateRowTemplate(AlsoFor(ctx, w.member), deals.Id, RowTemplateInput{Name: strp("Asked")}, w.me); !IsForbidden(err) {
		t.Fatalf("a template made for a member who doesn't manage the table: %v", err)
	}
	row, err := UseRowTemplate(ctx, deals.Id, big.Id, RowInput{Values: map[string]any{value.Id.String(): 7}}, w.member)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := model.GetRowByID(ctx, deals.Id, row.Id)
	if err != nil || stored == nil {
		t.Fatalf("the row made from the template: %v", err)
	}
	if got := parseRowValues(stored.Values); got[name.Id.String()] != "Big" || fmt.Sprint(got[value.Id.String()]) != "7" {
		t.Fatalf("the row from the template holds %v", got)
	}

	// Its manager changes it; another table's template id is none.
	other, _ := w.table("Other")
	if _, err := UpdateRowTemplate(ctx, other.Id, big.Id, RowTemplateInput{Name: strp("Moved")}, w.me); !IsRowTemplateNotFound(err) {
		t.Fatalf("a template changed through another table: %v", err)
	}
	if _, err := UseRowTemplate(ctx, other.Id, big.Id, RowInput{}, w.me); !IsRowTemplateNotFound(err) {
		t.Fatalf("a template used through another table: %v", err)
	}
	pos := 5.0
	huge, err := UpdateRowTemplate(ctx, deals.Id, big.Id, RowTemplateInput{Name: strp("Huge deal"), Cells: cells("Huge", 1000), Position: &pos}, w.me)
	if err != nil || huge.Name != "Huge deal" || huge.Position != 5 || templateCellsOf(t, huge)[name.Id.String()] != "Huge" {
		t.Fatalf("the change: %+v %v", huge, err)
	}
	small, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp("Small deal"), Cells: cells("Small", 1)}, w.me)
	if err != nil || small.Position != 1 {
		t.Fatalf("a second template goes after the first: %+v %v", small, err)
	}
	if _, err := UpdateRowTemplate(ctx, deals.Id, small.Id, RowTemplateInput{Name: strp("huge DEAL")}, w.me); err != errRowTemplateNamed {
		t.Fatalf("a template renamed to another's name: %v", err)
	}

	// A field gone since is left out of the row a template makes.
	if err := DeleteField(ctx, deals.Id, value.Id, w.me); err != nil {
		t.Fatal(err)
	}
	row, err = UseRowTemplate(ctx, deals.Id, huge.Id, RowInput{}, w.me)
	if err != nil {
		t.Fatalf("a template naming a field gone: %v", err)
	}
	if stored, _ = model.GetRowByID(ctx, deals.Id, row.Id); stored == nil || parseRowValues(stored.Values)[name.Id.String()] != "Huge" {
		t.Fatalf("the row from a template with a field gone: %+v", stored)
	}

	// Once the member may only view the table, they list and use none, and
	// nothing is written.
	comment := model.GeneralComment
	if _, _, err := SetEditing(ctx, deals.Id, EditingChange{General: &comment}, w.me); err != nil {
		t.Fatal(err)
	}
	if _, err := ListRowTemplates(ctx, deals.Id, w.member); !IsReadOnly(err) {
		t.Fatalf("a viewer lists the templates: %v", err)
	}
	before := rowCount(t, deals.Id)
	if _, err := UseRowTemplate(ctx, deals.Id, huge.Id, RowInput{}, w.member); !IsReadOnly(err) {
		t.Fatalf("a viewer used a template: %v", err)
	}
	if n := rowCount(t, deals.Id); n != before {
		t.Fatalf("a viewer's use wrote %d rows", n-before)
	}

	// Deleted, it is gone from the list and can't be used; a table keeps 50.
	if _, err := DeleteRowTemplate(ctx, deals.Id, huge.Id, w.me); err != nil {
		t.Fatal(err)
	}
	if _, err := UseRowTemplate(ctx, deals.Id, huge.Id, RowInput{}, w.me); !IsRowTemplateNotFound(err) {
		t.Fatalf("a deleted template used: %v", err)
	}
	if _, err := DeleteRowTemplate(ctx, deals.Id, huge.Id, w.me); !IsRowTemplateNotFound(err) {
		t.Fatalf("a deleted template deleted again: %v", err)
	}
	for i := 1; i < maxRowTemplates; i++ {
		if _, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp(fmt.Sprintf("T%d", i))}, w.me); err != nil {
			t.Fatalf("template %d of %d: %v", i+1, maxRowTemplates, err)
		}
	}
	if _, err := CreateRowTemplate(ctx, deals.Id, RowTemplateInput{Name: strp("One too many")}, w.me); err != errRowTemplatesFull {
		t.Fatalf("template %d: %v", maxRowTemplates+1, err)
	}
	if list, err := ListRowTemplates(ctx, deals.Id, w.me); err != nil || len(list) != maxRowTemplates || list[0].Name != "Small deal" {
		t.Fatalf("the manager lists %d templates: %v", len(list), err)
	}
}

func rowCount(t *testing.T, table uuid.UUID) int {
	t.Helper()
	var n int
	if err := postgresInit.DBConn.SqlDB.QueryRowContext(context.Background(),
		`SELECT count(*) FROM data_table_rows WHERE table_id = $1 AND deleted_at IS NULL`, table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAnOutsiderGetsNothingOfATablesRowTemplates(t *testing.T) {
	w := newRelationWorld(t)
	ctx := w.ctx
	private, err := baseModel.Create(ctx, baseModel.Base{Id: uuid.New(), Name: "Finance", Visibility: tableAccess.BaseVisibilityPrivate,
		GeneralLevel: tableAccess.BaseLevelEdit, CreatedBy: w.me.UserID})
	if err != nil {
		t.Fatal(err)
	}
	mine, err := CreateTable(ctx, TableInput{Name: "Mine alone", Visibility: model.VisibilityPrivate}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	inPrivate, err := CreateTable(ctx, TableInput{Name: "Budget", Visibility: model.VisibilityWorkspace, BaseID: private.Id}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range []*model.DataTable{mine, inPrivate} {
		tpl, err := CreateRowTemplate(ctx, tb.Id, RowTemplateInput{Name: strp("Secret plan")}, w.me)
		if err != nil {
			t.Fatal(err)
		}
		before := rowCount(t, tb.Id)
		if out, err := ListRowTemplates(ctx, tb.Id, w.member); !IsForbidden(err) || out != nil {
			t.Errorf("%s: an outsider listed %d templates: %v", tb.Name, len(out), err)
		}
		if out, err := UseRowTemplate(ctx, tb.Id, tpl.Id, RowInput{}, w.member); !IsForbidden(err) || out != nil {
			t.Errorf("%s: an outsider used a template: %v", tb.Name, err)
		}
		if out, err := CreateRowTemplate(ctx, tb.Id, RowTemplateInput{Name: strp("Theirs")}, w.member); !IsForbidden(err) || out != nil {
			t.Errorf("%s: an outsider made a template: %v", tb.Name, err)
		}
		if out, err := UpdateRowTemplate(ctx, tb.Id, tpl.Id, RowTemplateInput{Name: strp("Renamed")}, w.member); !IsForbidden(err) || out != nil {
			t.Errorf("%s: an outsider changed a template: %v", tb.Name, err)
		}
		if out, err := DeleteRowTemplate(ctx, tb.Id, tpl.Id, w.member); !IsForbidden(err) || out != nil {
			t.Errorf("%s: an outsider deleted a template: %v", tb.Name, err)
		}
		if n := rowCount(t, tb.Id); n != before {
			t.Errorf("%s: an outsider's calls wrote %d rows", tb.Name, n-before)
		}
		if list, err := ListRowTemplates(ctx, tb.Id, w.me); err != nil || len(list) != 1 || list[0].Name != "Secret plan" {
			t.Errorf("%s: its maker lists %d templates after the outsider's calls: %v", tb.Name, len(list), err)
		}
	}
	// The owner's agent asked by the outsider (AlsoFor) gets nothing either.
	if _, err := ListRowTemplates(AlsoFor(ctx, w.member), inPrivate.Id, w.me); !IsForbidden(err) {
		t.Errorf("the owner's agent asked by an outsider listed the templates: %v", err)
	}
}
