package business

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// rowWorld is two tables and their rows, read through the seams.
type rowAccessWorld struct {
	homes  map[uuid.UUID]model.RowHome
	tables map[uuid.UUID]*model.DataTable
	fields map[uuid.UUID][]*model.Field
	cells  map[uuid.UUID]string
	// homeReads, tableReads, fieldReads and cellReads count the batch reads
	// RowTitles and ReadableRowTitles make.
	homeReads, tableReads, fieldReads, cellReads int
}

func (w *rowAccessWorld) install(t *testing.T) {
	t.Helper()
	oldHomes, oldTables, oldFields, oldFieldsMany, oldCells, oldRules := rowHomes, tablesByIDs, fieldsOf, fieldsOfTables, cellsOfMany, editRulesOfTables
	t.Cleanup(func() {
		rowHomes, tablesByIDs, fieldsOf, fieldsOfTables, cellsOfMany, editRulesOfTables = oldHomes, oldTables, oldFields, oldFieldsMany, oldCells, oldRules
	})
	editRulesOfTables = func(context.Context, *sql.Tx, []uuid.UUID) (map[uuid.UUID]*model.EditRules, error) {
		return nil, nil // these tables have no edit rules
	}
	rowHomes = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]model.RowHome, error) {
		w.homeReads++
		out := map[uuid.UUID]model.RowHome{}
		for _, id := range ids {
			if h, ok := w.homes[id]; ok {
				out[id] = h
			}
		}
		return out, nil
	}
	tablesByIDs = func(_ context.Context, ids []uuid.UUID) ([]*model.DataTable, error) {
		w.tableReads++
		var out []*model.DataTable
		for _, id := range ids {
			if tb, ok := w.tables[id]; ok {
				out = append(out, tb)
			}
		}
		return out, nil
	}
	fieldsOf = func(_ context.Context, id uuid.UUID) ([]*model.Field, error) { return w.fields[id], nil }
	fieldsOfTables = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID][]*model.Field, error) {
		w.fieldReads++
		out := map[uuid.UUID][]*model.Field{}
		for _, id := range ids {
			out[id] = w.fields[id]
		}
		return out, nil
	}
	cellsOfMany = func(_ context.Context, reads []model.CellsRead) ([][]*model.Row, error) {
		w.cellReads++
		out := make([][]*model.Row, len(reads))
		for i, r := range reads {
			for _, id := range r.IDs {
				if v, ok := w.cells[id]; ok && !w.homes[id].Deleted {
					out[i] = append(out[i], &model.Row{Id: id, TableId: r.Table, Values: v})
				}
			}
		}
		return out, nil
	}
}

// A row is decided by its own table: a private table's rows are its
// creator's and an admin's, a workspace table's everyone's; a row in the
// trash is nobody's outside it, with what they had kept; an id that names no
// row, or not as a uuid, is left out.
func TestARowIsDecidedByItsOwnTable(t *testing.T) {
	maker, member := uuid.New(), uuid.New()
	private, shared := uuid.New(), uuid.New()
	secret, open, binned, orphan := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	w := &rowAccessWorld{
		homes: map[uuid.UUID]model.RowHome{
			secret: {Table: private}, open: {Table: shared}, binned: {Table: shared, Deleted: true}, orphan: {Table: uuid.New()},
		},
		tables: map[uuid.UUID]*model.DataTable{
			// The database fills every table's general level; edit is today's.
			private: {Id: private, CreatedBy: maker, Visibility: model.VisibilityPrivate, GeneralLevel: model.GeneralEdit},
			shared:  {Id: shared, CreatedBy: maker, Visibility: model.VisibilityWorkspace, GeneralLevel: model.GeneralEdit},
		},
	}
	w.install(t)
	ids := []string{secret.String(), open.String(), binned.String(), orphan.String(), "not-a-row"}
	decide := func(who accessBusiness.Subject) map[string]accessBusiness.Decision {
		t.Helper()
		got, err := rowKind{}.DecideMany(context.Background(), who, ids)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	asMember := decide(accessBusiness.Subject{UserUUID: member.String()})
	if d := asMember[secret.String()]; d.Level != accessBusiness.LevelNone {
		t.Errorf("a member on a private table's row: %v", d.Level)
	}
	if d := asMember[open.String()]; d.Level != accessBusiness.LevelEdit {
		t.Errorf("a member on a workspace table's row: %v", d.Level)
	}
	if d := asMember[binned.String()]; !d.Deleted || d.Level != accessBusiness.LevelNone || d.Was != accessBusiness.LevelEdit {
		t.Errorf("a row in the trash: %+v", d)
	}
	if _, ok := asMember[orphan.String()]; ok {
		t.Error("a row whose table isn't there was decided")
	}
	if _, ok := asMember["not-a-row"]; ok {
		t.Error("an id that isn't a uuid was decided")
	}
	if d := decide(accessBusiness.Subject{UserUUID: maker.String()})[secret.String()]; d.Level != accessBusiness.LevelFull || !d.Owner {
		t.Errorf("the maker on their private table's row: %+v", d)
	}
	if d := decide(accessBusiness.Subject{UserUUID: member.String(), Admin: true})[secret.String()]; d.Level != accessBusiness.LevelFull {
		t.Errorf("an admin on a private table's row: %v", d.Level)
	}
	// A table in the trash decides its rows as it decides itself.
	gone := time.Now()
	w.tables[shared].DeletedAt = &gone
	if d := decide(accessBusiness.Subject{UserUUID: member.String()})[open.String()]; !d.Deleted || d.Level != accessBusiness.LevelNone {
		t.Errorf("a row of a table in the trash: %+v", d)
	}
}

// Who may open each of many rows is decided for many people at once, by the
// same rule as one person's (rowKind): a private table's rows are its maker's
// and an admin's, a workspace table's every member's, a row in the trash is
// nobody's, and someone whose account is gone opens nothing. One read each of
// the accounts, the rows' homes, their tables and the edit grants, however
// many rows and people. As they were before the trash (AsWere, which tells a
// row's followers it was deleted), a row in the trash is whoever's could open
// it then: never a member's on a private table, whom the rule answers none.
func TestRowReadersOfManyDecidesEveryoneInOneReadEach(t *testing.T) {
	maker, member, admin, gone := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	private, shared := uuid.New(), uuid.New()
	secret, open, binned, hidden := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	w := &rowAccessWorld{
		homes: map[uuid.UUID]model.RowHome{
			secret: {Table: private}, open: {Table: shared}, binned: {Table: shared, Deleted: true}, hidden: {Table: private, Deleted: true},
		},
		tables: map[uuid.UUID]*model.DataTable{
			private: {Id: private, CreatedBy: maker, Visibility: model.VisibilityPrivate, GeneralLevel: model.GeneralEdit},
			// Members comment here, and edit only when chosen: a grant is read.
			shared: {Id: shared, CreatedBy: maker, Visibility: model.VisibilityWorkspace, GeneralLevel: model.GeneralComment},
		},
	}
	w.install(t)
	reads := map[string]int{}
	homes, tables := rowHomes, tablesByIDs
	oldGrants, oldAccounts := editGrantsAmong, rowAccounts
	t.Cleanup(func() { editGrantsAmong, rowAccounts = oldGrants, oldAccounts })
	rowHomes = func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]model.RowHome, error) {
		reads["homes"]++
		return homes(ctx, ids)
	}
	tablesByIDs = func(ctx context.Context, ids []uuid.UUID) ([]*model.DataTable, error) {
		reads["tables"]++
		return tables(ctx, ids)
	}
	editGrantsAmong = func(_ context.Context, users, tables []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]bool, error) {
		reads["grants"]++
		if len(users) != 1 || users[0] != member || tables[0] != shared {
			t.Errorf("grants asked of %v on %v, want the member's on the shared table", users, tables)
		}
		return map[uuid.UUID]map[uuid.UUID]bool{member: {shared: true}}, nil
	}
	rowAccounts = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
		reads["accounts"]++
		return map[uuid.UUID]bool{maker: false, member: false, admin: true}, nil
	}
	everyone := []string{maker.String(), member.String(), admin.String(), gone.String(), "not-a-person"}
	got, err := RowReadersOfMany(context.Background(), map[string][]string{
		secret.String(): everyone, open.String(): everyone, binned.String(): everyone, "not-a-row": everyone,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]bool{
		secret.String(): {maker.String(): true, admin.String(): true},
		open.String():   {maker.String(): true, member.String(): true, admin.String(): true},
		binned.String(): {},
		"not-a-row":     {},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readers %v, want %v", got, want)
	}
	if want := map[string]int{"accounts": 1, "homes": 1, "tables": 1, "grants": 1}; !reflect.DeepEqual(reads, want) {
		t.Errorf("reads %v, want one of each", reads)
	}
	// As they were before the trash. The member could open the shared
	// table's binned row, so hears it was deleted; they never could open the
	// private table's (the rule answers them none, with no error), so they
	// don't, while its maker and an admin do. A live row answers as now.
	reads = map[string]int{}
	got, err = RowReadersOfManyAsWere(context.Background(), map[string][]string{
		binned.String(): everyone, hidden.String(): everyone, open.String(): everyone, secret.String(): everyone,
	})
	if err != nil {
		t.Fatal(err)
	}
	want = map[string]map[string]bool{
		binned.String(): {maker.String(): true, member.String(): true, admin.String(): true},
		hidden.String(): {maker.String(): true, admin.String(): true},
		open.String():   {maker.String(): true, member.String(): true, admin.String(): true},
		secret.String(): {maker.String(): true, admin.String(): true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readers as they were %v, want %v", got, want)
	}
	if want := map[string]int{"accounts": 1, "homes": 1, "tables": 1, "grants": 1}; !reflect.DeepEqual(reads, want) {
		t.Errorf("as they were: reads %v, want one of each", reads)
	}
	// Nobody with a live account: nothing more is read.
	rowAccounts = func(context.Context, []uuid.UUID) (map[uuid.UUID]bool, error) { return map[uuid.UUID]bool{}, nil }
	reads = map[string]int{}
	if got, err := RowReadersOfMany(context.Background(), map[string][]string{open.String(): {gone.String()}}); err != nil || len(got[open.String()]) != 0 || len(reads) != 0 {
		t.Errorf("only the gone asked: %v err %v, reads %v", got, err, reads)
	}
	// An account read that fails says nothing about anyone.
	rowAccounts = func(context.Context, []uuid.UUID) (map[uuid.UUID]bool, error) { return nil, errors.New("down") }
	if _, err := RowReadersOfMany(context.Background(), map[string][]string{open.String(): {maker.String()}}); err == nil {
		t.Error("an account read that failed was taken for an answer")
	}
}

// A person chosen to edit one table edits that table only: deciding several
// people on several tables at once reads every (person, table) grant in one
// read, and each grant stays on its own table.
func TestEachPersonsEditGrantHoldsOnlyOnItsOwnTable(t *testing.T) {
	maker, m1, m2 := uuid.New(), uuid.New(), uuid.New()
	a := &model.DataTable{Id: uuid.New(), CreatedBy: maker, Visibility: model.VisibilityWorkspace, GeneralLevel: model.GeneralComment}
	b := &model.DataTable{Id: uuid.New(), CreatedBy: maker, Visibility: model.VisibilityWorkspace, GeneralLevel: model.GeneralComment}
	old := editGrantsAmong
	t.Cleanup(func() { editGrantsAmong = old })
	reads, asked := 0, [][2]uuid.UUID{}
	editGrantsAmong = func(_ context.Context, users, tables []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]bool, error) {
		reads++
		for i := range users {
			asked = append(asked, [2]uuid.UUID{users[i], tables[i]})
		}
		return map[uuid.UUID]map[uuid.UUID]bool{m1: {a.Id: true}, m2: {b.Id: true}}, nil
	}
	got, err := decideTablesForEach(context.Background(), []*model.DataTable{a, b}, []Actor{{UserID: m1}, {UserID: m2}})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][2]uuid.UUID{{m1, a.Id}, {m1, b.Id}, {m2, a.Id}, {m2, b.Id}}; reads != 1 || !reflect.DeepEqual(asked, want) {
		t.Errorf("grants read %d time(s) for %v, want once for the four pairs %v", reads, asked, want)
	}
	for _, c := range []struct {
		who, table uuid.UUID
		name       string
		want       accessBusiness.Level
	}{
		{m1, a.Id, "m1 on A (chosen)", accessBusiness.LevelEdit},
		{m1, b.Id, "m1 on B", accessBusiness.LevelComment},
		{m2, a.Id, "m2 on A", accessBusiness.LevelComment},
		{m2, b.Id, "m2 on B (chosen)", accessBusiness.LevelEdit},
	} {
		if lv := got[c.who][c.table].Level; lv != c.want {
			t.Errorf("%s: level %v, want %v", c.name, lv, c.want)
		}
	}
}

// Rows are named as their links name them, with their tables' names; a row in
// the trash is "A deleted row", and a table with no name "Untitled table".
func TestRowsAreNamedAsTheirLinksNameThem(t *testing.T) {
	deals, notes, vendors := uuid.New(), uuid.New(), uuid.New()
	name := &model.Field{Id: uuid.New(), TableId: deals, Name: "Name", Type: model.FieldText, Primary: true}
	vendor := &model.Field{Id: uuid.New(), TableId: vendors, Name: "Vendor", Type: model.FieldText, Primary: true}
	acme, blank, binned, memo, pune := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	w := &rowAccessWorld{
		homes: map[uuid.UUID]model.RowHome{acme: {Table: deals}, blank: {Table: deals}, binned: {Table: deals, Deleted: true}, memo: {Table: notes}, pune: {Table: vendors}},
		tables: map[uuid.UUID]*model.DataTable{
			deals:   {Id: deals, Name: " Deals "},
			notes:   {Id: notes, Name: ""},
			vendors: {Id: vendors, Name: "Vendors"},
		},
		fields: map[uuid.UUID][]*model.Field{deals: {name}, vendors: {vendor}},
		cells: map[uuid.UUID]string{
			acme: `{"` + name.Id.String() + `":"Acme renewal"}`, blank: `{}`, binned: `{"` + name.Id.String() + `":"Gone"}`, memo: `{}`,
			pune: `{"` + vendor.Id.String() + `":"Pune Traders"}`,
		},
	}
	w.install(t)
	got, err := RowTitles(context.Background(), []uuid.UUID{acme, blank, binned, memo, pune, uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if r := got[acme]; r.Title != "Acme renewal" || r.TableName != "Deals" || r.Table != deals || r.Deleted {
		t.Errorf("a named row: %+v", r)
	}
	if r := got[blank]; r.Title != "Untitled" {
		t.Errorf("a row with no name: %+v", r)
	}
	if r := got[binned]; r.Title != deletedRow || !r.Deleted {
		t.Errorf("a row in the trash: %+v", r)
	}
	if r := got[memo]; r.TableName != "Untitled table" || r.Title != "Untitled" {
		t.Errorf("a row of a table with no name or fields: %+v", r)
	}
	if r := got[pune]; r.Title != "Pune Traders" || r.TableName != "Vendors" {
		t.Errorf("a row of a second named table: %+v", r)
	}
	if len(got) != 5 {
		t.Errorf("%d rows named; a row that isn't there is left out", len(got))
	}
	// Rows of three tables cost one read of fields and one of cells (a
	// search page names its rows here), never a read per table.
	if w.fieldReads != 1 || w.cellReads != 1 {
		t.Errorf("%d field reads and %d cell reads for rows of three tables, want one each", w.fieldReads, w.cellReads)
	}
}

// A search's page decides and names its rows in one pass: the rows who may
// open now at view (a workspace table's for everyone, a private table's for
// its maker and an admin, none in the trash, none whose table isn't there),
// keyed as asked and named as RowTitles names them, from one read each of
// the rows' homes, their tables, the fields and the naming cells, however
// many rows and tables. Names that can't be read leave the rows decided,
// with no title; a decision that can't be read is the caller's error.
func TestARowsPageIsDecidedAndNamedInOnePass(t *testing.T) {
	maker, member := uuid.New(), uuid.New()
	private, shared := uuid.New(), uuid.New()
	name := &model.Field{Id: uuid.New(), TableId: shared, Name: "Name", Type: model.FieldText, Primary: true}
	pname := &model.Field{Id: uuid.New(), TableId: private, Name: "Name", Type: model.FieldText, Primary: true}
	secret, open, binned, orphan := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	w := &rowAccessWorld{
		homes: map[uuid.UUID]model.RowHome{
			secret: {Table: private}, open: {Table: shared}, binned: {Table: shared, Deleted: true}, orphan: {Table: uuid.New()},
		},
		tables: map[uuid.UUID]*model.DataTable{
			private: {Id: private, Name: "Pay", CreatedBy: maker, Visibility: model.VisibilityPrivate, GeneralLevel: model.GeneralEdit},
			shared:  {Id: shared, Name: "Projects", CreatedBy: maker, Visibility: model.VisibilityWorkspace, GeneralLevel: model.GeneralEdit},
		},
		fields: map[uuid.UUID][]*model.Field{shared: {name}, private: {pname}},
		cells: map[uuid.UUID]string{
			secret: `{"` + pname.Id.String() + `":"Raises"}`, open: `{"` + name.Id.String() + `":"Launch"}`,
			binned: `{"` + name.Id.String() + `":"Gone"}`,
		},
	}
	w.install(t)
	asked := strings.ToUpper(open.String())
	ids := []string{secret.String(), asked, binned.String(), orphan.String(), "not-a-row"}
	got, named, err := ReadableRowTitles(context.Background(), accessBusiness.Subject{UserUUID: member.String()}, ids)
	if err != nil || !named {
		t.Fatalf("a member's page: named %v, %v", named, err)
	}
	if r, ok := got[asked]; !ok || r.Title != "Launch" || r.TableName != "Projects" || r.Table != shared || r.Deleted {
		t.Errorf("a workspace table's row, as asked: %+v (found %v)", r, ok)
	}
	if len(got) != 1 {
		t.Errorf("a member opens %d of the rows, want the workspace table's live one: %+v", len(got), got)
	}
	if w.homeReads != 1 || w.tableReads != 1 || w.fieldReads != 1 || w.cellReads != 1 {
		t.Errorf("read the homes %d, the tables %d, the fields %d and the cells %d times; want once each",
			w.homeReads, w.tableReads, w.fieldReads, w.cellReads)
	}
	for who, admin := range map[uuid.UUID]bool{maker: false, member: true} {
		got, _, err := ReadableRowTitles(context.Background(), accessBusiness.Subject{UserUUID: who.String(), Admin: admin}, ids)
		if err != nil {
			t.Fatal(err)
		}
		if r := got[secret.String()]; r.Title != "Raises" || r.TableName != "Pay" || len(got) != 2 {
			t.Errorf("the maker or an admin (%v) on a private table's row: %+v of %d", admin, r, len(got))
		}
	}

	oldFields := fieldsOfTables
	fieldsOfTables = func(context.Context, []uuid.UUID) (map[uuid.UUID][]*model.Field, error) {
		return nil, errors.New("store down")
	}
	got, named, err = ReadableRowTitles(context.Background(), accessBusiness.Subject{UserUUID: member.String()}, ids)
	fieldsOfTables = oldFields
	if err != nil || named {
		t.Errorf("names that can't be read: named %v, %v; want the rows decided, unnamed", named, err)
	}
	if r, ok := got[asked]; !ok || r.Title != "" || r.Table != shared || len(got) != 1 {
		t.Errorf("an unnamed page: %+v", got)
	}

	rowHomes = func(context.Context, []uuid.UUID) (map[uuid.UUID]model.RowHome, error) {
		return nil, errors.New("store down")
	}
	if _, _, err := ReadableRowTitles(context.Background(), accessBusiness.Subject{UserUUID: member.String()}, ids); err == nil {
		t.Error("a decision that couldn't be read came back without its error")
	}
}

// A member's rows carry how many comments their open threads hold; counts that
// can't be read leave the rows as they are, never failing the read. Each
// commented cell carries its own count, read in the same one query (the grid
// marks the cell, gsheets-collab-02).
func TestRowsCarryTheirCommentCounts(t *testing.T) {
	old := rowCommentCounts
	t.Cleanup(func() { rowCommentCounts = old })
	a, b := uuid.New(), uuid.New()
	rows := []*model.Row{{Id: a}, {Id: b}}
	rowCommentCounts = func(_ context.Context, ids []string) (map[string]map[string]int, error) {
		if len(ids) != 2 {
			t.Errorf("counted %d rows", len(ids))
		}
		// Two on the row itself, one on its Status cell and two on its Amount
		// cell: the row says five, and each cell its own.
		return map[string]map[string]int{a.String(): {"": 2, "status": 1, "amount": 2}}, nil
	}
	WithCommentCounts(context.Background(), rows)
	if rows[0].Comments != 5 || rows[1].Comments != 0 {
		t.Errorf("counts %d and %d", rows[0].Comments, rows[1].Comments)
	}
	if got := rows[0].CellComments; len(got) != 2 || got["status"] != 1 || got["amount"] != 2 {
		t.Errorf("the cells' counts are %v, want status 1 and amount 2 (the row's own threads mark no cell)", got)
	}
	if rows[1].CellComments != nil {
		t.Errorf("a row with no comments carries cell counts %v", rows[1].CellComments)
	}
	rowCommentCounts = func(context.Context, []string) (map[string]map[string]int, error) { return nil, errors.New("down") }
	fresh := []*model.Row{{Id: a}}
	WithCommentCounts(context.Background(), fresh)
	if fresh[0].Comments != 0 || fresh[0].CellComments != nil {
		t.Error("a count that couldn't be read was guessed")
	}
	WithCommentCounts(context.Background(), nil) // nothing to count asks nothing
}
