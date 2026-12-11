package business

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// A base from a sentence, as its draft is read (no model is asked here): the
// model's tables, fields and rows by name become one import, private, its
// links two-way and its rows' links by the linked rows' first cells.

func draftJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return "Here you go:\n" + string(b)
}

func draftRowsOf(t *testing.T, tb ImportTable) []ImportRow {
	t.Helper()
	if tb.Rows == nil {
		return nil
	}
	var out []ImportRow
	if err := tb.Rows(func(p []ImportRow) error { out = append(out, p...); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func draftTableOf(t *testing.T, ib ImportBase, key string) ImportTable {
	t.Helper()
	for _, tb := range ib.Tables {
		if tb.Key == key {
			return tb
		}
	}
	t.Fatalf("no table %q among %d", key, len(ib.Tables))
	return ImportTable{}
}

func draftFieldNamed(t *testing.T, tb ImportTable, name string) ImportField {
	t.Helper()
	for _, f := range tb.Fields {
		if f.Name == name {
			return f
		}
	}
	t.Fatalf("%s has no field %q", tb.Name, name)
	return ImportField{}
}

type obj = map[string]any

func TestADraftedBaseIsPrivateLinkedTables(t *testing.T) {
	raw := draftJSON(t, obj{
		"name": "Sales", "icon": "💼", "description": "Deals and who they're with.",
		"tables": []any{
			obj{"name": "Deals", "fields": []any{
				obj{"name": "Deal", "type": "text"},
				obj{"name": "Stage", "type": "status", "options": []string{"Lead", "Won"}},
				obj{"name": "Owner", "type": "people"},
				obj{"name": "Weird", "type": "hologram"},
				obj{"name": "Company", "type": "link", "to": "companies"},
				obj{"name": "Region", "type": "link", "to": "Regions"}, // no such table: left out
			}, "rows": []any{
				obj{"Deal": "Pilot", "Stage": "Lead", "Company": []string{"NORTHWIND ", "Nobody Inc"}, "Region": []string{"EU"}},
				obj{"Deal": "Renewal", "Stage": "Won", "Company": "Lakeside"},
			}},
			obj{"name": "Companies", "fields": []any{
				obj{"name": "Company", "type": "text"},
				obj{"name": "Site", "type": "url"},
			}, "rows": []any{
				obj{"Company": "Northwind", "Site": "https://northwind.example.com"},
				obj{"Company": "Lakeside"},
			}},
			obj{"name": "Contacts", "fields": []any{
				obj{"name": "Works at", "type": "relation", "to": "Companies"},
				obj{"name": "Email", "type": "email"},
			}, "rows": []any{obj{"Works at": []string{"Lakeside", "lakeside"}, "Email": "tom@example.org"}}},
		},
	})
	d, err := parseDraftedBase(raw)
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "Sales" || d.Icon != "💼" || d.Description != "Deals and who they're with." {
		t.Fatalf("the base is %q %q %q", d.Name, d.Icon, d.Description)
	}
	ib := d.Import
	if !ib.Private || len(ib.Tables) != 3 || ib.KeysAreIDs || ib.Base != uuid.Nil {
		t.Fatalf("the import is private %v, %d tables, keys are ids %v, base %s", ib.Private, len(ib.Tables), ib.KeysAreIDs, ib.Base)
	}
	for _, tb := range ib.Tables {
		if !tb.Private {
			t.Fatalf("%s isn't private", tb.Name)
		}
	}
	deals, companies, contacts := draftTableOf(t, ib, "deals"), draftTableOf(t, ib, "companies"), draftTableOf(t, ib, "contacts")

	// Kinds: people are a person, an unknown kind is text, a status keeps its options.
	if f := draftFieldNamed(t, deals, "Owner"); f.Type != model.FieldPerson {
		t.Fatalf("people drafted as %s", f.Type)
	}
	if f := draftFieldNamed(t, deals, "Weird"); f.Type != model.FieldText {
		t.Fatalf("an unknown kind drafted as %s", f.Type)
	}
	if f := draftFieldNamed(t, deals, "Stage"); f.Type != model.FieldStatus || fmt.Sprint(f.Config["options"]) != "[map[label:Lead] map[label:Won]]" {
		t.Fatalf("a status drafted as %s %v", f.Type, f.Config)
	}
	for _, f := range deals.Fields {
		if f.Name == "Region" {
			t.Fatal("a link to a table the draft hasn't is made")
		}
	}

	// Links: two-way, paired with a back link made in the other table, named after this one.
	company := draftFieldNamed(t, deals, "Company")
	back := draftFieldNamed(t, companies, "Deals")
	if company.Type != model.FieldRelation || company.LinksTo != "companies" || company.Pair != back.Key ||
		back.Type != model.FieldRelation || back.LinksTo != "deals" || back.Pair != company.Key {
		t.Fatalf("Deals.Company %+v and Companies.Deals %+v aren't a pair", company, back)
	}
	// A table whose first field is a link gets a name field first.
	if contacts.Fields[0].Name != "Name" || contacts.Fields[0].Type != model.FieldText {
		t.Fatalf("Contacts' first field is %+v", contacts.Fields[0])
	}
	worksAt := draftFieldNamed(t, contacts, "Works at")
	if worksAt.LinksTo != "companies" || draftFieldNamed(t, companies, "Contacts").Pair != worksAt.Key {
		t.Fatalf("Contacts.Works at %+v has no pair in Companies", worksAt)
	}

	// Rows: cells by field key; links by the linked rows' first cells, case
	// and spaces ignored, once each; a name no row has is left out.
	dr := draftRowsOf(t, deals)
	if len(dr) != 2 || dr[0].Cells[draftFieldNamed(t, deals, "Deal").Key] != "Pilot" || dr[0].Cells[draftFieldNamed(t, deals, "Stage").Key] != "Lead" {
		t.Fatalf("Deals' rows are %+v", dr)
	}
	cr := draftRowsOf(t, companies)
	if len(cr) != 2 || cr[0].Key != "0" || cr[1].Key != "1" {
		t.Fatalf("Companies' rows are %+v", cr)
	}
	if got := dr[0].Links[company.Key]; len(got) != 1 || got[0] != "0" {
		t.Fatalf("Pilot links to %v, not Northwind alone", got)
	}
	if got := dr[1].Links[company.Key]; len(got) != 1 || got[0] != "1" {
		t.Fatalf("Renewal links to %v, not Lakeside", got)
	}
	if got := draftRowsOf(t, contacts)[0].Links[worksAt.Key]; len(got) != 1 || got[0] != "1" {
		t.Fatalf("Tom works at %v, not Lakeside once", got)
	}
	for _, r := range dr {
		if _, ok := r.Cells[company.Key]; ok {
			t.Fatal("a link's names are written as a cell")
		}
	}
}

func TestADraftThatIsNoLinkedBaseIsRefused(t *testing.T) {
	table := func(name string, fields ...any) obj { return obj{"name": name, "fields": fields} }
	text := func(name string) obj { return obj{"name": name, "type": "text"} }
	for name, tables := range map[string][]any{
		"one table":             {table("Deals", text("Deal"), obj{"name": "Company", "type": "link", "to": "Deals"})},
		"no link":               {table("Deals", text("Deal")), table("Companies", text("Company"))},
		"a link to no table":    {table("Deals", text("Deal"), obj{"name": "X", "type": "link", "to": "Nowhere"}), table("Companies", text("Company"))},
		"the same table twice":  {table("Deals", text("Deal"), obj{"name": "C", "type": "link", "to": "deals"}), table("DEALS", text("Deal"))},
		"a table with no field": {table("Deals", text("Deal"), obj{"name": "C", "type": "link", "to": "Companies"}), table("Companies")},
	} {
		if _, err := parseDraftedBase(draftJSON(t, obj{"name": "B", "tables": tables})); err == nil {
			t.Errorf("%s: drafted as a base", name)
		}
	}
	if _, err := parseDraftedBase("I can't help with that."); err == nil {
		t.Error("prose drafted as a base")
	}
}

func TestADraftedBaseKeepsItsCaps(t *testing.T) {
	var tables []any
	for i := 0; i < 6; i++ {
		var rows []any
		for r := 0; r < 12; r++ {
			rows = append(rows, obj{"Name": fmt.Sprintf("row %d", r), "Next": []string{"row 1"}})
		}
		tables = append(tables, obj{"name": fmt.Sprintf("T%d", i), "fields": []any{
			obj{"name": "Name", "type": "text"}, obj{"name": "Next", "type": "link", "to": fmt.Sprintf("T%d", (i+1)%6)},
		}, "rows": rows})
	}
	d, err := parseDraftedBase(draftJSON(t, obj{"name": strings.Repeat("n", 300), "icon": strings.Repeat("x", 65), "tables": tables}))
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(d.Name)) != maxNameLen || d.Icon != "" {
		t.Fatalf("the name is %d characters and the icon %q", len([]rune(d.Name)), d.Icon)
	}
	if len(d.Import.Tables) != maxDraftTables {
		t.Fatalf("%d tables", len(d.Import.Tables))
	}
	all := 0
	for i, tb := range d.Import.Tables {
		n := len(draftRowsOf(t, tb))
		if n > maxDraftTableRows {
			t.Fatalf("%s has %d rows", tb.Name, n)
		}
		all += n
		// T3's link goes to T4, which isn't among the four: left out.
		if i == 3 {
			for _, f := range tb.Fields {
				if f.Name == "Next" {
					t.Fatal("a link to a table left out is made")
				}
			}
		}
	}
	if all != maxDraftRows {
		t.Fatalf("%d rows in all", all)
	}
}
