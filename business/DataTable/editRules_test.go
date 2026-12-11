package business

import (
	"encoding/json"
	"testing"

	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// The edit rules' one decision (gsheets-collab-05): a column rule names who
// edits a column, a row rule leaves a row to whoever added it and the people
// in its assignee column, and owners and admins are never asked.

func people(ids ...uuid.UUID) json.RawMessage {
	refs := make([]map[string]string, len(ids))
	for i, id := range ids {
		refs[i] = map[string]string{"id": id.String(), "type": "user"}
	}
	b, _ := json.Marshal(refs)
	return b
}

func wholeRowChange(row uuid.UUID, before, after string) model.Change {
	c := model.Change{Row: row, Field: model.WholeRow}
	if before != "" {
		c.Before = json.RawMessage(before)
	}
	if after != "" {
		c.After = json.RawMessage(after)
	}
	return c
}

func TestEditRulesDecideEachChangeByItsColumnAndItsRow(t *testing.T) {
	asha, ravi, priya := uuid.New(), uuid.New(), uuid.New()
	budget, owner, notes := uuid.New().String(), uuid.New(), uuid.New().String()
	ownerField := owner.String()
	row, other, made := uuid.New(), uuid.New(), uuid.New()
	columns := &model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{budget: {ravi}}}
	empty := &model.EditRules{RowsBy: model.RowsByAnyone, Columns: map[string][]uuid.UUID{budget: {}}}
	rows := &model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &owner, Columns: map[string][]uuid.UUID{}}
	owners := map[uuid.UUID]model.RowOwner{
		row:   {CreatedBy: &priya, Assignee: people(asha)},
		other: {CreatedBy: &priya},
	}
	defaults := map[string]json.RawMessage{budget: json.RawMessage(`100`)}
	cell := func(r uuid.UUID, f string) model.Change {
		return model.Change{Row: r, Field: f, Before: json.RawMessage(`1`), After: json.RawMessage(`2`)}
	}
	cases := []struct {
		name    string
		rules   *model.EditRules
		people  []uuid.UUID
		changes []model.Change
		want    editLock
	}{
		{"no rules: every change passes", nil, []uuid.UUID{asha}, []model.Change{cell(row, budget)}, editLock{}},
		{"a locked column refuses a person it doesn't name", columns, []uuid.UUID{asha}, []model.Change{cell(row, notes), cell(row, budget)}, editLock{Column: budget}},
		{"a locked column takes the people it names", columns, []uuid.UUID{ravi}, []model.Change{cell(row, budget)}, editLock{}},
		{"a column locked to nobody refuses every member", empty, []uuid.UUID{ravi}, []model.Change{cell(row, budget)}, editLock{Column: budget}},
		{"a locked column's links are locked too", columns, []uuid.UUID{asha}, []model.Change{{Row: row, Field: model.LinksPrefix + budget}}, editLock{Column: budget}},
		{"a new row may take a locked column's default", columns, []uuid.UUID{asha}, []model.Change{wholeRowChange(made, "", `{"values":{"`+budget+`":100,"`+notes+`":"hi"}}`)}, editLock{}},
		{"a new row may not fill a locked column", columns, []uuid.UUID{asha}, []model.Change{wholeRowChange(made, "", `{"values":{"`+budget+`":250}}`)}, editLock{Column: budget}},
		{"a deleted row isn't a column's edit", columns, []uuid.UUID{asha}, []model.Change{wholeRowChange(row, `{"values":{"`+budget+`":250}}`, `{"deleted":true}`)}, editLock{}},
		{"a row rule refuses someone else's row", rows, []uuid.UUID{ravi}, []model.Change{cell(row, notes)}, editLock{Row: row}},
		{"a row rule takes the person who added it", rows, []uuid.UUID{priya}, []model.Change{cell(row, notes), cell(other, notes)}, editLock{}},
		{"a row rule takes the people in its assignee column", rows, []uuid.UUID{asha}, []model.Change{cell(row, notes)}, editLock{}},
		{"an assignee is who it was before the change", rows, []uuid.UUID{ravi}, []model.Change{{Row: row, Field: ownerField, Before: people(asha), After: people(ravi)}}, editLock{Row: row}},
		{"an assignee taken off may still be the one taking themselves off", rows, []uuid.UUID{asha}, []model.Change{{Row: row, Field: ownerField, Before: people(asha), After: people()}}, editLock{}},
		{"a row rule refuses deleting someone else's row", rows, []uuid.UUID{ravi}, []model.Change{wholeRowChange(other, `{"values":{}}`, `{"deleted":true}`)}, editLock{Row: other}},
		{"a row rule refuses bringing back someone else's row", rows, []uuid.UUID{ravi}, []model.Change{wholeRowChange(other, `{"deleted":true}`, `{"values":{}}`)}, editLock{Row: other}},
		{"a row rule refuses someone else's row's links", rows, []uuid.UUID{ravi}, []model.Change{{Row: other, Field: model.LinksPrefix + notes}}, editLock{Row: other}},
		{"anyone who edits rows adds them, and fills the rows they add", rows, []uuid.UUID{ravi}, []model.Change{wholeRowChange(made, "", `{"values":{}}`), cell(made, notes)}, editLock{}},
		{"a place and a column aren't a row's edit", rows, []uuid.UUID{ravi}, []model.Change{{Row: other, Field: model.FieldPosition}, {Row: other, Field: model.FieldColumn}}, editLock{}},
		{"a row of another table (a link's far side) is its own table's", rows, []uuid.UUID{ravi}, []model.Change{{Row: uuid.New(), Field: model.LinksPrefix + notes}}, editLock{}},
		{"an agent is refused what the person who asked it may not do", columns, []uuid.UUID{ravi, asha}, []model.Change{cell(row, budget)}, editLock{Column: budget}},
		{"nobody left to ask (owners and admins) passes", columns, nil, []model.Change{cell(row, budget)}, editLock{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, locked := decideEdits(c.rules, c.people, c.changes, madeRows(c.changes), owners, defaults)
			if locked != (c.want != editLock{}) || got != c.want {
				t.Fatalf("decideEdits = %+v (locked %v), want %+v", got, locked, c.want)
			}
		})
	}
}

func TestEditRulesReadTheRowsTheyRuleOnlyOnceAndNeverANewOne(t *testing.T) {
	owner := uuid.New()
	rows := &model.EditRules{RowsBy: model.RowsByOwner, AssigneeField: &owner}
	a, b, made := uuid.New(), uuid.New(), uuid.New()
	changes := []model.Change{
		{Row: a, Field: uuid.NewString()}, {Row: a, Field: uuid.NewString()},
		wholeRowChange(made, "", `{"values":{}}`), {Row: made, Field: uuid.NewString()},
		{Row: b, Field: model.FieldPosition}, wholeRowChange(b, `{"values":{}}`, `{"deleted":true}`),
	}
	got := rowsToRule(rows, changes, madeRows(changes))
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("rowsToRule = %v, want [%v %v]", got, a, b)
	}
	if got := rowsToRule(&model.EditRules{RowsBy: model.RowsByAnyone}, changes, madeRows(changes)); len(got) != 0 {
		t.Fatalf("rowsToRule without a row rule = %v, want none", got)
	}
}

func TestOwnersAndAdminsAreNeverAskedByAnEditRule(t *testing.T) {
	owner, member, admin := uuid.New(), uuid.New(), uuid.New()
	tb := &model.DataTable{Id: uuid.New(), CreatedBy: owner, Visibility: model.VisibilityWorkspace}
	cases := []struct {
		name  string
		actor Actor
		also  *Actor
		want  int
	}{
		{"the table's owner", Actor{UserID: owner}, nil, 0},
		{"an admin", Actor{UserID: admin, IsAdmin: true}, nil, 0},
		{"a member", Actor{UserID: member}, nil, 1},
		{"an owner's agent asked by a member", Actor{UserID: owner}, &Actor{UserID: member}, 1},
		{"a member's agent asked by an admin", Actor{UserID: member}, &Actor{UserID: admin, IsAdmin: true}, 1},
		{"an owner's agent asked by an admin", Actor{UserID: owner}, &Actor{UserID: admin, IsAdmin: true}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := peopleToRule(tb, c.actor, c.also); len(got) != c.want {
				t.Fatalf("peopleToRule = %v, want %d people", got, c.want)
			}
		})
	}
}

func TestAnEditRulesRefusalSaysWhatIsLockedAndWhoCanChangeIt(t *testing.T) {
	cases := []struct{ got, want string }{
		{tableAccess.ColumnLocked("Budget", []string{"Asha Rao", "Ravi K"}, "Priya Shah"),
			`The "Budget" column is locked: only Asha Rao and Ravi K edit it. Priya Shah (the table's owner) or an admin can change that.`},
		{tableAccess.ColumnLocked("Budget", nil, ""),
			`The "Budget" column is locked: only the table's owner and admins edit it. They can change that.`},
		{tableAccess.ColumnLocked("Budget", []string{"Asha Rao", "Ravi K", "Mo"}, ""),
			`The "Budget" column is locked: only Asha Rao, Ravi K and Mo edit it. The table's owner or an admin can change that.`},
		{tableAccess.RowLocked("Owner", "Priya Shah"),
			`This row is locked: only the person who added it, or the people in its "Owner" column, edit it. Priya Shah (the table's owner) or an admin can change that.`},
		{tableAccess.RowLocked("", ""),
			`This row is locked: only the person who added it edits it. The table's owner or an admin can change that.`},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got  %q\nwant %q", c.got, c.want)
		}
	}
	refused := lockedErr("words")
	if !IsForbidden(refused) {
		t.Fatal("an edit rule's refusal must stay a refusal for every caller that asks IsForbidden")
	}
	if words, ok := tableAccess.RefusalWords(refused); !ok || words != "words" {
		t.Fatalf("RefusalWords = %q, %v", words, ok)
	}
	if words, ok := tableAccess.RefusalWords(batchErr(refused)); !ok || words != "words" {
		t.Fatalf("a batch's refusal by an edit rule lost its words: %q, %v", words, ok)
	}
	if words, ok := tableAccess.RefusalWords(singleRowErr(refused, "failed to update row")); !ok || words != "words" {
		t.Fatalf("a row's refusal by an edit rule lost its words: %q, %v", words, ok)
	}
}

// TestANewRowsLinkCellsAreRuledByTheirColumnOnly (CR-641 F1): a new row's
// link cells, ruled apart from its making (linksEditRules), name the rows the
// write made (tableCells.made): the row rule asks no owner for them and
// never refuses them, while a locked column still does.
func TestANewRowsLinkCellsAreRuledByTheirColumnOnly(t *testing.T) {
	ben, made, old, field := uuid.New(), uuid.New(), uuid.New(), uuid.NewString()
	cells := tableCells{changes: []model.Change{{Row: made, Field: model.LinksPrefix + field}, {Row: old, Field: model.LinksPrefix + field}}, made: map[uuid.UUID]bool{made: true}}
	rows := &model.EditRules{RowsBy: model.RowsByOwner}
	if got := rowsToRule(rows, cells.changes, cells.madeRows()); len(got) != 1 || got[0] != old {
		t.Fatalf("rowsToRule = %v, want only the row the write didn't make, %v", got, old)
	}
	owners := map[uuid.UUID]model.RowOwner{made: {}, old: {CreatedBy: &ben}}
	if lock, locked := decideEdits(rows, []uuid.UUID{ben}, cells.changes, cells.madeRows(), owners, nil); locked {
		t.Fatalf("a new row's link cell under a row rule: refused %+v, want let", lock)
	}
	locked := &model.EditRules{RowsBy: model.RowsByOwner, Columns: map[string][]uuid.UUID{field: {}}}
	if lock, refused := decideEdits(locked, []uuid.UUID{ben}, cells.changes[:1], cells.madeRows(), owners, nil); !refused || lock.Column != field {
		t.Fatalf("a new row's link cell in a locked column: %+v (refused %v), want the column refused", lock, refused)
	}
}
