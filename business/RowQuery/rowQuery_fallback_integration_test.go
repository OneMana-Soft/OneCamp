//go:build integration

package business_test

// A walk past its budget (V-1249): a window whose walk ran out of WalkBudget
// is the one query's, and the next window walks again from its last row. One
// slow walk (a busy machine, a cold cache) once put the whole listing on the
// one query, every later window reading the sort's whole index (V-1246's
// 100k fail shape). A listing's second walk out of time, in a row (a filter
// few rows meet) or not (a machine busy on and off), leaves the listing on
// the one query, as before: it reads the sort's whole index at most twice.
//
// Run: integ_rel.sh <worktree> <log> '^(TestAWalkPastItsBudgetWalksAgainNextWindow|TestAFilterWhoseWalksAlwaysTimeOutWalksTwice|TestAnAlternatingTimeOutReadsTheWholeIndexAtMostTwice)$' with PKGS='./business/RowQuery/'

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	rowQuery "github.com/akashc777/OneCamp/business/RowQuery"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// walkAtLeisure is a budget no walk of these tables runs out of: a window
// under it walks.
const walkAtLeisure = time.Minute

// timesOut is a budget every walk runs out of before its first statement.
const timesOut = time.Nanosecond

// windowEntries is the most index entries a walked window may read: the
// 100k test's own budget of 16160 for four windows, a quarter each. The one
// query reads every entry of the sort's index (20,000 here).
const windowEntries = 4040

// windowRead is one window of a listing: the kind of cursor it was given
// ("" for the first), its rows, its cursor, what it read, the statements
// it sent (on a connection statementCounter traces) and its time.
type windowRead struct {
	in    string
	ids   []string
	next  query.Cursor
	reads reads
	stmts int64
	took  time.Duration
}

// readWindows reads a listing's windows as who, window i under budgets[i]
// (the last for the rest), until it ends or n windows are read; what each
// read is measured when measure is set.
func readWindows(t *testing.T, b budgetTable, who accessBusiness.Subject, spec query.Spec, n int, budgets []time.Duration, measure bool) []windowRead {
	t.Helper()
	was := rowQuery.WalkBudget
	defer func() { rowQuery.WalkBudget = was }()
	spec.Scope = query.Scope{Kind: query.ScopeTable, ID: b.tb.Id.String()}
	var out []windowRead
	var cursor query.Cursor
	var before reads
	if measure {
		before = readsNow(b.ctx, t)
	}
	for i := 0; i < n; i++ {
		rowQuery.WalkBudget = budgets[min(i, len(budgets)-1)]
		w := windowRead{}
		if cursor != "" {
			w.in = cursorKindOf(t, cursor)
		}
		sent, start := statements.Load(), time.Now()
		res, err := query.Queries.Run(b.ctx, who, spec, query.Page{Size: windowSize, After: cursor})
		if err != nil {
			t.Fatalf("window %d: %v", i+1, err)
		}
		w.ids, w.next, w.took, w.stmts = res.IDs, res.Next, time.Since(start), statements.Load()-sent
		if measure {
			now := readsNow(b.ctx, t)
			w.reads = reads{seqScans: now.seqScans - before.seqScans, seqTuples: now.seqTuples - before.seqTuples, indexTuples: now.indexTuples - before.indexTuples}
			before = now
		}
		out = append(out, w)
		if res.Next == "" {
			break
		}
		cursor = res.Next
	}
	return out
}

// idsOf is a listing's rows in its order.
func idsOf(ws []windowRead) []string {
	var ids []string
	for _, w := range ws {
		ids = append(ids, w.ids...)
	}
	return ids
}

// sameRows reports where a listing's rows part from the listing that walked
// throughout: a row skipped, repeated or out of its place.
func sameRows(t *testing.T, name string, got, want []string) {
	t.Helper()
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Errorf("%s: row %s is shown twice", name, id)
		}
		seen[id] = true
	}
	if !slices.Equal(got, want) {
		at := 0
		for at < len(got) && at < len(want) && got[at] == want[at] {
			at++
		}
		t.Errorf("%s: %d rows where the walked listing has %d; they part at row %d", name, len(got), len(want), at+1)
	}
}

// cursorKeysOf is the keys a window's cursor holds (a walk's: its walk, its
// values, its row's place and id).
func cursorKeysOf(t *testing.T, c query.Cursor) []interface{} {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(string(c))
	var m struct {
		V []interface{} `json:"v"`
	}
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		t.Fatalf("a cursor that isn't one: %q (%v)", c, err)
	}
	return m.V
}

func TestAWalkPastItsBudgetWalksAgainNextWindow(t *testing.T) {
	b := newBudgetTable(t)
	integration.SetupRedis(t)
	f := func(m *model.Field) string { return "field:" + m.Id.String() }
	who := accessBusiness.Subject{UserUUID: b.me.String()}
	byAmount := query.Spec{Sorts: []query.Sort{{Field: f(b.amount), Desc: true}}}

	// Window 1's walk runs out of time; windows 2 to 4 walk again, each
	// reading only along the index, never the table through. With Redis (its
	// list) and without (the one query each window).
	control := idsOf(readWindows(t, b, who, byAmount, 4, []time.Duration{walkAtLeisure}, false))
	for _, redis := range []bool{true, false} {
		name := fmt.Sprintf("by amount, most first, Redis %v", redis)
		ws := func() []windowRead {
			if !redis {
				was := redisInit.RedisClient
				redisInit.RedisClient = nil
				defer func() { redisInit.RedisClient = was }()
			}
			return readWindows(t, b, who, byAmount, 4, []time.Duration{timesOut, walkAtLeisure}, true)
		}()
		if len(ws) != 4 {
			t.Fatalf("%s: %d windows", name, len(ws))
		}
		if k := cursorKindOf(t, ws[0].next); k != "walk" {
			t.Errorf("%s: window 1, past its budget, hands on a %q cursor, not a walk's", name, k)
		}
		for i, w := range ws[1:] {
			if w.in != "walk" || cursorKindOf(t, w.next) != "walk" {
				t.Errorf("%s: window %d was given a %q cursor and hands on a %q one: it didn't walk", name, i+2, w.in, cursorKindOf(t, w.next))
			}
			if w.reads.seqScans != 0 {
				t.Errorf("%s: window %d read the rows or the cell index through, %d times, %d tuples", name, i+2, w.reads.seqScans, w.reads.seqTuples)
			}
			if w.reads.indexTuples > windowEntries {
				t.Errorf("%s: window %d read %d index entries, past a walk's %d", name, i+2, w.reads.indexTuples, windowEntries)
			}
		}
		sameRows(t, name, idsOf(ws), control)
	}

	// Every boundary a fallback can stand at: inside a tie (by status, whose
	// windows end inside a value), on a two-sort walk (each status's amounts,
	// a resume of two parts), a time-out after a walk, on the last window,
	// and in a walk with no value keys (CR-455 F2, CR-454 N3): a tick's (no
	// tick first), the empty cells after a number's values (Score, held by
	// the first 150 rows alone, so window 2 ends past them) and the table's
	// own order (no sort); and a date's, whose cursor holds its one value.
	score, err := dataTable.CreateField(b.ctx, b.tb.Id, dataTable.FieldInput{Name: "Score", Type: model.FieldNumber}, dataTable.Actor{UserID: b.me})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(b.ctx, `UPDATE data_table_rows SET "values" = "values" || jsonb_build_object($2::text, row_no::float8)
		WHERE table_id = $1 AND row_no <= 150`, b.tb.Id, score.Id.String()); err != nil {
		t.Fatal(err)
	}
	if err := rowQuery.IndexTable(b.ctx, b.tb.Id); err != nil {
		t.Fatalf("index: %v", err)
	}
	under := 750.0
	cases := []struct {
		name    string
		spec    query.Spec
		budgets []time.Duration
		n       int
		ends    []int // where a leg needs them: the walk a timed-out window's cursor names, and its key count
	}{
		{"by status, a tie at the boundary", query.Spec{Sorts: []query.Sort{{Field: f(b.status)}}}, []time.Duration{timesOut, walkAtLeisure}, 4, nil},
		{"by status, then amount", query.Spec{Sorts: []query.Sort{{Field: f(b.status)}, {Field: f(b.amount), Desc: true}}}, []time.Duration{timesOut, walkAtLeisure}, 4, nil},
		{"window 2 past its budget after window 1 walked", byAmount, []time.Duration{walkAtLeisure, timesOut, walkAtLeisure}, 4, nil},
		{"the last window past its budget", query.Spec{
			Filter: &query.Filter{Field: f(b.amount), Operator: query.OperatorLt, Values: []query.Value{{Number: &under}}},
			Sorts:  []query.Sort{{Field: f(b.amount), Desc: true}}}, []time.Duration{walkAtLeisure, timesOut}, 4, nil},
		{"by done, no tick first", query.Spec{Sorts: []query.Sort{{Field: f(b.done)}}}, []time.Duration{timesOut, walkAtLeisure}, 4, []int{0, 3}},
		{"by score, window 2 ending in the empty cells", query.Spec{Sorts: []query.Sort{{Field: f(score), Desc: true}}}, []time.Duration{walkAtLeisure, timesOut, walkAtLeisure}, 4, []int{1, 3}},
		{"no sort, the table's own order", query.Spec{}, []time.Duration{timesOut, walkAtLeisure}, 4, []int{0, 3}},
		{"by due date", query.Spec{Sorts: []query.Sort{{Field: f(b.due)}}}, []time.Duration{timesOut, walkAtLeisure}, 4, []int{0, 4}},
	}
	for _, c := range cases {
		want := idsOf(readWindows(t, b, who, c.spec, c.n, []time.Duration{walkAtLeisure}, false))
		ws := readWindows(t, b, who, c.spec, c.n, c.budgets, false)
		sameRows(t, c.name, idsOf(ws), want)
		for i, w := range ws {
			if i+1 >= len(ws) || i+1 >= len(c.budgets) || c.budgets[i] != timesOut {
				continue
			}
			if k := cursorKindOf(t, w.next); k != "walk" {
				t.Errorf("%s: window %d, past its budget, hands on a %q cursor", c.name, i+1, k)
			} else if v := cursorKeysOf(t, w.next); c.ends != nil && (len(v) != c.ends[1] || v[0] != float64(c.ends[0])) {
				t.Errorf("%s: window %d, past its budget, hands on walk keys %v: want walk %d, %d keys", c.name, i+1, v, c.ends[0], c.ends[1])
			}
		}
	}
	if last := readWindows(t, b, who, cases[3].spec, 4, cases[3].budgets, false); len(last) != 2 || len(last[1].ids) == 0 || len(last[1].ids) >= windowSize {
		t.Errorf("the last window past its budget: %d windows, the last of %d rows", len(last), len(last[len(last)-1].ids))
	}

	// Past the bound the listing is the one query's as before: its cursor (as
	// LIVE issued it, before this change) still reads, from where it was.
	was := redisInit.RedisClient
	redisInit.RedisClient = nil
	sticky := readWindows(t, b, who, byAmount, 4, []time.Duration{timesOut, timesOut, walkAtLeisure}, false)
	redisInit.RedisClient = was
	if len(sticky) != 4 || cursorKindOf(t, sticky[1].next) != "sql" || sticky[3].in != "sql" {
		t.Errorf("two walks past their budget in a row: windows 2 to 4 aren't the one query's")
	} else {
		sameRows(t, "an old sql cursor", idsOf(sticky), control)
	}

	// A cursor that mixes the two (the one query's keys marked as a walk's
	// time-out) or counts past the bound isn't this query's.
	mixed := func(c query.Cursor, o interface{}) query.Cursor {
		raw, err := base64.RawURLEncoding.DecodeString(string(c))
		var m map[string]interface{}
		if err == nil {
			err = json.Unmarshal(raw, &m)
		}
		if err != nil {
			t.Fatal(err)
		}
		m["o"] = o
		raw, _ = json.Marshal(m)
		return query.Cursor(base64.RawURLEncoding.EncodeToString(raw))
	}
	spec := byAmount
	spec.Scope = query.Scope{Kind: query.ScopeTable, ID: b.tb.Id.String()}
	for _, c := range []struct {
		name   string
		cursor query.Cursor
	}{
		{"the one query's cursor with a time-out", mixed(sticky[1].next, 1)},
		{"a walk's cursor past the bound", mixed(sticky[0].next, 2)},
		{"a walk's cursor with a time-out of text", mixed(sticky[0].next, "1")},
	} {
		if _, err := query.Queries.Run(b.ctx, who, spec, query.Page{Size: windowSize, After: c.cursor}); !errors.Is(err, rowQuery.ErrBadCursor) {
			t.Errorf("%s: %v, not ErrBadCursor", c.name, err)
		}
	}

	// A member reading their own rows ("Created by" is them) across the
	// boundary sees only theirs, none twice and none skipped: the walk
	// after a fallback reads the window's filter with its reader.
	member := uuid.New()
	db := postgresInit.DBConn.SqlDB
	if _, err := db.ExecContext(b.ctx, `INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'fallback-member@example.test', 'fallback-member', 'Member', NOW(), NOW())`, member); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(b.ctx, `UPDATE data_table_rows SET created_by = $2 WHERE table_id = $1 AND row_no % 2 = 0`, b.tb.Id, member); err != nil {
		t.Fatal(err)
	}
	by, err := dataTable.CreateField(b.ctx, b.tb.Id, dataTable.FieldInput{Name: "Created by", Type: model.FieldCreatedBy}, dataTable.Actor{UserID: b.me})
	if err != nil {
		t.Fatal(err)
	}
	theirs := map[string]bool{}
	rows, err := db.QueryContext(b.ctx, `SELECT id FROM data_table_rows WHERE table_id = $1 AND created_by = $2`, b.tb.Id, member)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		theirs[id] = true
	}
	_ = rows.Close()
	asMember := accessBusiness.Subject{UserUUID: member.String()}
	mine := query.Spec{Filter: &query.Filter{Field: f(by), Operator: query.OperatorIn, Values: []query.Value{{Text: query.Me}}}, Sorts: byAmount.Sorts}
	want := idsOf(readWindows(t, b, asMember, mine, 4, []time.Duration{walkAtLeisure}, false))
	got := readWindows(t, b, asMember, mine, 4, []time.Duration{timesOut, walkAtLeisure}, false)
	sameRows(t, "a member's own rows", idsOf(got), want)
	for _, id := range idsOf(got) {
		if !theirs[id] {
			t.Errorf("a member's own rows: row %s isn't theirs", id)
			break
		}
	}
	if len(got) < 2 || got[1].in != "walk" {
		t.Errorf("a member's own rows: window 2 didn't walk after window 1's fallback")
	}
}

// A filter whose walks always run out of time walks twice, the first window
// and the next, never more: a window walks at most once, and a second walk
// out of time in a row leaves the listing on the one query.
func TestAFilterWhoseWalksAlwaysTimeOutWalksTwice(t *testing.T) {
	b := newBudgetTable(t)
	integration.SetupRedis(t)
	f := func(m *model.Field) string { return "field:" + m.Id.String() }
	who := accessBusiness.Subject{UserUUID: b.me.String()}
	blocked := query.Spec{
		Filter: &query.Filter{Field: f(b.status), Operator: query.OperatorIs, Values: []query.Value{{Text: "Blocked"}}},
		Sorts:  []query.Sort{{Field: f(b.amount), Desc: true}},
	}
	const windows = 6
	want := idsOf(readWindows(t, b, who, blocked, windows, []time.Duration{walkAtLeisure}, false))
	ws := readWindows(t, b, who, blocked, windows, []time.Duration{timesOut}, false)
	walked := 1 // the first window walks; then each given a walk's cursor
	for _, w := range ws[1:] {
		if w.in == "walk" {
			walked++
		}
	}
	if walked != 2 {
		t.Errorf("over %d windows whose walks all run out of time, %d walked: want 2 (the first and the next)", len(ws), walked)
	}
	if len(ws) != windows || ws[1].in != "walk" || ws[2].in == "walk" {
		t.Errorf("windows 2 and 3 were given %q and %q cursors: want a walk's, then the one query's", ws[min(1, len(ws)-1)].in, ws[min(2, len(ws)-1)].in)
	}
	sameRows(t, "a filter whose walks always run out of time", idsOf(ws), want)
}

// A listing whose walks run out of time every other window (a machine busy
// on and off) reads the sort's whole index at most twice, as LIVE's worst
// listing does (CR-455 F1): its first time-out is the one query's and walks
// again, a walk within budget keeps that count, and its second time-out,
// with Redis, builds the list every later window reads.
func TestAnAlternatingTimeOutReadsTheWholeIndexAtMostTwice(t *testing.T) {
	b := newBudgetTable(t)
	integration.SetupRedis(t)
	who := accessBusiness.Subject{UserUUID: b.me.String()}
	byAmount := query.Spec{Sorts: []query.Sort{{Field: "field:" + b.amount.Id.String(), Desc: true}}}
	alternating := []time.Duration{walkAtLeisure, timesOut, walkAtLeisure, timesOut, walkAtLeisure, timesOut, walkAtLeisure}
	want := idsOf(readWindows(t, b, who, byAmount, len(alternating), []time.Duration{walkAtLeisure}, false))
	ws := readWindows(t, b, who, byAmount, len(alternating), alternating, true)
	var hands []string
	var entries []int64
	var read int64
	for _, w := range ws {
		hands = append(hands, cursorKindOf(t, w.next))
		entries = append(entries, w.reads.indexTuples)
		read += w.reads.indexTuples
	}
	// Window 4, the listing's second past its budget, leaves walking for
	// the list.
	if plan := []string{"walk", "walk", "walk", "list", "list", "list", "list"}; !slices.Equal(hands, plan) {
		t.Errorf("the windows hand on %v, not %v", hands, plan)
	}
	// The whole index twice, window 2's one query and window 4's list (each
	// about two entries a row: a time-out window's one query reads 40,016
	// here, 200,006 at 100k), and walks and list reads well under a
	// window's own.
	if most := int64(2 * (2*budgetRows + windowEntries)); read > most {
		t.Errorf("the windows read %d index entries (%v), past two whole-index reads' %d", read, entries, most)
	}
	sameRows(t, "every other window past its budget", idsOf(ws), want)
}
