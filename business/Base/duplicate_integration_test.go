//go:build integration

package business

// A base's copy (airtable-17): it holds only the tables its maker opens, its
// links among them (never to a table left behind), its rollups, formulas and
// views, its rows when asked, in a new base that is the maker's, private;
// an outsider copies nothing.

import (
	"encoding/json"
	"strings"
	"testing"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// filledBase is a workspace base of the owner's: Deals linking to
// Companies (both shown to the workspace), a rollup and a formula over them,
// a board, two linked rows, and Secret, the owner's private table, which
// Deals links to.
func (w *world) filledBase() (*Item, map[string]uuid.UUID, *tableModel.DataTable) {
	w.t.Helper()
	b, err := Create(w.ctx, Input{Name: "Sales", Visibility: "workspace"}, w.owner)
	if err != nil {
		w.t.Fatal(err)
	}
	rows := func(rs ...tableBusiness.ImportRow) func(func([]tableBusiness.ImportRow) error) error {
		return func(page func([]tableBusiness.ImportRow) error) error { return page(rs) }
	}
	made, err := tableBusiness.ImportBaseAs(w.ctx, w.owner, tableBusiness.ImportBase{Base: b.Id, Tables: []tableBusiness.ImportTable{
		{Key: "deals", Name: "Deals", Fields: []tableBusiness.ImportField{
			{Key: "name", Name: "Deal", Type: tableModel.FieldText},
			{Key: "stage", Name: "Stage", Type: tableModel.FieldSelect, Config: map[string]any{"options": []any{map[string]any{"label": "Open"}, map[string]any{"label": "Won"}}}},
			{Key: "value", Name: "Value", Type: tableModel.FieldNumber},
			{Key: "company", Name: "Company", Type: tableModel.FieldRelation, LinksTo: "companies", Pair: "deals"},
			{Key: "double", Name: "Double", Type: tableModel.FieldFormula, Formula: "{Value} * 2"},
		}, Views: []tableBusiness.ImportView{{Name: "Pipeline", Type: "board", GroupBy: "stage"}},
			Rows: rows(tableBusiness.ImportRow{Key: "d1", Cells: map[string]any{"name": "Big deal", "stage": "Open", "value": 21}, Links: map[string][]string{"company": {"c1"}}})},
		{Key: "companies", Name: "Companies", Fields: []tableBusiness.ImportField{
			{Key: "name", Name: "Company", Type: tableModel.FieldText},
			{Key: "deals", Name: "Deals", Type: tableModel.FieldRelation, LinksTo: "deals", Pair: "company"},
			{Key: "count", Name: "Deal count", Type: tableModel.FieldRollup, Through: "deals", Of: "name", Aggregate: "count"},
		}, Rows: rows(tableBusiness.ImportRow{Key: "c1", Cells: map[string]any{"name": "Acme"}})},
	}})
	if err != nil {
		w.t.Fatalf("fill the base: %v", err)
	}
	secret := w.table("Secret", tableModel.VisibilityPrivate, b.Id, w.owner)
	if _, err := tableBusiness.CreateField(w.ctx, made.Tables["deals"], tableBusiness.FieldInput{Name: "Secret link", Type: tableModel.FieldRelation,
		Config: map[string]any{"relation_target": "table", "table_id": secret.Id.String()}}, w.owner); err != nil {
		w.t.Fatalf("link to the secret table: %v", err)
	}
	w.row(secret, w.owner, "salaries")
	return b, made.Tables, secret
}

func TestADuplicateHoldsOnlyWhatItsMakerOpens(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, tables, secret := w.filledBase()

	cp, err := Duplicate(ctx, b.Id, DuplicateInput{WithRows: true}, w.member)
	if err != nil {
		t.Fatalf("duplicate: %v", err)
	}
	if cp.Base.Id == b.Id || cp.Base.Visibility != "private" || !cp.Base.Mine || cp.Base.Name != "Sales copy" {
		t.Fatalf("the copy is %+v, want the member's own private Sales copy", cp.Base)
	}
	if len(cp.Tables) != 2 || cp.Tables[secret.Id.String()] != uuid.Nil {
		t.Fatalf("the copy holds %v: want Deals and Companies, never Secret", cp.Tables)
	}
	left := false
	for _, n := range cp.Notes {
		left = left || n.Code == "LINK_LEFT_OUT"
		if n.Table == secret.Id.String() {
			t.Fatalf("a note names the table the member doesn't open: %+v", n)
		}
	}
	if !left {
		t.Fatalf("the link to Secret wasn't said to be left out: %+v", cp.Notes)
	}
	home, err := Get(ctx, cp.Base.Id, w.member)
	if err != nil || len(home.TableList) != 2 {
		t.Fatalf("the member opens %v of their copy: %v", home, err)
	}
	for _, tb := range home.TableList {
		if tb.BaseID != cp.Base.Id || tb.CreatedBy != w.member.UserID {
			t.Fatalf("copied table %s is in %s by %s", tb.Name, tb.BaseID, tb.CreatedBy)
		}
	}

	// The copy's deal links to the copy's company, and its rollup and
	// formula read the copy's own fields.
	deals, companies := cp.Tables[tables["deals"].String()], cp.Tables[tables["companies"].String()]
	rows, err := tableBusiness.ListRows(ctx, companies, w.member, 10, 0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the copy's companies: %v %v", rows, err)
	}
	fields, _ := tableModel.ListFields(ctx, companies)
	cells := map[string]any{}
	_ = json.Unmarshal([]byte(rows[0].Values), &cells)
	for _, f := range fields {
		if f.Name == "Deal count" && cells[f.Id.String()] != float64(1) {
			t.Fatalf("the copy's rollup reads %v, want 1 (its own deal): %s", cells[f.Id.String()], rows[0].Values)
		}
	}
	drows, err := tableBusiness.ListRows(ctx, deals, w.member, 10, 0)
	if err != nil || len(drows) != 1 {
		t.Fatalf("the copy's deals: %v %v", drows, err)
	}
	dfields, _ := tableModel.ListFields(ctx, deals)
	dcells := map[string]any{}
	_ = json.Unmarshal([]byte(drows[0].Values), &dcells)
	for _, f := range dfields {
		switch f.Name {
		case "Double":
			if dcells[f.Id.String()] != float64(42) {
				t.Fatalf("the copy's formula reads %v, want 42", dcells[f.Id.String()])
			}
		case "Secret link":
			t.Fatal("the copy kept a link to a table its maker doesn't open")
		}
	}
	views, _ := tableModel.ListViews(ctx, deals, w.member.UserID)
	board := false
	for _, v := range views {
		if v.Type == "board" {
			board = true
			for _, f := range dfields {
				if f.Name == "Stage" && !strings.Contains(v.Config, f.Id.String()) {
					t.Fatalf("the copy's board groups by %s, not its own Stage %s", v.Config, f.Id)
				}
			}
		}
	}
	if !board {
		t.Fatalf("the board wasn't copied: %v", views)
	}

	// The copy is the member's alone, and the original is as it was.
	if _, err := Get(ctx, cp.Base.Id, w.other); !tableBusiness.IsBaseNotFound(err) {
		t.Fatalf("an outsider opens the member's copy: %v", err)
	}
	if orig, err := Get(ctx, b.Id, w.owner); err != nil || len(orig.TableList) != 3 {
		t.Fatalf("the original holds %v after the copy: %v", orig, err)
	}

	// The owner's copy holds Secret too: they open it.
	own, err := Duplicate(ctx, b.Id, DuplicateInput{Name: "Mine"}, w.owner)
	if err != nil || len(own.Tables) != 3 || own.Rows != 0 {
		t.Fatalf("the owner's copy without rows: %+v %v", own, err)
	}
}

func TestAnOutsiderDuplicatesNothing(t *testing.T) {
	w := newWorld(t)
	b, err := Create(w.ctx, Input{Name: "Payroll"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	w.table("Salaries", tableModel.VisibilityWorkspace, b.Id, w.owner)
	if _, err := Duplicate(w.ctx, b.Id, DuplicateInput{WithRows: true}, w.other); !tableBusiness.IsBaseNotFound(err) {
		t.Fatalf("an outsider's copy of a private base: %v, want its 404", err)
	}
	if _, err := Duplicate(w.ctx, uuid.New(), DuplicateInput{}, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Fatalf("a copy of no base: %v", err)
	}
	list, err := List(w.ctx, w.other)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list {
		if it.Name == "Payroll copy" {
			t.Fatal("a refused copy left a base behind")
		}
	}
}
