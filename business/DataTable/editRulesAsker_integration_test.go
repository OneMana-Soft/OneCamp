//go:build integration

package business

// The edit rules on a new row's links and on an agent's asker, at both ends
// of a link (CR-641 and CR-642 on V-1518 + V-1519), against Postgres 12 with
// every migration, on farScene's tables. A row the write itself makes is
// its own: a row rule never asks about it, so its link cells are ruled by
// their column alone, and no one's owners are read for it. An agent asked
// by someone other than its sponsor (AlsoFor) is ruled as both, in every
// table a link reaches, and one call ruling rows of several row-ruled
// tables judges each by its own rows' owners.

import (
	"testing"

	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// rowLinking is a new row whose relation cells link these rows, by field.
func rowLinking(links map[*model.Field][]uuid.UUID) RowInput {
	values := map[string]interface{}{}
	for f, rows := range links {
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.String()
		}
		values[f.Id.String()] = ids
	}
	return RowInput{Values: values}
}

// TestAnAgentAskedByAMemberMakesALinkedRowUnderARowRule (CR-641 F1, CR-642
// F1): cal's agent, asked by ben (AlsoFor; the agent writes as cal, who adds
// the row), makes a Budget row linked to Acme while Budget's row rule is on.
// The row is the write's own, so it is made, linked, as the same row without
// the link is. Budget's locked Vendor column still refuses its link, in
// Budget's words, and Vendors' locked column showing Budget's links refuses
// it in Vendors' words; nothing is made either time.
func TestAnAgentAskedByAMemberMakesALinkedRowUnderARowRule(t *testing.T) {
	s := newFarScene(t)
	acme := s.row(t, s.vendors, s.ana, nil)
	agent := AlsoFor(s.w.ctx, s.ben)
	s.rules(t, s.budget, model.EditRules{RowsBy: model.RowsByOwner})
	if _, err := CreateRow(agent, s.budget.Id, RowInput{}, s.cal); err != nil {
		t.Fatalf("cal's agent, asked by ben, making a Budget row with no link: %v", err)
	}
	made, err := CreateRow(agent, s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {acme}}), s.cal)
	if err != nil {
		t.Fatalf("cal's agent, asked by ben, making a Budget row linked to Acme under Budget's row rule: %v, want it made: a row rule never asks about a row the write makes", err)
	}
	if !s.linked(t, made.Id, acme) {
		t.Fatalf("the agent's new Budget row isn't linked to Acme")
	}

	rows := s.rowsIn(t, s.budget)
	s.rules(t, s.budget, model.EditRules{RowsBy: model.RowsByOwner, Columns: map[string][]uuid.UUID{s.bVendor.Id.String(): {}}})
	_, err = CreateRow(agent, s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {acme}}), s.cal)
	refusedIn(t, "cal's agent, asked by ben, making a Budget row linked to Acme with Budget's Vendor column locked", err, tableAccess.ColumnLocked("Vendor", nil, "cal"))

	s.rules(t, s.budget, model.EditRules{RowsBy: model.RowsByOwner})
	s.rules(t, s.vendors, model.EditRules{Columns: map[string][]uuid.UUID{s.vBudget.Id.String(): {}}})
	_, err = CreateRow(agent, s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {acme}}), s.cal)
	refusedIn(t, "cal's agent, asked by ben, making a Budget row linked to Acme with Vendors' column locked", err, inTable("Vendors", tableAccess.ColumnLocked(s.vBudget.Name, nil, "ana")))
	if s.rowsIn(t, s.budget) != rows {
		t.Fatalf("a refused linked row was made")
	}
}

// TestANewRowsLinksReadNoOwnersOfIt (CR-641 F1, the DB line): a row the
// write makes has no owners to read, so making a row with a link in a
// row-ruled table reads Budget's rules once for the row and once with the
// far table's for its links, and no row's owners at all (Vendors has no row
// rule), for a member alone as for an agent asked by him.
func TestANewRowsLinksReadNoOwnersOfIt(t *testing.T) {
	s := newFarScene(t)
	acme := s.row(t, s.vendors, s.ana, nil)
	s.rules(t, s.budget, model.EditRules{RowsBy: model.RowsByOwner})
	for _, c := range []struct {
		who   string
		a     Actor
		asked bool
	}{{"ben", s.ben, false}, {"cal's agent, asked by ben", s.cal, true}} {
		calls := integration.CountStoreCalls(t, s.w.env, noGraph)
		ctx := calls.Context(s.w.ctx)
		if c.asked {
			ctx = AlsoFor(ctx, s.ben)
		}
		made, err := CreateRow(ctx, s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {acme}}), c.a)
		settled(calls)
		if err != nil || !s.linked(t, made.Id, acme) {
			t.Fatalf("%s making a Budget row linked to Acme under Budget's row rule: %v", c.who, err)
		}
		rules, owners := calls.Sent(tableDomain.EditRulesSQL), calls.Sent(tableDomain.RowOwnersSQL)
		t.Logf("%s making a linked row: %d reads of the rules, %d of the rows' owners, %d statements", c.who, rules, owners, calls.Statements())
		if rules != 2 || owners != 0 {
			t.Fatalf("%s making a linked row read the rules %d times and the rows' owners %d times, want 2 (the row's, its links') and 0 (no owner of a row the write makes)", c.who, rules, owners)
		}
	}
}

// TestTheFarSideAsksTheAgentsAskerToo (CR-642 F2): the far table asks an
// agent's asker as it asks the agent. Vendors' column showing Budget's links
// names cal alone: cal links and makes linked rows, but his agent asked by
// ben is refused in Vendors' words, from Ben's existing row and from a new
// one. An admin's agent asked by a member is ruled too: the admin isn't
// asked, the member is.
func TestTheFarSideAsksTheAgentsAskerToo(t *testing.T) {
	s := newFarScene(t)
	acme := s.row(t, s.vendors, s.ana, nil)
	desks := s.row(t, s.budget, s.ben, nil)
	chairs := s.row(t, s.budget, s.ben, nil)
	byBen := AlsoFor(s.w.ctx, s.ben)
	toAcme := func() RowInput { // a new one each time: CreateRow takes the links out of its values (takeLinks)
		return rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {acme}})
	}
	s.rules(t, s.budget, model.EditRules{RowsBy: model.RowsByOwner})
	s.rules(t, s.vendors, model.EditRules{Columns: map[string][]uuid.UUID{s.vBudget.Id.String(): {s.cal.UserID}}})
	calsWords := inTable("Vendors", tableAccess.ColumnLocked(s.vBudget.Name, []string{"cal"}, "ana"))

	if _, err := CreateRow(s.w.ctx, s.budget.Id, toAcme(), s.cal); err != nil {
		t.Fatalf("cal, named on Vendors' column, making a Budget row linked to Acme: %v", err)
	}
	_, err := CreateRow(byBen, s.budget.Id, toAcme(), s.cal)
	refusedIn(t, "cal's agent, asked by ben, who Vendors' column doesn't name, making a Budget row linked to Acme", err, calsWords)
	_, _, err = ChangeLinks(byBen, s.budget.Id, desks, s.bVendor.Id, []uuid.UUID{acme}, nil, s.cal)
	refusedIn(t, "cal's agent, asked by ben, linking Desks to Acme", err, calsWords)
	if s.linked(t, desks, acme) {
		t.Fatalf("a refused link was made")
	}
	if _, _, err := ChangeLinks(s.w.ctx, s.budget.Id, desks, s.bVendor.Id, []uuid.UUID{acme}, nil, s.cal); err != nil || !s.linked(t, desks, acme) {
		t.Fatalf("cal, named on Vendors' column, linking Desks to Acme: %v", err)
	}

	s.rules(t, s.vendors, model.EditRules{Columns: map[string][]uuid.UUID{s.vBudget.Id.String(): {}}})
	lockedWords := inTable("Vendors", tableAccess.ColumnLocked(s.vBudget.Name, nil, "ana"))
	_, err = CreateRow(byBen, s.budget.Id, toAcme(), s.dee)
	refusedIn(t, "dee's agent (an admin), asked by ben, making a Budget row linked to Acme", err, lockedWords)
	_, _, err = ChangeLinks(byBen, s.budget.Id, chairs, s.bVendor.Id, []uuid.UUID{acme}, nil, s.dee)
	refusedIn(t, "dee's agent (an admin), asked by ben, linking Chairs to Acme", err, lockedWords)
	if s.linked(t, chairs, acme) {
		t.Fatalf("a refused link by an admin's agent was made")
	}
	if _, _, err := ChangeLinks(s.w.ctx, s.budget.Id, chairs, s.bVendor.Id, []uuid.UUID{acme}, nil, s.dee); err != nil || !s.linked(t, chairs, acme) {
		t.Fatalf("dee, an admin, linking Chairs to Acme: %v", err)
	}
}

// TestOneCallRulesTwoRowRuledTablesEachByItsOwnOwners (CR-641 F2): one write
// whose links reach two row-ruled tables, Vendors and Projects (both Ana's,
// each with an Owner column its row rule reads), decides each table's rows by
// that table's own rows' owners, in one read of all their owners. Cal's agent
// asked by ben makes Budget rows linked to a vendor and a project: Bolt (ben
// added it, cal is in its Owner column) and a project ana added with both in
// its Owner column are let; Acme, which ana added alone, is refused in
// Vendors' words, and so is ana's own project in Projects' words, whichever
// table the call reads first.
func TestOneCallRulesTwoRowRuledTablesEachByItsOwnOwners(t *testing.T) {
	s := newFarScene(t)
	ctx := s.w.ctx
	projects, err := CreateTable(ctx, TableInput{Name: "Projects", Visibility: "workspace"}, s.ana)
	if err != nil {
		t.Fatalf("Projects: %v", err)
	}
	pOwner, err := CreateField(ctx, projects.Id, FieldInput{Name: "Owner", Type: model.FieldPeople}, s.ana)
	if err != nil {
		t.Fatalf("Projects' Owner: %v", err)
	}
	bProject, err := CreateField(ctx, s.budget.Id, FieldInput{Name: "Project", Type: model.FieldRelation, Config: map[string]interface{}{
		"relation_target": "table", "table_id": projects.Id.String(), "two_way": true}}, s.dee)
	if err != nil {
		t.Fatalf("Budget's two-way Project: %v", err)
	}
	both := []string{s.cal.UserID.String(), s.ben.UserID.String()}
	acme := s.row(t, s.vendors, s.ana, nil)
	bolt := s.row(t, s.vendors, s.ben, map[string]interface{}{s.vOwner.Id.String(): []string{s.cal.UserID.String()}})
	shared := s.row(t, projects, s.ana, map[string]interface{}{pOwner.Id.String(): both})
	anas := s.row(t, projects, s.ana, nil)
	s.rules(t, s.budget, model.EditRules{RowsBy: model.RowsByOwner})
	s.rules(t, s.vendors, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &s.vOwner.Id})
	s.rules(t, projects, model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &pOwner.Id})

	rows := s.rowsIn(t, s.budget)
	calls := integration.CountStoreCalls(t, s.w.env, noGraph)
	_, err = CreateRow(AlsoFor(calls.Context(ctx), s.ben), s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {bolt}, bProject: {anas}}), s.cal)
	settled(calls)
	refusedIn(t, "cal's agent, asked by ben, making a Budget row linked to Bolt and to ana's own project", err, inTable("Projects", tableAccess.RowLocked("Owner", "ana")))
	_, err = CreateRow(AlsoFor(ctx, s.ben), s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {acme}, bProject: {shared}}), s.cal)
	refusedIn(t, "cal's agent, asked by ben, making a Budget row linked to ana's Acme and to the project both own", err, inTable("Vendors", tableAccess.RowLocked("Owner", "ana")))
	if s.rowsIn(t, s.budget) != rows {
		t.Fatalf("a refused linked row was made")
	}
	if owners := calls.Sent(tableDomain.RowOwnersSQL); owners != 1 {
		t.Fatalf("one write reaching two row-ruled tables read their rows' owners %d times, want 1 (Bolt's and the project's, at once)", owners)
	}
	if _, err := CreateRow(AlsoFor(ctx, s.ben), s.budget.Id, rowLinking(map[*model.Field][]uuid.UUID{s.bVendor: {bolt}, bProject: {shared}}), s.cal); err != nil {
		t.Fatalf("cal's agent, asked by ben, making a Budget row linked to Bolt and to the project both own: %v", err)
	}
}
