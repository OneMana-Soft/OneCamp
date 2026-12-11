//go:build integration

package business

// The edit rules on a row's page and on the far side of a link (V-1518,
// V-1519; CR-621 L10's server check), against Postgres 12 with every
// migration. A row rule leaves a row to whoever added it and its assignees:
// its page (the record's body) is the row's too, so no one else makes or edits
// it. A link shows on both sides: linking from one table changes the column
// showing those links in the other, so the other table's column and row
// rules are asked of the rows there, as a write of them would be.

import (
	"context"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// farScene is two tables: Vendors (A, Ana's), with an Owner people column a
// row rule may read, and Budget (B, Cal's), whose Vendor relation an admin
// (Dee) made two-way, so Vendors shows Budget's links in its own column. Ben
// is a member of both.
type farScene struct {
	w                  *relationWorld
	ana, ben, cal, dee Actor
	vendors, budget    *model.DataTable
	vOwner, vBudget    *model.Field // Vendors' people column, and the one showing Budget's links
	bVendor            *model.Field // Budget's relation to Vendors
	madeDocs           int          // row pages' docs made in the graph (stubbed)
}

func newFarScene(t *testing.T) *farScene {
	t.Helper()
	w := newRelationWorld(t)
	person := func(name string, admin bool) Actor {
		id := uuid.New()
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(w.ctx, `
			INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"@example.test", name, name); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		return Actor{UserID: id, IsAdmin: admin}
	}
	s := &farScene{w: w, ana: person("ana", false), ben: person("ben", false), cal: person("cal", false), dee: person("dee", true)}
	var err error
	if s.vendors, err = CreateTable(w.ctx, TableInput{Name: "Vendors", Visibility: "workspace"}, s.ana); err != nil {
		t.Fatalf("Vendors: %v", err)
	}
	if s.budget, err = CreateTable(w.ctx, TableInput{Name: "Budget", Visibility: "workspace"}, s.cal); err != nil {
		t.Fatalf("Budget: %v", err)
	}
	if s.vOwner, err = CreateField(w.ctx, s.vendors.Id, FieldInput{Name: "Owner", Type: model.FieldPeople}, s.ana); err != nil {
		t.Fatalf("Vendors' Owner: %v", err)
	}
	if s.bVendor, err = CreateField(w.ctx, s.budget.Id, FieldInput{Name: "Vendor", Type: model.FieldRelation, Config: map[string]interface{}{
		"relation_target": "table", "table_id": s.vendors.Id.String(), "two_way": true}}, s.dee); err != nil {
		t.Fatalf("Budget's two-way Vendor: %v", err)
	}
	s.vBudget = w.otherSide(s.vendors, s.bVendor)

	oldHosted, oldDoc, oldPublish := ensureHostedDoc, pageDocOf, publishPage
	t.Cleanup(func() { ensureHostedDoc, pageDocOf, publishPage = oldHosted, oldDoc, oldPublish })
	ensureHostedDoc = func(_ context.Context, _ docBusiness.Host, _ string) (string, bool, error) {
		s.madeDocs++
		return uuid.NewString(), true, nil
	}
	pageDocOf = func(_ context.Context, _ docBusiness.Host, id string) (*dgraphStruct.DgraphDoc, error) {
		return &dgraphStruct.DgraphDoc{Uuid: id}, nil
	}
	publishPage = func(string, interface{}) {}
	return s
}

// row adds a row to tb for who.
func (s *farScene) row(t *testing.T, tb *model.DataTable, who Actor, values map[string]interface{}) uuid.UUID {
	t.Helper()
	r, err := CreateRow(s.w.ctx, tb.Id, RowInput{Values: values}, who)
	if err != nil {
		t.Fatalf("a row in %s: %v", tb.Name, err)
	}
	return r.Id
}

// rules sets tb's edit rules, as its owner would.
func (s *farScene) rules(t *testing.T, tb *model.DataTable, rules model.EditRules) {
	t.Helper()
	if rules.Columns == nil {
		rules.Columns = map[string][]uuid.UUID{}
	}
	if rules.RowsBy == "" {
		rules.RowsBy = model.RowsByAnyone // a column rule alone: no row rule
	}
	if _, _, err := model.SetEditRules(s.w.ctx, tb.Id, tb.CreatedBy, rules, func(_, _ model.EditRules) error { return nil }); err != nil {
		t.Fatalf("%s's rules: %v", tb.Name, err)
	}
}

// linked is whether Budget's row links to Vendors' row (Vendor's links).
func (s *farScene) linked(t *testing.T, budgetRow, vendorRow uuid.UUID) bool {
	t.Helper()
	var n int
	if err := postgresInit.DBConn.SqlDB.QueryRowContext(s.w.ctx, `SELECT count(*) FROM data_table_links WHERE field_id = $1 AND from_row = $2 AND to_row = $3`,
		s.bVendor.Id, budgetRow, vendorRow).Scan(&n); err != nil {
		t.Fatalf("reading the links: %v", err)
	}
	return n > 0
}

// rowsIn is how many rows tb has, in the trash or not.
func (s *farScene) rowsIn(t *testing.T, tb *model.DataTable) int {
	t.Helper()
	var n int
	if err := postgresInit.DBConn.SqlDB.QueryRowContext(s.w.ctx, `SELECT count(*) FROM data_table_rows WHERE table_id = $1`, tb.Id).Scan(&n); err != nil {
		t.Fatalf("counting %s's rows: %v", tb.Name, err)
	}
	return n
}

// inTable is an edit rule's words as someone writing in another table reads
// them: naming the table the rule lives on.
func inTable(table, words string) string {
	return `In "` + table + `", ` + strings.ToLower(words[:1]) + words[1:]
}

// refusedIn is err as the edit rules' refusal in words.
func refusedIn(t *testing.T, what string, err error, words string) {
	t.Helper()
	got, ok := tableAccess.RefusalWords(err)
	if !ok || got != words || !IsForbidden(err) {
		t.Fatalf("%s: %v (refusal %v), want the edit rules' refusal %q", what, err, ok, words)
	}
}

// TestARowRuleLeavesARowsPageToItsOwnPeople: under a row rule, a member who
// neither added a row nor is among its assignees is refused its page as its
// cells are, in the rule's words, by the server (CR-621 L10: the record still
// offers "Write a page for this row"): making it is refused (a 403 carrying
// the words: the controller answers IsPageReadOnly so), the record's level
// for them is "comment", and the row's decision, which the page's live
// session asks, is Comment (they read and comment, never edit). Whoever added
// it, its assignees, the table's owner and an admin make and edit it. A
// column rule alone never touches a page.
func TestARowRuleLeavesARowsPageToItsOwnPeople(t *testing.T) {
	s := newFarScene(t)
	ctx, owner := s.w.ctx, s.vOwner.Id.String()
	crate := s.row(t, s.vendors, s.ana, map[string]interface{}{"Name": "Crate"})
	s.rules(t, s.vendors, model.EditRules{Columns: map[string][]uuid.UUID{owner: {}}})
	if _, _, err := EnsureRowPageFor(ctx, subjectOf(s.ben), s.vendors.Id, crate); err != nil {
		t.Fatalf("a column rule alone, ben writing a page for ana's row: %v", err)
	}

	acme := s.row(t, s.vendors, s.ana, map[string]interface{}{owner: []string{s.cal.UserID.String()}})
	bolt := s.row(t, s.vendors, s.ben, nil)
	s.rules(t, s.vendors, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &s.vOwner.Id})
	words := tableAccess.RowLocked("Owner", "ana")

	d, err := decideRow(ctx, subjectOf(s.ben), acme)
	if err != nil || d.Level != accessBusiness.LevelComment {
		t.Fatalf("ana's row decided for ben, as the page's live session asks: level %v (%v), want comment: a row rule leaves him reading and commenting, never editing its page", d.Level, err)
	}
	page, err := RowPageFor(ctx, subjectOf(s.ben), s.vendors.Id, acme)
	if err != nil || page.Level != "comment" {
		t.Fatalf("ana's row's record for ben: %+v (%v), want the level \"comment\", so it offers him no page to write", page, err)
	}
	before := s.madeDocs
	_, _, err = EnsureRowPageFor(ctx, subjectOf(s.ben), s.vendors.Id, acme)
	refusedIn(t, "ben writing a page for ana's row", err, words)
	if !IsPageReadOnly(err) {
		t.Fatalf("ben's refusal %v isn't one the controller answers with a 403 carrying its words (IsPageReadOnly)", err)
	}
	if s.madeDocs != before {
		t.Fatalf("ben's refused page made %d docs, want none", s.madeDocs-before)
	}

	for _, c := range []struct {
		who  string
		a    Actor
		row  uuid.UUID
		made bool
	}{{"ben, who added Bolt", s.ben, bolt, true}, {"cal, in Acme's Owner column", s.cal, acme, true}, {"ana, the table's owner", s.ana, acme, false}, {"dee, an admin", s.dee, acme, false}} {
		if d, err := decideRow(ctx, subjectOf(c.a), c.row); err != nil || d.Level < accessBusiness.LevelEdit {
			t.Fatalf("%s: the row's level %v (%v), want edit", c.who, d.Level, err)
		}
		if _, made, err := EnsureRowPageFor(ctx, subjectOf(c.a), s.vendors.Id, c.row); err != nil || made != c.made {
			t.Fatalf("%s writing the row's page: made %v (%v), want made %v", c.who, made, err, c.made)
		}
		if page, err := RowPageFor(ctx, subjectOf(c.a), s.vendors.Id, c.row); err != nil || page.Level != "edit" {
			t.Fatalf("%s: the record's page %+v (%v), want the level \"edit\"", c.who, page, err)
		}
	}
}

// TestARowRuleDecidesManyRowsPagesInOneReadOfItsRules: deciding a member's
// rows at once (the Access Resolver's table_row, as notices, threads and the
// pages' live sessions ask) reads the table's rules once and its rows' owners
// once, whatever the number of rows: never once a row.
func TestARowRuleDecidesManyRowsPagesInOneReadOfItsRules(t *testing.T) {
	s := newFarScene(t)
	const n = 30
	ids := make([]string, n)
	for i := range ids {
		ids[i] = s.row(t, s.vendors, s.ana, nil).String()
	}
	s.rules(t, s.vendors, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &s.vOwner.Id})
	calls := integration.CountStoreCalls(t, s.w.env, noGraph)
	got, err := rowKind{}.DecideMany(calls.Context(s.w.ctx), subjectOf(s.ben), ids)
	settled(calls)
	if err != nil || len(got) != n {
		t.Fatalf("ben's %d rows decided: %d (%v)", n, len(got), err)
	}
	for _, id := range ids {
		if got[id].Level != accessBusiness.LevelComment {
			t.Fatalf("ana's row %s for ben: level %v, want comment under the row rule", id, got[id].Level)
		}
	}
	rules, owners := calls.Sent(tableDomain.EditRulesSQL), calls.Sent(tableDomain.RowOwnersSQL)
	t.Logf("%d rows decided: %d reads of the rules, %d of the rows' owners, %d statements", n, rules, owners, calls.Statements())
	if rules != 1 || owners != 1 {
		t.Fatalf("deciding %d rows read the rules %d times and the owners %d times, want 1 and 1", n, rules, owners)
	}
}

// TestALinkIsRuledOnItsFarSideToo: a link changes the column showing it in
// the other table, so that table's rules are asked of its rows there, as a
// write of them would be: its locked column, and its row rule on another
// person's row, refuse a member (and the linking table's owner, who doesn't
// manage it) linking or unlinking from either side, in that table's words,
// and nothing changes on either side. The far table's owner and an admin
// link; a member links the rows the far rule leaves to them. An undo of a
// link, and a new row made with links, are the same write. A one-way link shows nothing in the far table, so
// its rules aren't asked.
func TestALinkIsRuledOnItsFarSideToo(t *testing.T) {
	s := newFarScene(t)
	ctx, owner := s.w.ctx, s.vOwner.Id.String()
	acme := s.row(t, s.vendors, s.ana, nil)
	crate := s.row(t, s.vendors, s.ana, nil)
	bolt := s.row(t, s.vendors, s.ben, nil)
	dynamo := s.row(t, s.vendors, s.ben, nil)
	desks := s.row(t, s.budget, s.ben, nil)
	chairs := s.row(t, s.budget, s.cal, nil)
	link := func(who Actor, row uuid.UUID, add, remove []uuid.UUID) error {
		_, _, err := ChangeLinks(ctx, s.budget.Id, row, s.bVendor.Id, add, remove, who)
		return err
	}
	// Ben's link before any rule, for undo.
	early, _, err := ChangeLinks(ctx, s.budget.Id, desks, s.bVendor.Id, []uuid.UUID{bolt}, nil, s.ben)
	if err != nil || early.ChangeSet == nil {
		t.Fatalf("ben linking Desks to Bolt before any rule: %v", err)
	}

	// Vendors locks the column showing Budget's links.
	s.rules(t, s.vendors, model.EditRules{Columns: map[string][]uuid.UUID{s.vBudget.Id.String(): {}}})
	columnWords := inTable("Vendors", tableAccess.ColumnLocked(s.vBudget.Name, nil, "ana"))
	refusedIn(t, "ben linking Desks to Acme", link(s.ben, desks, []uuid.UUID{acme}, nil), columnWords)
	refusedIn(t, "cal, Budget's owner, linking Desks to Acme", link(s.cal, desks, []uuid.UUID{acme}, nil), columnWords)
	if s.linked(t, desks, acme) {
		t.Fatalf("a refused link was made")
	}
	if err := link(s.ana, desks, []uuid.UUID{acme}, nil); err != nil || !s.linked(t, desks, acme) {
		t.Fatalf("ana, Vendors' owner, linking Desks to Acme: %v", err)
	}
	refusedIn(t, "ben unlinking Desks from Acme", link(s.ben, desks, nil, []uuid.UUID{acme}), columnWords)
	if !s.linked(t, desks, acme) {
		t.Fatalf("a refused unlink took the link away")
	}
	_, err = Undo(ctx, s.budget.Id, early.ChangeSet, s.ben)
	refusedIn(t, "ben undoing his link of Desks to Bolt", err, columnWords)
	if !s.linked(t, desks, bolt) {
		t.Fatalf("a refused undo took the link away")
	}
	if err := link(s.dee, chairs, []uuid.UUID{crate}, nil); err != nil {
		t.Fatalf("dee, an admin, linking Chairs to Crate: %v", err)
	}

	// Vendors leaves each row to whoever added it and its Owner column.
	s.rules(t, s.vendors, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &s.vOwner.Id})
	rowWords := inTable("Vendors", tableAccess.RowLocked("Owner", "ana"))
	refusedIn(t, "ben linking Desks to ana's Crate", link(s.ben, desks, []uuid.UUID{crate}, nil), rowWords)
	refusedIn(t, "cal, Budget's owner, linking Desks to ana's Crate", link(s.cal, desks, []uuid.UUID{crate}, nil), rowWords)
	refusedIn(t, "ben unlinking Desks from ana's Acme", link(s.ben, desks, nil, []uuid.UUID{acme}), rowWords)
	if s.linked(t, desks, crate) || !s.linked(t, desks, acme) {
		t.Fatalf("a refused link or unlink changed Desks' links")
	}
	rows := s.rowsIn(t, s.budget)
	_, err = CreateRow(ctx, s.budget.Id, RowInput{Values: map[string]interface{}{s.bVendor.Id.String(): []string{crate.String()}}}, s.ben)
	refusedIn(t, "ben making a Budget row linked to ana's Crate", err, rowWords)
	if s.rowsIn(t, s.budget) != rows {
		t.Fatalf("a refused linked row was made")
	}
	if _, err := CreateRow(ctx, s.budget.Id, RowInput{Values: map[string]interface{}{s.bVendor.Id.String(): []string{bolt.String()}}}, s.ben); err != nil {
		t.Fatalf("ben making a Budget row linked to Bolt, which he added: %v", err)
	}
	if err := link(s.ben, desks, []uuid.UUID{dynamo}, nil); err != nil || !s.linked(t, desks, dynamo) {
		t.Fatalf("ben linking Desks to Dynamo, which he added: %v", err)
	}
	if _, err := PatchRow(ctx, s.vendors.Id, crate, map[string]interface{}{owner: []string{s.ben.UserID.String()}}, s.ana); err != nil {
		t.Fatalf("ana making ben Crate's owner: %v", err)
	}
	if err := link(s.ben, desks, []uuid.UUID{crate}, nil); err != nil {
		t.Fatalf("ben, now in Crate's Owner column, linking Desks to it: %v", err)
	}

	// From Vendors' side: Budget's rules decide Budget's rows.
	s.rules(t, s.vendors, model.EditRules{})
	s.rules(t, s.budget, model.EditRules{Columns: map[string][]uuid.UUID{s.bVendor.Id.String(): {}}})
	_, _, err = ChangeLinks(ctx, s.vendors.Id, acme, s.vBudget.Id, []uuid.UUID{chairs}, nil, s.ana)
	refusedIn(t, "ana, Vendors' owner, linking Acme to Budget's Chairs", err, inTable("Budget", tableAccess.ColumnLocked("Vendor", nil, "cal")))
	if s.linked(t, chairs, acme) {
		t.Fatalf("a refused link from Vendors' side was made")
	}
	if _, _, err := ChangeLinks(ctx, s.vendors.Id, acme, s.vBudget.Id, []uuid.UUID{chairs}, nil, s.cal); err != nil || !s.linked(t, chairs, acme) {
		t.Fatalf("cal, Budget's owner, linking Acme to Chairs from Vendors: %v", err)
	}

	// A one-way link: nothing in Vendors shows it.
	s.rules(t, s.budget, model.EditRules{})
	s.rules(t, s.vendors, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &s.vOwner.Id, Columns: map[string][]uuid.UUID{s.vBudget.Id.String(): {}}})
	supplier, err := CreateField(ctx, s.budget.Id, FieldInput{Name: "Supplier", Type: model.FieldRelation, Config: map[string]interface{}{
		"relation_target": "table", "table_id": s.vendors.Id.String()}}, s.cal)
	if err != nil {
		t.Fatalf("Budget's one-way Supplier: %v", err)
	}
	if _, _, err := ChangeLinks(ctx, s.budget.Id, desks, supplier.Id, []uuid.UUID{acme}, nil, s.ben); err != nil {
		t.Fatalf("ben linking Desks to ana's Acme one way, which Vendors doesn't show: %v", err)
	}
}

// TestALinkCallAsksTheFarTablesRulesOnceForAllItsRows: one link call
// touching many rows of the far table reads that table's rules once and its
// rows' owners once (id = ANY), the same for one row as for forty: never once
// a row (V-1520's lesson).
func TestALinkCallAsksTheFarTablesRulesOnceForAllItsRows(t *testing.T) {
	s := newFarScene(t)
	const n = 40
	vendors := make([]uuid.UUID, n)
	for i := range vendors {
		vendors[i] = s.row(t, s.vendors, s.ben, nil)
	}
	desks := s.row(t, s.budget, s.ben, nil)
	s.rules(t, s.vendors, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &s.vOwner.Id})
	for _, c := range []struct {
		name string
		add  []uuid.UUID
	}{{"one vendor", vendors[:1]}, {"39 vendors", vendors[1:]}} {
		calls := integration.CountStoreCalls(t, s.w.env, noGraph)
		_, done, err := ChangeLinks(calls.Context(s.w.ctx), s.budget.Id, desks, s.bVendor.Id, c.add, nil, s.ben)
		settled(calls)
		if err != nil || done.Added != len(c.add) {
			t.Fatalf("ben linking Desks to %s he added: %d linked (%v)", c.name, done.Added, err)
		}
		rules, owners := calls.Sent(tableDomain.EditRulesSQL), calls.Sent(tableDomain.RowOwnersSQL)
		t.Logf("linking %s: %d reads of the rules, %d of the rows' owners, %d statements", c.name, rules, owners, calls.Statements())
		if rules != 2 || owners != 1 {
			t.Fatalf("linking %s read the rules %d times and the rows' owners %d times, want 2 (Budget's, Vendors') and 1 (Vendors' rows, at once)", c.name, rules, owners)
		}
	}
}
