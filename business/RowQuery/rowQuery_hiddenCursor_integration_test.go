//go:build integration

package business_test

// A cursor row the reader can't see (V-1280). A window whose walk runs out
// of time goes on as the one query from the walk cursor's row: its keys,
// looked up by the id the cursor names. A client writes its cursor, so that
// id may be any row of the table; looked up without the reader's where, a
// row their filter (or @me, read as them) leaves out still gave its keys,
// and the page that came back began where that row sorts. A row the reader
// can't see is a row that isn't there: the same refusal, word for word, as
// a row that never was. A list's next cursor is read the same way.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	rowQuery "github.com/akashc777/OneCamp/business/RowQuery"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// hiddenRows is the table these tests read: few enough to list whole.
const hiddenRows = 1000

// cursorNaming is c, a cursor, rewritten as a client could: its last key
// (the id of the row it stopped after) is row.
func cursorNaming(t *testing.T, c query.Cursor, row string) query.Cursor {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(string(c))
	var m map[string]interface{}
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	if err != nil {
		t.Fatalf("a cursor that isn't one: %q (%v)", c, err)
	}
	v, _ := m["v"].([]interface{})
	if m["k"] != "walk" || len(v) == 0 {
		t.Fatalf("not a walk's cursor: %s", raw)
	}
	v[len(v)-1] = row
	raw, _ = json.Marshal(m)
	return query.Cursor(base64.RawURLEncoding.EncodeToString(raw))
}

// fallbackRead is a window after a cursor whose walk ran out of time: what
// came back and the statements it sent.
type fallbackRead struct {
	res   query.Result
	err   error
	stmts int64
}

func readAfterTimeOut(b budgetTable, who accessBusiness.Subject, spec query.Spec, after query.Cursor) fallbackRead {
	was := rowQuery.WalkBudget
	rowQuery.WalkBudget = timesOut
	defer func() { rowQuery.WalkBudget = was }()
	spec.Scope = query.Scope{Kind: query.ScopeTable, ID: b.tb.Id.String()}
	sent := statements.Load()
	res, err := query.Queries.Run(b.ctx, who, spec, query.Page{Size: windowSize, After: after})
	return fallbackRead{res: res, err: err, stmts: statements.Load() - sent}
}

// sameAsGone reports a read that differs from a never-existing row's: its
// rows, its cursor, its error. Both routes answer from the error alone (the
// app's WriteQueryErr, the API's apiOps), status and body.
func sameAsGone(t *testing.T, name string, got, gone fallbackRead) {
	t.Helper()
	if !errors.Is(gone.err, rowQuery.ErrBadCursor) {
		t.Fatalf("%s: a row that never was gave %v, not ErrBadCursor", name, gone.err)
	}
	if !reflect.DeepEqual(got.res, gone.res) {
		t.Errorf("%s: answered %d rows (next %q); a row that never was answers none", name, len(got.res.IDs), got.res.Next)
	}
	if got.err == nil || got.err.Error() != gone.err.Error() || rowQuery.Refusal(got.err) != rowQuery.Refusal(gone.err) || !errors.Is(got.err, rowQuery.ErrBadCursor) {
		t.Errorf("%s: error %v; a row that never was gives %v", name, got.err, gone.err)
	}
}

// hiddenTable is the table with a "Created by" field and a member who made
// every other row.
type hiddenTable struct {
	budgetTable
	member uuid.UUID
	by     *model.Field
}

func newHiddenTable(t *testing.T) hiddenTable {
	t.Helper()
	statements = integration.NewOwnStatements()
	b := newBudgetTableOf(t, hiddenRows, statements)
	// A first window counts a filter's rows first up to NarrowSet and sorts a
	// set under it (keepsFew): every filter here keeps fewer, and these
	// windows are to walk.
	saved := rowQuery.NarrowSet
	rowQuery.NarrowSet = 0
	t.Cleanup(func() { rowQuery.NarrowSet = saved })
	member := uuid.New()
	db := postgresInit.DBConn.SqlDB
	if _, err := db.ExecContext(b.ctx, `INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'hidden-member@example.test', 'hidden-member', 'Member', NOW(), NOW())`, member); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(b.ctx, `UPDATE data_table_rows SET created_by = $2 WHERE table_id = $1 AND row_no % 2 = 0`, b.tb.Id, member); err != nil {
		t.Fatal(err)
	}
	by, err := dataTable.CreateField(b.ctx, b.tb.Id, dataTable.FieldInput{Name: "Created by", Type: model.FieldCreatedBy}, dataTable.Actor{UserID: b.me})
	if err != nil {
		t.Fatal(err)
	}
	return hiddenTable{budgetTable: b, member: member, by: by}
}

// idsWhere is the table's row ids that cond (SQL on the row r, $2 its arg) keeps.
func (h hiddenTable) idsWhere(t *testing.T, cond string, arg interface{}) map[string]bool {
	t.Helper()
	rows, err := postgresInit.DBConn.SqlDB.QueryContext(h.ctx, `SELECT id FROM data_table_rows r WHERE table_id = $1 AND `+cond, h.tb.Id, arg)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	return out
}

// midRow is the first row of order from its middle on that pick keeps.
func midRow(t *testing.T, order []string, pick map[string]bool) string {
	t.Helper()
	for _, id := range order[len(order)/2:] {
		if pick[id] {
			return id
		}
	}
	t.Fatal("no row to pick from the middle on")
	return ""
}

func fieldRef(m *model.Field) string { return "field:" + m.Id.String() }

func TestAFallbackCursorRowTheReaderCantSeeIsGone(t *testing.T) {
	h := newHiddenTable(t)
	byAmount := []query.Sort{{Field: fieldRef(h.amount), Desc: true}}
	owner := accessBusiness.Subject{UserUUID: h.me.String()}
	asMember := accessBusiness.Subject{UserUUID: h.member.String()}
	// Every row, by amount, as the owner: where each one sorts.
	every := idsOf(readWindows(t, h.budgetTable, owner, query.Spec{Sorts: byAmount}, 20, []time.Duration{walkAtLeisure}, false))
	if len(every) != hiddenRows {
		t.Fatalf("listed %d rows of %d", len(every), hiddenRows)
	}
	blocked := h.idsWhere(t, `r."values"->>$2::text = 'Blocked'`, h.status.Id.String())
	members := h.idsWhere(t, `r.created_by = $2`, h.member)
	// The rows the search "7" leaves out: no value holds a 7.
	unsearched := h.idsWhere(t, `NOT EXISTS (SELECT 1 FROM jsonb_each_text(r."values") kv WHERE strpos(lower(kv.value), $2::text) > 0)`, "7")
	byStatus := []query.Group{{Field: fieldRef(h.status), Collapsed: []string{`["Blocked"]`}}}

	for _, c := range []struct {
		name   string
		who    accessBusiness.Subject
		spec   query.Spec
		hidden string
	}{
		// The spec's filter leaves the row out, whoever reads.
		{"hidden by the filter", owner, query.Spec{Sorts: byAmount, Filter: &query.Filter{Field: fieldRef(h.status), Operator: query.OperatorIsNot, Values: []query.Value{{Text: "Blocked"}}}}, midRow(t, every, blocked)},
		// The filter as this reader reads it (@me is them) leaves it out:
		// another reader of the same spec sees it.
		{"hidden from this reader", asMember, query.Spec{Sorts: byAmount, Filter: &query.Filter{Field: fieldRef(h.by), Operator: query.OperatorIsNot, Values: []query.Value{{Text: query.Me}}}}, midRow(t, every, members)},
		// The reader closed the row's group: no filter leaves it out, the
		// windows do.
		{"hidden in a collapsed group", owner, query.Spec{Sorts: byAmount, Groups: byStatus}, midRow(t, every, blocked)},
		// The list's search leaves the row out.
		{"hidden by the search", owner, query.Spec{Sorts: byAmount, Search: "7"}, midRow(t, every, unsearched)},
	} {
		first := readWindows(t, h.budgetTable, c.who, c.spec, 1, []time.Duration{walkAtLeisure}, false)
		if len(first) != 1 || first[0].next == "" || cursorKindOf(t, first[0].next) != "walk" {
			t.Fatalf("%s: the first window didn't walk", c.name)
		}
		walked := first[0].next
		gone := readAfterTimeOut(h.budgetTable, c.who, c.spec, cursorNaming(t, walked, uuid.NewString()))
		hidden := readAfterTimeOut(h.budgetTable, c.who, c.spec, cursorNaming(t, walked, c.hidden))
		sameAsGone(t, c.name, hidden, gone)
		// Nor does the work it takes: as many statements either way. (A
		// malformed id fails before any lookup, telling of no row.)
		if hidden.stmts != gone.stmts {
			t.Errorf("%s: after a time-out a hidden row ran %d statements, a row that never was %d", c.name, hidden.stmts, gone.stmts)
		}
		malformed := readAfterTimeOut(h.budgetTable, c.who, c.spec, cursorNaming(t, walked, "not-a-row"))
		sameAsGone(t, c.name+", a malformed id", malformed, gone)
		t.Logf("%s: statements after a time-out: hidden row %d, a row that never was %d, a malformed id %d", c.name, hidden.stmts, gone.stmts, malformed.stmts)
	}

	// A row deleted since is gone, as before.
	spec := query.Spec{Sorts: byAmount}
	first := readWindows(t, h.budgetTable, owner, spec, 1, []time.Duration{walkAtLeisure}, false)
	deleted := every[len(every)/2]
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(h.ctx, `UPDATE data_table_rows SET deleted_at = NOW() WHERE id = $1`, deleted); err != nil {
		t.Fatal(err)
	}
	gone := readAfterTimeOut(h.budgetTable, owner, spec, cursorNaming(t, first[0].next, uuid.NewString()))
	sameAsGone(t, "a deleted row", readAfterTimeOut(h.budgetTable, owner, spec, cursorNaming(t, first[0].next, deleted)), gone)
}

func TestAFallbackCursorRowTheReaderSeesGoesOnAfterIt(t *testing.T) {
	h := newHiddenTable(t)
	owner := accessBusiness.Subject{UserUUID: h.me.String()}
	asMember := accessBusiness.Subject{UserUUID: h.member.String()}
	notBlocked := &query.Filter{Field: fieldRef(h.status), Operator: query.OperatorIsNot, Values: []query.Value{{Text: "Blocked"}}}
	notMine := &query.Filter{Field: fieldRef(h.by), Operator: query.OperatorIsNot, Values: []query.Value{{Text: query.Me}}}
	for _, c := range []struct {
		name string
		who  accessBusiness.Subject
		spec query.Spec
	}{
		{"by amount, not blocked", owner, query.Spec{Sorts: []query.Sort{{Field: fieldRef(h.amount), Desc: true}}, Filter: notBlocked}},
		{"by amount, not the member's, as the member", asMember, query.Spec{Sorts: []query.Sort{{Field: fieldRef(h.amount), Desc: true}}, Filter: notMine}},
		// Ties: a quarter of the rows hold each status, in the table's order.
		{"by status, ties in the table's order", owner, query.Spec{Sorts: []query.Sort{{Field: fieldRef(h.status)}}}},
	} {
		ws := readWindows(t, h.budgetTable, c.who, c.spec, 20, []time.Duration{walkAtLeisure}, false)
		if len(ws) < 2 || cursorKindOf(t, ws[0].next) != "walk" {
			t.Fatalf("%s: the listing didn't walk", c.name)
		}
		all := idsOf(ws)
		// The middle, a row inside a tie (not its status's last), a window's
		// last, the row before the last, and the last row (no next window).
		for _, i := range []int{len(all) / 2, len(all)/2 + 1, windowSize - 1, len(all) - 2, len(all) - 1} {
			got := readAfterTimeOut(h.budgetTable, c.who, c.spec, cursorNaming(t, ws[0].next, all[i]))
			if got.err != nil {
				t.Errorf("%s, after row %d: %v", c.name, i, got.err)
				continue
			}
			want := all[i+1 : min(i+1+windowSize, len(all))]
			if !slices.Equal(got.res.IDs, want) {
				t.Errorf("%s, after row %d: %d rows, want %d (the listing's next rows)", c.name, i, len(got.res.IDs), len(want))
			}
			if more := len(all)-(i+1) > windowSize; (got.res.Next != "") != more {
				t.Errorf("%s, after row %d: next %q, more rows %v", c.name, i, got.res.Next, more)
			}
			if i == len(all)/2 {
				t.Logf("%s: statements after a time-out, a row the reader sees: %d (a first window: %d)", c.name, got.stmts, ws[0].stmts)
			}
		}
	}
}

// listAfter is the one query's cursor a list's cursor goes on from (its
// last key), as the id of the row it names.
func listAfter(t *testing.T, c query.Cursor) string {
	t.Helper()
	v := cursorKeysOf(t, c)
	if len(v) != 6 {
		t.Fatalf("not a list's cursor: %v", v)
	}
	s, _ := v[5].(string)
	keys := cursorKeysOf(t, query.Cursor(s))
	id, _ := keys[len(keys)-1].(string)
	return id
}

func TestAListCursorRowSinceHiddenIsGone(t *testing.T) {
	h := newHiddenTable(t)
	integration.SetupRedis(t)
	asMember := accessBusiness.Subject{UserUUID: h.member.String()}
	// Three sorts: no walk answers it (walksOf), the windows after the first
	// are its list's.
	spec := query.Spec{
		Sorts:  []query.Sort{{Field: fieldRef(h.status)}, {Field: fieldRef(h.done), Desc: true}, {Field: fieldRef(h.amount), Desc: true}},
		Filter: &query.Filter{Field: fieldRef(h.by), Operator: query.OperatorIsNot, Values: []query.Value{{Text: query.Me}}},
	}
	all := idsOf(readWindows(t, h.budgetTable, asMember, spec, 20, []time.Duration{walkAtLeisure}, false))
	ws := readWindows(t, h.budgetTable, asMember, spec, 2, []time.Duration{walkAtLeisure}, false)
	if len(ws) != 2 || len(all) < 3*windowSize+1 || cursorKindOf(t, ws[1].next) != "list" {
		t.Fatalf("no list to read: %d windows, %d rows, the second's cursor a %q's", len(ws), len(all), cursorKindOf(t, ws[len(ws)-1].next))
	}
	// The third window's last row becomes the member's (a write the list
	// hasn't heard of): the member's filter leaves it out from now on.
	last := all[3*windowSize-1]
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(h.ctx, `UPDATE data_table_rows SET created_by = $2 WHERE id = $1`, last, h.member); err != nil {
		t.Fatal(err)
	}
	spec.Scope = query.Scope{Kind: query.ScopeTable, ID: h.tb.Id.String()}
	sent := statements.Load()
	res, err := query.Queries.Run(h.ctx, asMember, spec, query.Page{Size: windowSize, After: ws[1].next})
	if err != nil {
		t.Fatal(err)
	}
	stmts := statements.Load() - sent
	if !slices.Contains(res.IDs, last) || cursorKindOf(t, res.Next) != "list" {
		t.Fatalf("the window wasn't the list's: the test no longer reaches its cursor's lookup")
	}
	if got, want := listAfter(t, res.Next), all[3*windowSize-2]; got != want {
		t.Errorf("the next window goes on after %s, want %s (the last row still shown, not the one since hidden %s)", got, want, last)
	}
	t.Logf("statements, a list's window: %d", stmts)
}
