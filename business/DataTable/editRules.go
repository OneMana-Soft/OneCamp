package business

// A table's edit rules (gsheets-collab-05 + airtable-15's write side; plan
// release-1011/logs/tables-198/acl253/PLAN.md, migration 618). The permission
// model, on top of who edits a table's rows (editAccess.go):
//   - its owner (creator) and admins set the rules, and always edit every
//     column and row: no rule ever locks them out;
//   - a column rule names the members who edit that column; everyone else
//     who edits the table's rows reads it (named nobody: only the owner and
//     admins edit it);
//   - a row rule leaves a row to whoever added it and the people in its
//     assignee column: only they change its cells and links, delete it or
//     bring it back; anyone who edits the table's rows adds rows;
//   - an agent edits only what the person who asked it may too (AlsoFor); an
//     API token acts as its member; a guest link reads; on a private table a
//     member has nothing (today's rule). Reads are unchanged.
//
// The rule is one function, editRules, in every row write's transaction on
// the changes it made (model.Change), reached through ruled(t, actor), the
// Committing every ledgered write passes (editAccessGuard_test.go holds that).
// It decides what changed, never what a client named, so a cell sent back as
// it was is no edit, and a refusal undoes the whole write.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// editReads is where editRules reads, in the write's transaction (ruled, in
// ledger.go, binds them): the rules of the tables asked, by their keys, and
// the owners of the rows their row rules ask about, each in one read however
// many tables.
type editReads struct {
	rules  func(tables []uuid.UUID) (map[uuid.UUID]*model.EditRules, error)
	owners func(asked []model.RowsAsked) (map[uuid.UUID]map[uuid.UUID]model.RowOwner, error)
}

// columnRefusal is editRules asked, before work that writes column (a fill
// of an AI column, which asks the model once per cell), whether a may write
// it at all: the column rule's refusal in its words, or nil. Each row's own
// rule is still asked as each cell is written (ruled).
func columnRefusal(ctx context.Context, t *model.DataTable, a Actor, column uuid.UUID) error {
	read := editReads{
		rules: outsideReads(ctx).rules,
		owners: func([]model.RowsAsked) (map[uuid.UUID]map[uuid.UUID]model.RowOwner, error) {
			return nil, nil // no row yet: only the column is asked
		},
	}
	return editRules(ctx, read, t, a, []model.Change{{Field: column.String()}})
}

// refusedCells is, for each of cells (one existing row's cell each: its Row
// and Field), whether t's edit rules refuse a (and AlsoFor's person) a write
// of it, each cell decided alone as a write of it would be (decideEdits).
// Work that asks for something before it writes a cell (an AI fill asks the
// model, once per cell) asks this first, so it never asks for a cell it
// couldn't write. Each write is still ruled as it's written (ruled).
func refusedCells(ctx context.Context, t *model.DataTable, a Actor, cells []model.Change) ([]bool, error) {
	refused, err := tablesRefusedCells(ctx, a, []tableCells{{t: t, changes: cells}})
	if err != nil {
		return nil, err
	}
	return refused[0], nil
}

// tablesRefusedCells is refusedCells of several tables' cells at once, each
// table's at its index: one read of all their rules and, for their row rules,
// one of their rows' owners, however many tables and cells; nothing for the
// tables that ask no one.
func tablesRefusedCells(ctx context.Context, a Actor, asked []tableCells) ([][]bool, error) {
	asks, err := askTablesEditRules(ctx, outsideReads(ctx), a, asked)
	if err != nil {
		return nil, err
	}
	refused := make([][]bool, len(asked))
	for i, k := range asked {
		refused[i] = make([]bool, len(k.changes))
		if ask := asks[i]; ask != nil {
			for j := range k.changes {
				_, refused[i][j] = decideEdits(ask.rules, ask.people, k.changes[j:j+1], ask.made, ask.owners, nil)
			}
		}
	}
	return refused, nil
}

// outsideReads is editReads outside a write's transaction, for asking before
// a write (refusedCells, a row's page).
func outsideReads(ctx context.Context) editReads {
	return editReads{
		rules: func(tables []uuid.UUID) (map[uuid.UUID]*model.EditRules, error) {
			return editRulesOfTables(ctx, nil, tables)
		},
		owners: func(asked []model.RowsAsked) (map[uuid.UUID]map[uuid.UUID]model.RowOwner, error) {
			return model.RowOwnersOfTables(ctx, nil, asked)
		},
	}
}

// tableCells is a table and the cells of its rows a write changes there.
// named is whether a refusal names the table: the write was made in another
// table, and reached these rows through a link. made is the rows the write
// made, which changes needn't say (a new row's links are ruled apart from
// its making, linksEditRules): a row rule never asks about them.
// fields is t's live fields when the write holds them (ruled: those it read
// for its cells; linksEditRules: those it read for the links): a new row's
// defaults and a refusal's words take them, where nil reads them with the
// other tables' (tablesEditRules).
type tableCells struct {
	t       *model.DataTable
	changes []model.Change
	named   bool
	made    map[uuid.UUID]bool
	fields  []*model.Field
}

// madeRows is the rows the write made among k's: those its changes make, and
// made.
func (k tableCells) madeRows() map[uuid.UUID]bool {
	out := madeRows(k.changes)
	for r := range k.made {
		out[r] = true
	}
	return out
}

// editAsk is what a table's edit rules decide a write by: the people they
// ask, the rules, the owners of the rows a row rule decides, and the rows
// the write made, which it never decides (tableCells.madeRows).
type editAsk struct {
	people []uuid.UUID
	rules  *model.EditRules
	owners map[uuid.UUID]model.RowOwner
	made   map[uuid.UUID]bool
}

// askTablesEditRules reads what each table's edit rules decide its changes by
// a (and AlsoFor's person) by, at its index: nil where they ask no one
// (owners and admins aren't asked) or the table has none. One read of all the
// asked tables' rules by their keys and, for their row rules, one of all the
// rows changed, however many tables; nothing when no table asks anyone.
func askTablesEditRules(ctx context.Context, read editReads, a Actor, asked []tableCells) ([]*editAsk, error) {
	var also *Actor
	if x, has := ctx.Value(alsoKey{}).(Actor); has {
		also = &x
	}
	out := make([]*editAsk, len(asked))
	var ids []uuid.UUID
	for i, k := range asked {
		if people := peopleToRule(k.t, a, also); len(people) > 0 && len(k.changes) > 0 {
			out[i] = &editAsk{people: people, made: k.madeRows()}
			ids = append(ids, k.t.Id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	rules, err := read.rules(ids)
	if err != nil {
		return nil, storeFailed("failed to read the table's edit rules")
	}
	var rows []model.RowsAsked
	for i, k := range asked {
		if out[i] == nil {
			continue
		}
		if r := rules[k.t.Id]; !r.Empty() {
			out[i].rules = r
			if want := rowsToRule(r, k.changes, out[i].made); len(want) > 0 {
				rows = append(rows, model.RowsAsked{Table: k.t.Id, Rows: want, Assignee: r.AssigneeField})
			}
			continue
		}
		out[i] = nil
	}
	if len(rows) == 0 {
		return out, nil
	}
	owners, err := read.owners(rows)
	if err != nil {
		return nil, storeFailed("failed to read the rows' owners")
	}
	for i, k := range asked {
		if out[i] != nil {
			out[i].owners = owners[k.t.Id]
		}
	}
	return out, nil
}

// editRules is the rule: changes, made to t by a (and AlsoFor's person), as
// t's edit rules allow, or the refusal (lockedErr) in words naming what is
// locked and who can change it. Owners and admins are never asked, and
// nothing is read for them; otherwise one read of the rules by their key and,
// for a row rule, one of the rows changed (askTablesEditRules).
func editRules(ctx context.Context, read editReads, t *model.DataTable, a Actor, changes []model.Change) error {
	return tablesEditRules(ctx, read, a, []tableCells{{t: t, changes: changes}})
}

// tablesEditRules is editRules on several tables' changes at once (a link
// changes rows at both its ends): each table decides its own rows, and the
// first to refuse refuses in its words, naming it when asked to. Reads are
// per call, never per table: the rules and the owners once each
// (askTablesEditRules), the fields of the tables a new row makes a locked
// cell in once (their defaults), and only a refusal reads more (its words).
// A table whose fields the write holds (tableCells.fields) is never read
// for them.
func tablesEditRules(ctx context.Context, read editReads, a Actor, asked []tableCells) error {
	asks, err := askTablesEditRules(ctx, read, a, asked)
	if err != nil {
		return err
	}
	fields := map[uuid.UUID][]*model.Field{}
	var withDefaults []uuid.UUID
	for i, k := range asked {
		if asks[i] == nil || !makesLockedCell(asks[i].rules, k.changes) {
			continue
		}
		if k.fields != nil {
			fields[k.t.Id] = k.fields // the write's, held
			continue
		}
		withDefaults = append(withDefaults, k.t.Id)
	}
	if len(withDefaults) > 0 {
		got, err := model.FieldsOfTables(ctx, withDefaults)
		if err != nil {
			return storeFailed("failed to read the table's fields")
		}
		for id, fs := range got {
			fields[id] = fs
		}
	}
	refusing := -1
	var lock editLock
	for i, k := range asked {
		if asks[i] == nil {
			continue
		}
		var defaults map[string]json.RawMessage
		if fs, has := fields[k.t.Id]; has {
			defaults = make(map[string]json.RawMessage, len(fs))
			for _, f := range fs {
				defaults[f.Id.String()] = f.Default
			}
		}
		var locked bool
		if lock, locked = decideEdits(asks[i].rules, asks[i].people, k.changes, asks[i].made, asks[i].owners, defaults); locked {
			refusing = i
			break
		}
	}
	if refusing < 0 {
		return nil
	}
	k := asked[refusing]
	fs, has := fields[k.t.Id]
	if !has && k.fields != nil {
		fs, has = k.fields, true
	}
	if !has {
		fs, _ = model.ListFields(ctx, k.t.Id) // words only: a column's name, else its id
	}
	words := lockWords(ctx, k.t, asks[refusing].rules, lock, fs)
	if k.named {
		words = tableAccess.InTable(k.t.Name, words)
	}
	return lockedErr(words)
}

// linksEditRules is editRules on the links a write made or took away
// (cs.LinksChanged: a link's, its undo's, put back's, a new row's), at both
// ends. A link shows in the other table too, in the field showing it there,
// so that table's column and row rules decide its rows there, as a write of
// them would be; and a new row's links are its own cells. All the tables are
// asked at once (tablesEditRules: one read of their rules and, for row rules,
// one of their rows' owners, id = ANY), in words naming a table when it isn't
// t. A row the write made is its own at both ends (madeRows of the whole
// write): its link cells are ruled by their column alone, and no one's
// owners are read for it. t's fields are read once and the other tables in
// one read; nothing at all for whom no rule asks. fields is t's as the write
// read them for its cells (ruled); only a write that read none has them read
// here, in its transaction, and either way t's rules take them from here
// (tableCells.fields), so the write reads t's fields once (V-1660).
func linksEditRules(ctx context.Context, read editReads, t *model.DataTable, fields []*model.Field, a Actor, cs *model.ChangeSet) error {
	links := cs.LinksChanged()
	if len(links) == 0 || ruledByNone(ctx, a) {
		return nil
	}
	if fields == nil {
		of, err := model.FieldsOfTables(ctx, []uuid.UUID{t.Id}) // in the write's transaction (ruled)
		if err != nil {
			return storeFailed("failed to read the table's fields")
		}
		fields = of[t.Id]
	}
	byTable, order := linkCells(t, fields, links, cs.Changes)
	if len(order) == 0 {
		return nil
	}
	var far []uuid.UUID
	for _, id := range order {
		if id != t.Id {
			far = append(far, id)
		}
	}
	tables := map[uuid.UUID]*model.DataTable{t.Id: t}
	if len(far) > 0 {
		got, err := model.TablesByIDs(ctx, far)
		if err != nil {
			return storeFailed("failed to read the linked table")
		}
		for _, other := range got {
			tables[other.Id] = other
		}
	}
	made := madeRows(cs.Changes)
	asked := make([]tableCells, 0, len(order))
	for _, id := range order {
		other, has := tables[id]
		if !has {
			return storeFailed("failed to read the linked table")
		}
		cells := tableCells{t: other, changes: byTable[id], named: id != t.Id, made: made}
		if id == t.Id {
			cells.fields = fields
		}
		asked = append(asked, cells)
	}
	return tablesEditRules(ctx, read, a, asked)
}

// ruledByNone is whether no table's rules ask a (and AlsoFor's person): an
// admin, asked by none or by an admin.
func ruledByNone(ctx context.Context, a Actor) bool {
	also, has := ctx.Value(alsoKey{}).(Actor)
	return a.IsAdmin && (!has || also.IsAdmin)
}

// linkCells is, by table (in the order first met), the cells links change at
// both ends, each once: a link's row in the table holding its field, in that
// field; and, where the other table shows the links (a two-way link), its row
// there, in the field showing them. A cell changes already says (the row the
// link was changed from) is left out: it is ruled with them. A field t's
// fields neither hold nor show is passed over. Pure.
func linkCells(t *model.DataTable, fields []*model.Field, links []model.FieldLinks, changes []model.Change) (map[uuid.UUID][]model.Change, []uuid.UUID) {
	type cell struct {
		row   uuid.UUID
		field string
	}
	said := map[cell]bool{}
	for _, c := range changes {
		said[cell{c.Row, c.Field}] = true
	}
	byTable := map[uuid.UUID][]model.Change{}
	var order []uuid.UUID
	add := func(table, row uuid.UUID, field string) {
		c := cell{row, model.LinksPrefix + field}
		if said[c] {
			return
		}
		said[c] = true
		if _, seen := byTable[table]; !seen {
			order = append(order, table)
		}
		byTable[table] = append(byTable[table], model.Change{Row: row, Field: c.field})
	}
	for _, fl := range links {
		holder, other, shown, ok := linkSides(t, fields, fl.Field)
		if !ok {
			continue
		}
		for _, ls := range [][]model.Link{fl.Add, fl.Remove} {
			for _, l := range ls {
				add(holder, l.From, fl.Field.String())
				if shown != "" {
					add(other, l.To, shown)
				}
			}
		}
	}
	return byTable, order
}

// linkSides is where a field's links live, from t's fields: the table holding
// the field (its links' From rows), the table it links to (their To rows) and
// the field showing them there ("" for a one-way link: nothing does). ok is
// false when none of t's fields holds or shows it. Pure.
func linkSides(t *model.DataTable, fields []*model.Field, field uuid.UUID) (holder, other uuid.UUID, shown string, ok bool) {
	for _, f := range fields {
		l, isLink := linkOf(f)
		switch {
		case !isLink:
		case f.Id == field && l.inverseOf == "":
			return t.Id, l.table, l.inverse, true
		case l.inverseOf == field.String():
			return l.table, t.Id, f.Id.String(), true
		}
	}
	return uuid.Nil, uuid.Nil, "", false
}

// peopleToRule is whom t's edit rules ask about a write by a and also (an
// agent's asker; nil for none): those of them who don't manage t. Pure.
func peopleToRule(t *model.DataTable, a Actor, also *Actor) []uuid.UUID {
	var out []uuid.UUID
	if !canManage(t, a) {
		out = append(out, a.UserID)
	}
	if also != nil && !canManage(t, *also) {
		out = append(out, also.UserID)
	}
	return out
}

// editLock is what an edit rule refused: a column by its field's id, or a row.
type editLock struct {
	Column string
	Row    uuid.UUID
}

// rowsToRule is the rows a row rule decides among changes, each once, in
// order: every row changed but those the write made (made) and a move's.
// None without a row rule. Pure.
func rowsToRule(rules *model.EditRules, changes []model.Change, made map[uuid.UUID]bool) []uuid.UUID {
	if rules.RowsBy != model.RowsByOwner {
		return nil
	}
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for _, c := range changes {
		if c.Field == model.FieldPosition || c.Field == model.FieldColumn || made[c.Row] || seen[c.Row] {
			continue
		}
		seen[c.Row] = true
		out = append(out, c.Row)
	}
	return out
}

// madeRows is the rows changes made.
func madeRows(changes []model.Change) map[uuid.UUID]bool {
	made := map[uuid.UUID]bool{}
	for _, c := range changes {
		if c.RowEvent() == model.RowCreated {
			made[c.Row] = true
		}
	}
	return made
}

// makesLockedCell is whether changes make a row with a cell in a locked
// column, whose default the rule then asks for.
func makesLockedCell(rules *model.EditRules, changes []model.Change) bool {
	for _, c := range changes {
		for f := range c.CreatedCells() {
			if _, locked := rules.Columns[f]; locked {
				return true
			}
		}
	}
	return false
}

// decideEdits is the rules' decision on changes made by people (each must be
// allowed; owners and admins aren't among them): the first change refused,
// or none. owners is the rows' owners as read in the write (rowsToRule's);
// a row not among them is not row-ruled here. A link's far side is ruled as
// its own cells: ruled asks the far table's decideEdits of the far rows' cells
// in the field showing the link there (linksEditRules), in the same
// transaction. A row's assignees are its assignee cell as it was before
// changes. made is the rows the write made (tableCells.madeRows): the row
// rule never decides them, their columns do.
// defaults is the fields' defaults, which a new row may take in a locked
// column. Pure.
func decideEdits(rules *model.EditRules, people []uuid.UUID, changes []model.Change, made map[uuid.UUID]bool, owners map[uuid.UUID]model.RowOwner, defaults map[string]json.RawMessage) (editLock, bool) {
	if rules.Empty() || len(people) == 0 {
		return editLock{}, false
	}
	before := map[uuid.UUID]json.RawMessage{}
	if rules.AssigneeField != nil {
		assignee := rules.AssigneeField.String()
		for _, c := range changes {
			if _, seen := before[c.Row]; c.Field == assignee && !seen {
				before[c.Row] = c.Before
			}
		}
	}
	columnLets := func(column string) bool {
		editors, locked := rules.Columns[column]
		return !locked || allNamed(people, editors)
	}
	for _, c := range changes {
		column := ""
		switch {
		case c.Field == model.FieldPosition || c.Field == model.FieldColumn:
			continue
		case c.Field == model.WholeRow && made[c.Row]:
			for f, v := range c.CreatedCells() {
				if !columnLets(f) && !isDefault(v, defaults[f]) {
					return editLock{Column: f}, true
				}
			}
			continue
		case c.Field == model.WholeRow: // deleted or brought back
		case strings.HasPrefix(c.Field, model.LinksPrefix):
			column = strings.TrimPrefix(c.Field, model.LinksPrefix)
		default:
			column = c.Field
		}
		if o, ours := owners[c.Row]; ours && rules.RowsBy == model.RowsByOwner && !made[c.Row] {
			assignees := o.Assignee
			if was, changed := before[c.Row]; changed {
				assignees = was
			}
			for _, p := range people {
				if !ownsRow(p, o.CreatedBy, assignees) {
					return editLock{Row: c.Row}, true
				}
			}
		}
		if column != "" && !columnLets(column) {
			return editLock{Column: column}, true
		}
	}
	return editLock{}, false
}

// allNamed is whether every one of people is among named.
func allNamed(people, named []uuid.UUID) bool {
	for _, p := range people {
		found := false
		for _, n := range named {
			if n == p {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// isDefault is whether a new row's cell v is what its column starts as: no
// value, or its default.
func isDefault(v, def json.RawMessage) bool {
	if len(v) == 0 || string(v) == "null" {
		return true
	}
	return len(def) > 0 && sameJSON(v, def)
}

// ownsRow is whether p added a row (by) or is among its assignees (a people
// cell as stored).
func ownsRow(p uuid.UUID, by *uuid.UUID, assignees json.RawMessage) bool {
	if by != nil && *by == p {
		return true
	}
	if len(assignees) == 0 {
		return false
	}
	var cell any
	if json.Unmarshal(assignees, &cell) != nil {
		return false
	}
	refs, _ := fieldTypes.ParseItems(cell, fieldTypes.ItemUser)
	for _, r := range refs {
		if id, err := uuid.Parse(r.ID); err == nil && id == p {
			return true
		}
	}
	return false
}

// lockedEdit is a write an edit rule refused: a tableAccess.Refusal, and
// errForbidden, so every caller that refuses on IsForbidden still does.
type lockedEdit struct{ refusal *tableAccess.Refusal }

func (e lockedEdit) Error() string   { return e.refusal.Words }
func (e lockedEdit) Unwrap() []error { return []error{errForbidden, e.refusal} }

// lockedErr is the refusal of an edit rule, in words.
func lockedErr(words string) error {
	return lockedEdit{&tableAccess.Refusal{Words: words}}
}

// isLocked is whether an edit rule refused err's write: a write's callers say
// it as it is (batchErr, singleRowErr), never as the store's failure.
func isLocked(err error) bool {
	_, locked := tableAccess.RefusalWords(err)
	return locked
}

// lockWords is lock as its refusal says it: the column and the people it
// names, or the row and its assignee column, and the table's owner by name.
// A name that can't be read is left out, never the refusal.
func lockWords(ctx context.Context, t *model.DataTable, rules *model.EditRules, lock editLock, fields []*model.Field) string {
	ids := []uuid.UUID{}
	if t.CreatedBy != uuid.Nil {
		ids = append(ids, t.CreatedBy)
	}
	if lock.Column != "" {
		ids = append(ids, rules.Columns[lock.Column]...)
	}
	names, _ := model.PeopleNames(ctx, ids)
	fieldName := func(id string) string {
		for _, f := range fields {
			if f.Id.String() == id {
				return f.Name
			}
		}
		return ""
	}
	owner := names[t.CreatedBy]
	if lock.Column != "" {
		var editors []string
		for _, id := range rules.Columns[lock.Column] {
			if n := names[id]; n != "" {
				editors = append(editors, n)
			}
		}
		column := fieldName(lock.Column)
		if column == "" {
			column = "that"
		}
		return tableAccess.ColumnLocked(column, editors, owner)
	}
	assignee := ""
	if rules.AssigneeField != nil {
		assignee = fieldName(rules.AssigneeField.String())
	}
	return tableAccess.RowLocked(assignee, owner)
}

// MaxLockedColumns is the most columns one table's rules lock.
const MaxLockedColumns = 200

var (
	// errRulesPrivate is rules for a private table, which only its owner and
	// admins open.
	errRulesPrivate = &editingRefusal{"Only you and admins open a private table, so there's no one to lock out. Share it with the workspace first."}
	// errRulesRows is a row rule that isn't one.
	errRulesRows = &editingRefusal{"Choose whether anyone who edits this table edits every row, or only a row's own people."}
	// errRulesAssignee is an assignee column that isn't one of the table's
	// people columns.
	errRulesAssignee = &editingRefusal{"A row's people come from one of this table's people columns."}
	// errRulesColumn is a locked column that isn't the table's.
	errRulesColumn = &editingRefusal{"Only this table's own columns can be locked."}
	// errRulesTooMany is more locked columns or named people than a rule takes.
	errRulesTooMany = &editingRefusal{fmt.Sprintf("A table can lock at most %d columns, each to at most %d people.", MaxLockedColumns, model.MaxEditors)}
)

// GetEditRules is a table's edit rules, for its managers: none set reads as
// NoEditRules.
func GetEditRules(ctx context.Context, id uuid.UUID, actor Actor) (*model.EditRules, error) {
	if _, err := loadManageable(ctx, id, actor); err != nil {
		return nil, err
	}
	rules, err := model.EditRulesOf(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to load table")
	}
	if rules == nil {
		none := model.NoEditRules()
		rules = &none
	}
	return rules, nil
}

// checkEditRules is a manager's rules in, checked against t before anything
// is stored: its own columns, a people column for assignees, and members of
// the workspace (never an id taken on trust) for each locked column.
func checkEditRules(ctx context.Context, t *model.DataTable, in model.EditRules) (model.EditRules, error) {
	if t.Visibility != model.VisibilityWorkspace {
		return model.EditRules{}, errRulesPrivate
	}
	out := model.NoEditRules()
	switch in.RowsBy {
	case "", model.RowsByAnyone:
	case model.RowsByOwner:
		out.RowsBy = model.RowsByOwner
	default:
		return model.EditRules{}, errRulesRows
	}
	if len(in.Columns) > MaxLockedColumns {
		return model.EditRules{}, errRulesTooMany
	}
	fields, err := model.ListFields(ctx, t.Id)
	if err != nil {
		return model.EditRules{}, fmt.Errorf("failed to load table")
	}
	byID := make(map[uuid.UUID]*model.Field, len(fields))
	for _, f := range fields {
		byID[f.Id] = f
	}
	if in.AssigneeField != nil && out.RowsBy == model.RowsByOwner {
		f := byID[*in.AssigneeField]
		if f == nil || f.Type != model.FieldPeople {
			return model.EditRules{}, errRulesAssignee
		}
		id := f.Id
		out.AssigneeField = &id
	}
	var everyone []uuid.UUID
	for key, ids := range in.Columns {
		id, err := uuid.Parse(key)
		if err != nil || byID[id] == nil {
			return model.EditRules{}, errRulesColumn
		}
		named := uniqueIDs(ids)
		if len(named) > model.MaxEditors {
			return model.EditRules{}, errRulesTooMany
		}
		out.Columns[id.String()] = named
		everyone = append(everyone, named...)
	}
	members, err := principalBusiness.MembersAmong(ctx, uniqueIDs(everyone))
	if err != nil {
		return model.EditRules{}, fmt.Errorf("failed to check who to name")
	}
	for _, id := range everyone {
		if !members[id] {
			return model.EditRules{}, errEditingNotMembers
		}
	}
	return out, nil
}

// SetEditRules makes a manager's change to a table's edit rules. A change
// that changes something is written to the audit log (CategoryTables) inside
// its transaction, so it never happens unrecorded, and open pages of the
// table are told to read them again. It returns the rules now, and whether
// anything changed.
func SetEditRules(ctx context.Context, id uuid.UUID, in model.EditRules, actor Actor) (*model.EditRules, bool, error) {
	t, err := loadManageable(ctx, id, actor)
	if err != nil {
		return nil, false, err
	}
	after, err := checkEditRules(ctx, t, in)
	if err != nil {
		return nil, false, err
	}
	_, email, _ := auditBusiness.ActorFromContext(ctx)
	record := func(before, after model.EditRules) error {
		if err := auditBusiness.RecordForPrincipal(ctx, &actor.UserID, email, auditKind(actor), "table.edit_rules.changed",
			auditBusiness.CategoryTables, "Changed a table's edit rules", map[string]interface{}{
				"table_id": t.Id.String(), "table_name": t.Name, "before": before, "after": after,
			}); err != nil {
			return errEditingUnrecorded
		}
		return nil
	}
	_, changed, err := model.SetEditRules(ctx, id, actor.UserID, after, record)
	switch {
	case errors.Is(err, errEditingUnrecorded):
		return nil, false, err
	case errors.Is(err, model.ErrTableGone):
		return nil, false, errNotFound
	case err != nil:
		return nil, false, fmt.Errorf("failed to change the table's edit rules")
	}
	if changed {
		mqttBusiness.PublishTableRow(id.String(), map[string]interface{}{"action": "editing"})
	}
	return &after, changed, nil
}
