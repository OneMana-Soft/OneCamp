package business

// A base from a sentence (airtable-17, tables B15): the model drafts two to
// four tables that link to each other, with a few example rows, and the draft
// becomes ONE ImportBase, made by the one importer of every source (business/
// Base Generate puts it in a new base, the asker's, private). As with one
// table (GenerateTable), the model never sees or invents ids: its tables and
// fields are keyed by their names, a link names the table it goes to, and a
// row names the rows it links to by their first column; the importer makes
// the ids. This file asks no AI package itself: the AI edition's tableDraft.go
// sets askModel, so the edition built without AI carries this file as it is,
// and its answer is that the AI is off.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

const (
	// A drafted base is minDraftTables to maxDraftTables tables (the rest of
	// a longer answer is left out), with at most maxDraftTableRows example
	// rows each and maxDraftRows in all, in the tables' order.
	minDraftTables    = 2
	maxDraftTables    = 4
	maxDraftTableRows = 8
	maxDraftRows      = 25
)

// linkKinds are the words a model may give a link's kind in.
var linkKinds = map[string]bool{"link": true, "links": true, model.FieldRelation: true}

// draftField is a column a model drafted, as a field is made: of a kind the
// app has (any other is text), people as a person (people are members by
// their ids, which a draft can't know: names it writes stay text), and with
// its options when its kind has them. No name, no field.
func draftField(name, kind string, options []string, at int) (FieldInput, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return FieldInput{}, false
	}
	kind = strings.TrimSpace(kind)
	if !fieldTypes.Kinds.Valid(kind) {
		kind = model.FieldText
	}
	if kind == model.FieldPeople {
		kind = model.FieldPerson
	}
	cfg := map[string]interface{}{}
	if k, _ := fieldTypes.Kinds.Lookup(kind); k.HasOptions && len(options) > 0 {
		opts := make([]map[string]interface{}, 0, len(options))
		for _, o := range options {
			if o = strings.TrimSpace(o); o != "" {
				opts = append(opts, map[string]interface{}{"label": o})
			}
		}
		cfg["options"] = opts
	}
	return FieldInput{Name: name, Type: kind, Config: cfg, Position: float64(at)}, true
}

// draftAsk is one drafting's question to the model: what it drafts (for its
// refusal's words), the system prompt, the person's ask, the workspace
// context it may ground in, its answer's size, and the check an answer
// passes (one retry when it doesn't).
type draftAsk struct {
	what, system, ask, workspaceContext string
	maxTokens                           int
	valid                               func(string) bool
}

// askModel asks the asker's model for a draft: askDraft, set by the AI
// edition's tableDraft.go; nil in the edition built without AI, where a base
// from a sentence answers that the AI is off (errAIOff).
var askModel func(ctx context.Context, actor Actor, d draftAsk) (string, error)

// draftedBase is the model's answer for a base.
type draftedBase struct {
	Name        string         `json:"name"`
	Icon        string         `json:"icon"`
	Description string         `json:"description"`
	Tables      []draftedTable `json:"tables"`
}

type draftedTable struct {
	Name        string `json:"name"`
	Icon        string `json:"icon"`
	Description string `json:"description"`
	Fields      []struct {
		Name    string   `json:"name"`
		Type    string   `json:"type"`
		Options []string `json:"options"`
		// To is the table a link goes to, by its name.
		To string `json:"to"`
	} `json:"fields"`
	// Rows are keyed by column name; a link's value is the first column of
	// each row it links to (one, or a list).
	Rows []map[string]any `json:"rows"`
}

// DraftedBase is a base the model drafted: its name, icon and description,
// and its tables as one import (business/Base Generate makes them).
type DraftedBase struct {
	Name, Icon, Description string
	Import                  ImportBase
}

// DraftBase asks the asker's model for a base that answers prompt (2 to 4
// linked tables, a few example rows each), grounded in workspaceContext (the
// asker's RAG context, content they can read), and returns it as one import:
// each table private to the asker (the draft can quote what only they read),
// its rows the AI's (AIWriteKind), made by business/Base Generate. Errors are
// the person's words, as GenerateTable's.
func DraftBase(ctx context.Context, actor Actor, prompt, workspaceContext string) (*DraftedBase, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("describe the base you want")
	}
	if len(prompt) > 2000 {
		prompt = prompt[:2000]
	}
	if askModel == nil {
		return nil, errAIOff
	}
	out, err := askModel(ctx, actor, draftAsk{
		what: "the base", system: baseGenSystemPrompt(), ask: "Describe the base:\n" + prompt,
		workspaceContext: workspaceContext, maxTokens: 3000,
		valid: func(s string) bool { _, e := parseDraftedBase(s); return e == nil },
	})
	if err != nil {
		return nil, err
	}
	g, err := parseDraftedBase(out)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "DraftBase parse err: %v (raw=%.300s)", err, out)
		return nil, fmt.Errorf("could not understand that; try describing it differently")
	}
	return g, nil
}

// parseDraftedBase reads a model's answer as a base: its JSON object mapped
// by importOfDraft, refused when it holds fewer than two tables or no link
// between them (ChatJSONWithRetry then asks once more).
func parseDraftedBase(raw string) (*DraftedBase, error) {
	js := helpers.ExtractJSON(raw, '{')
	if js == "" {
		return nil, fmt.Errorf("no JSON object found")
	}
	var g draftedBase
	if err := json.Unmarshal([]byte(js), &g); err != nil {
		return nil, err
	}
	ib, err := importOfDraft(&g)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(g.Name)
	if r := []rune(name); len(r) > maxNameLen {
		name = string(r[:maxNameLen])
	}
	icon := strings.TrimSpace(g.Icon)
	if len(icon) > 64 {
		icon = ""
	}
	return &DraftedBase{Name: name, Icon: icon, Description: strings.TrimSpace(g.Description), Import: ib}, nil
}

// draftTable is a table of a draft as it is mapped: its import, its fields'
// keys by their names (lower case; a drafted field's key is "f/" and its
// name, one made here "x/...", so the two never meet), and its rows' keys by
// their first cell (rowName).
type draftTable struct {
	in     *draftedTable
	out    ImportTable
	fields map[string]string
	named  map[string]string
}

// importOfDraft maps a drafted base to the import that makes it. Pure.
//
//   - Tables: the first maxDraftTables with a name no earlier one has (case
//     ignored) and a field; each keyed by its name in lower case, private.
//   - Fields: draftField's kinds; a link (link/relation) goes to another of
//     the tables by name, else it is left out; a table whose first field is
//     a link gets a "Name" text field first (the first is the name field).
//     Each link is two-way: paired with a link of the other table back to
//     this one, else with one made for it there, named after this table.
//   - Rows: maxDraftTableRows a table, maxDraftRows in all; cells by column
//     name; a link's value names rows of the linked table by their first
//     cell, and one naming none is left out.
//
// Fewer than minDraftTables tables, or no link among them, is an error.
func importOfDraft(g *draftedBase) (ImportBase, error) {
	var tables []*draftTable
	byName := map[string]*draftTable{}
	for i := range g.Tables {
		if len(tables) == maxDraftTables {
			break
		}
		in := &g.Tables[i]
		key := strings.ToLower(strings.TrimSpace(in.Name))
		if key == "" || byName[key] != nil || len(in.Fields) == 0 {
			continue
		}
		t := &draftTable{in: in, fields: map[string]string{}, named: map[string]string{},
			out: ImportTable{Key: key, Name: strings.TrimSpace(in.Name), Description: strings.TrimSpace(in.Description), Icon: strings.TrimSpace(in.Icon), Private: true}}
		tables = append(tables, t)
		byName[key] = t
	}
	links := 0
	for _, t := range tables {
		for i, f := range t.in.Fields {
			name := strings.TrimSpace(f.Name)
			key := strings.ToLower(name)
			if key == "" || t.fields[key] != "" {
				continue
			}
			fkey := "f/" + key
			var field ImportField
			if linkKinds[strings.ToLower(strings.TrimSpace(f.Type))] {
				to := byName[strings.ToLower(strings.TrimSpace(f.To))]
				if to == nil || to == t {
					continue
				}
				field = ImportField{Key: fkey, Name: name, Type: model.FieldRelation, LinksTo: to.out.Key}
				links++
			} else {
				in, ok := draftField(name, f.Type, f.Options, i)
				if !ok {
					continue
				}
				field = ImportField{Key: fkey, Name: in.Name, Type: in.Type, Config: in.Config}
			}
			if len(t.out.Fields) == 0 && field.Type == model.FieldRelation {
				t.out.Fields = append(t.out.Fields, ImportField{Key: "x/name", Name: "Name", Type: model.FieldText})
			}
			t.fields[key] = fkey
			t.out.Fields = append(t.out.Fields, field)
		}
	}
	if len(tables) < minDraftTables {
		return ImportBase{}, fmt.Errorf("a base needs %d tables at least, and the draft has %d", minDraftTables, len(tables))
	}
	if links == 0 {
		return ImportBase{}, fmt.Errorf("the draft's tables don't link to each other")
	}
	pairLinks(tables, byName)
	draftRows(tables, byName)
	out := ImportBase{Private: true, Name: strings.TrimSpace(g.Name)}
	for _, t := range tables {
		out.Tables = append(out.Tables, t.out)
	}
	return out, nil
}

// pairLinks makes each link two-way: with the first link of the table it
// goes to that goes back and has no pair yet, else with one added there for
// it, named after its table (a name no field of that table has).
func pairLinks(tables []*draftTable, byName map[string]*draftTable) {
	for _, t := range tables {
		for i := range t.out.Fields {
			f := &t.out.Fields[i]
			if f.Type != model.FieldRelation || f.Pair != "" {
				continue
			}
			other := byName[f.LinksTo]
			back := -1
			for j, g := range other.out.Fields {
				if g.Type == model.FieldRelation && g.LinksTo == t.out.Key && g.Pair == "" {
					back = j
					break
				}
			}
			if back < 0 {
				seen := map[string]bool{}
				for _, g := range other.out.Fields {
					seen[strings.ToLower(g.Name)] = true
				}
				name := helpers.UniqueName(t.out.Name, seen)
				key := "x/back/" + t.out.Key + "/" + f.Key
				other.out.Fields = append(other.out.Fields, ImportField{Key: key, Name: name, Type: model.FieldRelation, LinksTo: t.out.Key})
				back = len(other.out.Fields) - 1
			}
			other.out.Fields[back].Pair = f.Key
			f.Pair = other.out.Fields[back].Key
		}
	}
}

// draftRows takes each table's example rows, within the caps, keyed by their
// place, then their cells and links (a link names rows of the linked table by
// their first cell, once every table's rows are known).
func draftRows(tables []*draftTable, byName map[string]*draftTable) {
	type kept struct {
		t   *draftTable
		raw map[string]any
		key string
	}
	var rows []kept
	for _, t := range tables {
		first := t.out.Fields[0].Key
		for i, raw := range t.in.Rows {
			if i == maxDraftTableRows || len(rows) == maxDraftRows {
				break
			}
			key := strconv.Itoa(i)
			for col, v := range raw {
				if t.fields[strings.ToLower(strings.TrimSpace(col))] == first {
					if s := rowName(fmt.Sprint(v)); s != "" && t.named[s] == "" {
						t.named[s] = key
					}
				}
			}
			rows = append(rows, kept{t, raw, key})
		}
	}
	made := map[*draftTable][]ImportRow{}
	for _, r := range rows {
		row := ImportRow{Key: r.key, Cells: map[string]any{}}
		for col, v := range r.raw {
			key := r.t.fields[strings.ToLower(strings.TrimSpace(col))]
			f := draftFieldOf(r.t.out.Fields, key)
			if f == nil {
				continue
			}
			if f.Type != model.FieldRelation {
				row.Cells[key] = v
				continue
			}
			for _, name := range namesOf(v) {
				if to := byName[f.LinksTo].named[rowName(name)]; to != "" && !slices.Contains(row.Links[key], to) {
					if row.Links == nil {
						row.Links = map[string][]string{}
					}
					row.Links[key] = append(row.Links[key], to)
				}
			}
		}
		made[r.t] = append(made[r.t], row)
	}
	for _, t := range tables {
		if rows := made[t]; len(rows) > 0 {
			t.out.Rows = func(page func([]ImportRow) error) error { return page(rows) }
		}
	}
}

func draftFieldOf(fields []ImportField, key string) *ImportField {
	if key == "" {
		return nil
	}
	for i := range fields {
		if fields[i].Key == key {
			return &fields[i]
		}
	}
	return nil
}

// rowName is a row's first cell as a link names it: case and the spaces
// around it ignored.
func rowName(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// namesOf is a link cell's names: one, or a list of them.
func namesOf(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func baseGenSystemPrompt() string {
	return strings.Join([]string{
		"You design a small database (a base) of 2 to 4 linked tables from a plain-English description. Output ONLY a single JSON object, no prose.",
		"",
		"Schema:",
		"{",
		"  \"name\": short base title,",
		"  \"icon\": a single emoji that fits the base,",
		"  \"description\": one short sentence,",
		"  \"tables\": array of 2 to 4 tables, each {",
		"    \"name\": the table's title (unique), \"icon\": a single emoji, \"description\": one short sentence,",
		"    \"fields\": array of columns, each {\"name\": string, \"type\": one of text|long_text|number|select|multi_select|status|date|checkbox|url|email|phone|person|rating|link, \"options\": array of strings (ONLY for select/multi_select/status), \"to\": the NAME of another table (ONLY for link)},",
		"    \"rows\": array of up to 6 example rows; each row is an object keyed by COLUMN NAME",
		"  }",
		"}",
		"",
		"RULES:",
		"1. Each table's first column is a human-readable 'Name'/'Title' text column, unique per row.",
		"2. Link the tables: at least one link column, from a table to another (e.g. Deals.Company -> Companies). A link column's value in a row is an array of the FIRST-column values of the rows it links to in the other table.",
		"3. Pick 3-6 useful columns per table with the most appropriate types. Use select/multi_select (with options) for categories, status (with options from not started to done) for a stage of work, date for dates (YYYY-MM-DD), checkbox for yes/no, number for quantities, rating for a score from 1 to 5.",
		"4. Row values must match their column type: number -> a number, checkbox -> true/false, date -> \"YYYY-MM-DD\", select and status -> one of its options, multi_select -> array of its options, rating -> a whole number from 1 to 5, link -> array of names.",
		"5. If workspace context is provided and the description refers to existing work, derive the example rows from that real content. If it is not relevant, ignore it and use plausible examples.",
		"6. Do NOT invent ids or reference external systems. Output a single valid JSON object and nothing else.",
	}, "\n")
}
