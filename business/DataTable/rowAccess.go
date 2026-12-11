package business

// The Access Resolver's "table_row" (tableAccess.KindTableRow): a row is
// decided by its table, by today's rule (tableKind, day0.go), until Table
// Access (#66, A5) adds rules of its own for rows; a row in the trash is open
// to nobody outside it, with Was saying what they had. Threads on a row
// (business/TableComments) and notices about one ask it by the row's id alone,
// and that id is never trusted beyond naming a row: the row's own table
// decides, never a table the asker names.
//
// RowTitles names rows for a caller that has decided first who may open them
// (a notice, the inbox): a row as its links name it, and its table's name.
// ReadableRowTitles decides and names at once, from one read of the rows and
// their tables (a search's page).

import (
	"context"
	"strings"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	formula "github.com/akashc777/OneCamp/business/Formula"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

func init() {
	accessBusiness.RegisterKind(tableAccess.KindTableRow, rowKind{})
	notificationBusiness.RegisterReaders(notificationBusiness.AboutTable, RowReadersOfMany)
}

// Seams for tests: where rows' tables, tables, fields and cells, the edit
// grants and people's accounts, and the tables' edit rules (asked before a
// write: a row's page) are read.
var (
	rowHomes          = model.RowHomes
	tablesByIDs       = model.TablesByIDs
	fieldsOf          = model.ListFields
	fieldsOfTables    = model.FieldsOfTables
	cellsOfMany       = model.CellsOfMany
	editGrantsAmong   = model.EditGrantsAmong
	rowAccounts       = userDomain.ActiveAdminFlags
	editRulesOfTables = model.EditRulesOfTables
)

// rowKind is the Access Resolver's "table_row".
type rowKind struct{}

func (rowKind) DecideMany(ctx context.Context, who accessBusiness.Subject, ids []string) (map[string]accessBusiness.Decision, error) {
	user, _ := uuid.Parse(who.UserUUID)
	a := Actor{UserID: user, IsAdmin: who.Admin}
	each, read, err := decideRows(ctx, ids, []Actor{a})
	if err != nil {
		return nil, err
	}
	if err := pagesRuled(ctx, read.tables, a, read.homes, read.asked, each[user]); err != nil {
		return nil, err
	}
	return each[user], nil
}

// rowsRead is what decideRows read to decide: the rows' tables, their homes
// and each row's id as asked. DecideMany hands it to pagesRuled, so a row's
// page is ruled without reading the rows or their tables again.
type rowsRead struct {
	tables []*model.DataTable
	homes  map[uuid.UUID]model.RowHome
	asked  map[uuid.UUID]string
}

// decideRows is the "table_row" rule for each of actors (by user id) on each
// of ids (keyed as given): a row decided by its own table (decideTablesForEach)
// and rowDecision for one in the trash; a row, or a row whose table, isn't
// there is left out. One read of the rows' homes, one of their tables, and
// decideTablesForEach's one of the grants, however many rows and actors; what
// it read comes back beside the decisions (rowsRead), never read again.
func decideRows(ctx context.Context, ids []string, actors []Actor) (map[uuid.UUID]map[string]accessBusiness.Decision, rowsRead, error) {
	asked := make(map[uuid.UUID]string, len(ids))
	wanted := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if parsed, err := uuid.Parse(id); err == nil {
			if _, dup := asked[parsed]; !dup {
				wanted = append(wanted, parsed)
			}
			asked[parsed] = id
		}
	}
	homes, err := rowHomes(ctx, wanted)
	if err != nil {
		return nil, rowsRead{}, err
	}
	tableIDs := make([]uuid.UUID, 0, len(homes))
	seen := map[uuid.UUID]bool{}
	for _, h := range homes {
		if !seen[h.Table] {
			seen[h.Table] = true
			tableIDs = append(tableIDs, h.Table)
		}
	}
	tables, err := tablesByIDs(ctx, tableIDs)
	if err != nil {
		return nil, rowsRead{}, err
	}
	byActor, err := decideTablesForEach(ctx, tables, actors)
	if err != nil {
		return nil, rowsRead{}, err
	}
	out := make(map[uuid.UUID]map[string]accessBusiness.Decision, len(actors))
	for _, a := range actors {
		mine := make(map[string]accessBusiness.Decision, len(homes))
		for id, h := range homes {
			if d, ok := byActor[a.UserID][h.Table]; ok { // its table isn't there: no row either
				mine[asked[id]] = rowDecision(d, h.Deleted)
			}
		}
		out[a.UserID] = mine
	}
	return out, rowsRead{tables: tables, homes: homes, asked: asked}, nil
}

// RowReadersOfMany answers, for each row (by uuid, keyed as given), which of
// the people named (by uuid, as given) may open it now, as the "table_row"
// kind decides for each of them (decideRows): an admin as an admin (who opens
// private tables), nobody whose account is gone, and nobody on a row or a
// table in the trash, or not there. One read of the people's accounts and
// decideRows' reads, however many rows and people. A row's thread notices ask
// it at the comment (business/TableComments), and the send-time re-check of
// their emails asks it again (business/Notification, handed it below).
func RowReadersOfMany(ctx context.Context, people map[string][]string) (map[string]map[string]bool, error) {
	return rowReaders(ctx, people, false)
}

// RowReadersOfManyAsWere is RowReadersOfMany for rows as they were before they
// went to the trash: who could open each just before it was deleted (the
// decision's Was), so a row's followers hear it was deleted
// (business/TableComments). A live row answers as RowReadersOfMany does.
func RowReadersOfManyAsWere(ctx context.Context, people map[string][]string) (map[string]map[string]bool, error) {
	return rowReaders(ctx, people, true)
}

// rowReaders is RowReadersOfMany, and with were, its rows as they were before
// the trash.
func rowReaders(ctx context.Context, people map[string][]string, were bool) (map[string]map[string]bool, error) {
	out := make(map[string]map[string]bool, len(people))
	rows := make([]string, 0, len(people))
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for row, who := range people {
		rows = append(rows, row)
		out[row] = map[string]bool{}
		for _, p := range who {
			if id, err := uuid.Parse(p); err == nil && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	admin, err := rowAccounts(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(admin) == 0 {
		return out, nil // nobody with a live account: nothing more to read
	}
	actors := make([]Actor, 0, len(admin))
	for id, isAdmin := range admin {
		actors = append(actors, Actor{UserID: id, IsAdmin: isAdmin})
	}
	// Readers ask View only: pagesRuled never caps a row below Comment, so a
	// row rule can't change who reads; its rules aren't read here.
	decided, _, err := decideRows(ctx, rows, actors)
	if err != nil {
		return nil, err
	}
	for row, who := range people {
		for _, p := range who {
			id, err := uuid.Parse(p)
			if err != nil {
				continue
			}
			d, ok := decided[id][row]
			switch {
			case !ok:
			case !d.Deleted && d.Level >= accessBusiness.LevelView:
				out[row][p] = true
			case were && d.Deleted && d.Was >= accessBusiness.LevelView:
				out[row][p] = true
			}
		}
	}
	return out, nil
}

// pagesRuled caps at Comment each row in out whose table's row rule leaves it
// to others than a (asked of its page, rowPageEdit): a row's page is the
// row's, so they read it and comment, but never make or edit it. One read of
// the rules of all the tables and, for row rules, one of their rows' owners
// (tablesRefusedCells), for the rows a decides at Edit or more, however many
// tables and rows; nothing for the tables a manages.
func pagesRuled(ctx context.Context, tables []*model.DataTable, a Actor, homes map[uuid.UUID]model.RowHome, asked map[uuid.UUID]string, out map[string]accessBusiness.Decision) error {
	byTable := map[uuid.UUID][]model.Change{}
	for id, h := range homes {
		if d, ok := out[asked[id]]; ok && !d.Deleted && d.Level >= accessBusiness.LevelEdit {
			byTable[h.Table] = append(byTable[h.Table], model.Change{Row: id, Field: rowPageEdit})
		}
	}
	var cells []tableCells
	for _, t := range tables {
		if changes := byTable[t.Id]; len(changes) > 0 {
			cells = append(cells, tableCells{t: t, changes: changes})
		}
	}
	if len(cells) == 0 {
		return nil
	}
	refused, err := tablesRefusedCells(ctx, a, cells)
	if err != nil {
		return err
	}
	for i, k := range cells {
		for j, c := range k.changes {
			if refused[i][j] {
				d := out[asked[c.Row]]
				d.Level, d.Unlocked = min(d.Level, accessBusiness.LevelComment), min(d.Unlocked, accessBusiness.LevelComment)
				out[asked[c.Row]] = d
			}
		}
	}
	return nil
}

// rowDecision is a row's decision from its table's: the table's, unless the
// row is in the trash, which is open to nobody outside it. Pure.
func rowDecision(table accessBusiness.Decision, deleted bool) accessBusiness.Decision {
	if !deleted || table.Deleted {
		return table
	}
	d := table
	d.Was, d.Level, d.Unlocked, d.Deleted, d.Reasons = table.Level, accessBusiness.LevelNone, accessBusiness.LevelNone, true, nil
	return d
}

// RowTitle is a row as a notice names it.
type RowTitle struct {
	Table     uuid.UUID
	TableName string
	// Title is the row's name, as its links show it ("Untitled" when it has
	// none); a row in the trash is "A deleted row".
	Title   string
	Deleted bool
}

// deletedRow is how a row in the trash is named: its cells are its table's
// trash's to show.
const deletedRow = "A deleted row"

// RowTitles names the rows among ids by their tables' naming field (the
// primary field, or the first that names rows), with each table's name. It
// decides nothing about who may see them: the caller does that first. A row
// that isn't there is left out.
func RowTitles(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]RowTitle, error) {
	homes, err := rowHomes(ctx, ids)
	if err != nil {
		return nil, err
	}
	tableIDs := make([]uuid.UUID, 0, len(homes))
	for _, h := range homes {
		tableIDs = append(tableIDs, h.Table)
	}
	tables, err := tablesByIDs(ctx, tableIDs)
	if err != nil {
		return nil, err
	}
	return titlesOf(ctx, homes, tables)
}

// ReadableRowTitles is, of the rows among ids (keyed as given), those who
// may open now, at View, as the "table_row" kind decides them (decideRows: a
// row by its own table, none in the trash; a row's page rule never caps one
// below Comment, so its rules aren't read), each named as RowTitles names
// it, from the same read of the rows' homes and their tables: a search's
// page decides and names its rows in one pass, one read each of the homes,
// the tables, the grants decideRows reads, the fields and the naming cells,
// however many rows and tables. named is false when the names couldn't be
// read: the rows are still decided, each with its table and no title. A row
// that isn't there is left out.
func ReadableRowTitles(ctx context.Context, who accessBusiness.Subject, ids []string) (open map[string]RowTitle, named bool, err error) {
	user, _ := uuid.Parse(who.UserUUID)
	each, read, err := decideRows(ctx, ids, []Actor{{UserID: user, IsAdmin: who.Admin}})
	if err != nil {
		return nil, false, err
	}
	kept := make(map[uuid.UUID]model.RowHome, len(read.homes))
	for id, h := range read.homes {
		if d, ok := each[user][read.asked[id]]; ok && d.Level >= accessBusiness.LevelView {
			kept[id] = h
		}
	}
	open = make(map[string]RowTitle, len(kept))
	titles, err := titlesOf(ctx, kept, read.tables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/DataTable: could not name %d rows, so they keep the names their callers hold: %v", len(kept), err)
		for id, h := range kept {
			open[read.asked[id]] = RowTitle{Table: h.Table}
		}
		return open, false, nil
	}
	for id, rt := range titles {
		open[read.asked[id]] = rt
	}
	return open, true, nil
}

// titlesOf names the rows in homes (RowTitles' naming) from their tables as
// read: one read of the live rows' tables' fields and one of their naming
// cells, however many tables.
func titlesOf(ctx context.Context, homes map[uuid.UUID]model.RowHome, tables []*model.DataTable) (map[uuid.UUID]RowTitle, error) {
	byTable := map[uuid.UUID][]uuid.UUID{}
	out := make(map[uuid.UUID]RowTitle, len(homes))
	for id, h := range homes {
		out[id] = RowTitle{Table: h.Table, Title: deletedRow, Deleted: h.Deleted}
		if !h.Deleted {
			byTable[h.Table] = append(byTable[h.Table], id)
		}
	}
	names := make(map[uuid.UUID]string, len(tables))
	for _, t := range tables {
		names[t.Id] = strings.TrimSpace(t.Name)
	}
	// Every table's fields in one read and every row's naming cells in one
	// more, however many tables the rows are in (a search's page names its
	// rows here).
	live := make([]uuid.UUID, 0, len(byTable))
	for table := range byTable {
		live = append(live, table)
	}
	fields, err := fieldsOfTables(ctx, live)
	if err != nil {
		return nil, err
	}
	var reads []model.CellsRead
	var namers []func(*model.Row) string
	for _, table := range live {
		name, keys := rowNamer(fields[table])
		if len(keys) == 0 {
			for _, id := range byTable[table] {
				rt := out[id]
				rt.Title = clipLabel("")
				out[id] = rt
			}
			continue
		}
		reads = append(reads, model.CellsRead{Table: table, IDs: byTable[table], Keys: keys})
		namers = append(namers, name)
	}
	if len(reads) > 0 {
		got, err := cellsOfMany(ctx, reads)
		if err != nil {
			return nil, err
		}
		for i, rows := range got {
			for _, r := range rows {
				rt := out[r.Id]
				rt.Title = namers[i](r)
				out[r.Id] = rt
			}
		}
	}
	for id, rt := range out {
		rt.TableName = names[rt.Table]
		if rt.TableName == "" {
			rt.TableName = "Untitled table"
		}
		out[id] = rt
	}
	return out, nil
}

// rowNamer names a row of the table whose fields are fields from its cells,
// as links name it (labelField, clipLabel), a formula's worked out on one
// fresh budget for every row it names; keys are the cells it reads (none
// when no field names rows, and each row is named clipLabel("")). Pure.
func rowNamer(fields []*model.Field) (name func(*model.Row) string, keys []string) {
	label := labelField(fields)
	if label == nil {
		return func(*model.Row) string { return clipLabel("") }, nil
	}
	keys = []string{label.Id.String()}
	var program *formula.Program
	types := make(map[string]string, len(fields))
	for _, f := range fields {
		types[f.Id.String()] = f.Type
	}
	if label.Type == model.FieldFormula {
		// A formula reads other cells: all of them, for a few rows.
		keys = keys[:0]
		for _, f := range fields {
			keys = append(keys, f.Id.String())
		}
		program = formula.Compile(onlyFormulas(fields, map[string]bool{label.Id.String(): true})).Within(formula.NewBudget())
	}
	now := time.Now().UTC()
	return func(r *model.Row) string {
		pr := newPageRow(r)
		var v formula.Value
		if program != nil {
			v = program.RunRow(formulaRow(r), func(id string) (formula.Value, int) { return pr.cell(id, types[id]) }, now, time.UTC)[label.Id.String()]
		} else {
			v, _ = pr.cell(label.Id.String(), label.Type)
		}
		return clipLabel(v.Text())
	}, keys
}
