package business

import (
	"context"
	"strings"
	"unicode/utf8"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/Base"
	"github.com/google/uuid"
)

// A base made from tables that come at once (airtable-17): a copy of a base
// (Duplicate), a template of OneCamp's, an import of an Airtable base or a
// spreadsheet, a base drafted from a sentence. Each is made through the one
// importer of every source (tableBusiness.ImportBaseAs), all or nothing, into
// a new base that is its maker's and private to them: they share it when
// they choose. A base that couldn't be filled goes with the tables the
// importer took back.

// DuplicateInput is a base's copy: with its rows or without, and its name
// ("<name> copy" when none is given).
type DuplicateInput struct {
	Name     string `json:"name"`
	WithRows bool   `json:"with_rows"`
}

// Made is a base made from tables that came at once, and what couldn't come.
type Made struct {
	Base   Item                       `json:"base"`
	Tables map[string]uuid.UUID       `json:"tables"`
	Rows   int                        `json:"rows"`
	Notes  []tableBusiness.ImportNote `json:"notes,omitempty"`
	// fields and rows are the import's ids by the source's keys, for a
	// source that reads them (ImportAsBase).
	fields, rows map[string]uuid.UUID
}

// Duplicate copies base id for a member who opens it: the tables they open
// in it (never one they don't), with their fields, links among them,
// rollups, formulas, the views they see and, when asked, the rows (at most
// tableBusiness.MaxCopyRows in all), into a new base that is theirs, private.
func Duplicate(ctx context.Context, id uuid.UUID, in DuplicateInput, actor tableBusiness.Actor) (*Made, error) {
	if actor.UserID == uuid.Nil {
		return nil, errNotMember
	}
	b, err := opened(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	tables, err := tableBusiness.TablesInBase(ctx, id, actor)
	if err != nil {
		return nil, tooBig(err, "a copy takes")
	}
	ib, err := tableBusiness.CopyOfTables(ctx, tables, in.WithRows, actor)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = baseName(b.Name+" copy", "Base copy")
	}
	into := Input{Name: name}
	if b.Description != nil {
		into.Description = *b.Description
	}
	if b.Icon != nil {
		into.Icon = *b.Icon
	}
	return importInto(ctx, into, ib, actor)
}

// ImportAsBase is tableBusiness.ImportBaseAs, in a base of its own when the
// source makes two tables or more and names no base: named as the source
// calls itself, the importer's, private. One table, or tables into a base
// named, are made as ImportBaseAs makes them.
func ImportAsBase(ctx context.Context, actor tableBusiness.Actor, ib tableBusiness.ImportBase) (*tableBusiness.ImportedBase, error) {
	return importAsBase(ctx, actor, ib, tableAccess.BaseVisibilityPrivate)
}

// ImportAsWorkspaceBase is ImportAsBase in a base shown to the workspace,
// whose members add tables to it: tables made for a team (a template's
// tables with the project and channel around them), which a private base
// would close to the team its channel links them to.
func ImportAsWorkspaceBase(ctx context.Context, actor tableBusiness.Actor, ib tableBusiness.ImportBase) (*tableBusiness.ImportedBase, error) {
	return importAsBase(ctx, actor, ib, tableAccess.BaseVisibilityWorkspace)
}

func importAsBase(ctx context.Context, actor tableBusiness.Actor, ib tableBusiness.ImportBase, visibility string) (*tableBusiness.ImportedBase, error) {
	made := 0
	for _, t := range ib.Tables {
		if t.Into == uuid.Nil {
			made++
		}
	}
	if made < 2 || ib.Base != uuid.Nil {
		return tableBusiness.ImportBaseAs(ctx, actor, ib)
	}
	m, err := importInto(ctx, Input{Name: baseName(ib.Name, "Imported base"), Visibility: visibility}, ib, actor)
	if err != nil {
		return nil, err
	}
	return &tableBusiness.ImportedBase{Base: m.Base.Id, Tables: m.Tables, RowsMade: m.Rows, Notes: m.Notes,
		Fields: m.fields, Rows: m.rows}, nil
}

// importInto makes base in for actor (private unless in shows it to the
// workspace), and ib's tables in it. When the import fails, it took back its
// tables, and the base goes too.
func importInto(ctx context.Context, in Input, ib tableBusiness.ImportBase, actor tableBusiness.Actor) (*Made, error) {
	it, err := Create(ctx, in, actor)
	if err != nil {
		return nil, err
	}
	ib.Base = it.Id
	out, err := tableBusiness.ImportBaseAs(ctx, actor, ib)
	if err != nil {
		if _, derr := model.SoftDelete(context.WithoutCancel(ctx), it.Id, actor.UserID); derr != nil {
			helpers.LogErrorWithContext(ctx, "base: base %s couldn't be taken back after its import failed: %v", it.Id, derr)
		}
		return nil, err
	}
	it.Tables = len(out.Tables)
	return &Made{Base: *it, Tables: out.Tables, Rows: out.RowsMade, Notes: out.Notes, fields: out.Fields, rows: out.Rows}, nil
}

// baseName is s as a base's name: valid text without NULs, trimmed, at most
// maxNameLen characters; none when nothing is left.
func baseName(s, none string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", ""))
	if s == "" {
		return none
	}
	if utf8.RuneCountInString(s) > maxNameLen {
		s = strings.TrimSpace(string([]rune(s)[:maxNameLen]))
	}
	return s
}
