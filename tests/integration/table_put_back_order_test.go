//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
)

// ledgerSet is one change set seeded straight into a table's ledger: its id,
// its time, and the rows its changes touch, in seq order.
type ledgerSet struct {
	id   uuid.UUID
	at   time.Time
	rows []uuid.UUID
}

// putBackLedger is a table with nothing but sets in its ledger, stored in the
// order given (a fresh table is read in the order it was stored), each set's
// changes stored last seq first. A change's field is "<the set's index in
// sets>-<seq>", so a read says which change it returned.
func putBackLedger(t *testing.T, sets []ledgerSet) (*integration.Env, uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	owner, table := uuid.New(), uuid.New()
	exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'order@putback.test', 'order', 'Order', NOW(), NOW())`, owner)
	exec(`INSERT INTO data_tables (id, name, visibility, created_by) VALUES ($1, 'Launch budget', 'private', $2)`, table, owner)
	var ids, ats, cs, seqs, rows, fields []string
	for i, s := range sets {
		ids = append(ids, s.id.String())
		ats = append(ats, s.at.UTC().Format(time.RFC3339Nano))
		for k := len(s.rows); k >= 1; k-- {
			cs = append(cs, s.id.String())
			seqs = append(seqs, strconv.Itoa(k))
			rows = append(rows, s.rows[k-1].String())
			fields = append(fields, fmt.Sprintf("%d-%d", i, k))
		}
	}
	join := func(v []string) string { return strings.Join(v, ",") }
	exec(`INSERT INTO data_table_change_sets (id, table_id, actor, actor_kind, kind, rows, at)
		SELECT u.id, $1, $2, 'person', 'edit', 1, u.at
		FROM unnest(string_to_array($3, ',')::uuid[], string_to_array($4, ',')::timestamptz[]) WITH ORDINALITY u(id, at, n)
		ORDER BY u.n`, table, owner, join(ids), join(ats))
	exec(`INSERT INTO data_table_changes (change_set, seq, table_id, row_id, field, before, after, at)
		SELECT u.cs, u.seq, s.table_id, u.row_id, u.field, '"was"', '"is"', s.at
		FROM unnest(string_to_array($1, ',')::uuid[], string_to_array($2, ',')::int[], string_to_array($3, ',')::uuid[], string_to_array($4, ','))
			WITH ORDINALITY u(cs, seq, row_id, field, n)
		JOIN data_table_change_sets s ON s.id = u.cs
		ORDER BY u.n`, join(cs), join(seqs), join(rows), join(fields))
	exec(`ANALYZE data_table_change_sets`)
	exec(`ANALYZE data_table_changes`)
	return env, table
}

// withoutIndexes runs q in a transaction that may not scan an index, so
// nothing hands the statement its rows in time order: what order it keeps is
// its own.
func withoutIndexes(t *testing.T, db *sql.DB, q func(tx *sql.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, s := range []string{`SET LOCAL enable_indexscan = off`, `SET LOCAL enable_bitmapscan = off`} {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	q(tx)
}

// The put back's count reads a table's changes earliest first, as the
// (table_id, at) index hands them, and stops at its bound: so a plan can serve
// it as a range on that index that ends at the cap, and the changes it counts
// past the cap are the earliest, whatever the plan. Six sets a minute apart,
// stored latest first, the later a set the smaller its id: the earliest two
// change one row, the four after them two rows each.
func TestThePutBacksCountReadsTheEarliestChangesFirst_Integration(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	ids := make([]uuid.UUID, 6)
	for i := range ids {
		ids[i] = uuid.New()
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	one := uuid.New()
	var sets []ledgerSet
	for i := 5; i >= 0; i-- {
		s := ledgerSet{id: ids[5-i], at: since.Add(time.Duration(i+1) * time.Minute), rows: []uuid.UUID{uuid.New(), uuid.New()}}
		if i < 2 {
			s.rows = []uuid.UUID{one, one}
		}
		sets = append(sets, s)
	}
	env, table := putBackLedger(t, sets)

	// Bounded at the earliest two sets' four changes: one row among them.
	if changes, rows, err := dataTableModel.CountSince(ctx, table, since, 3, 99); err != nil || changes != 4 || rows != 1 {
		t.Errorf("count bounded at 4 changes: %d changes, %d rows, %v; want 4 changes of the one row the earliest sets changed", changes, rows, err)
	}
	if changes, rows, err := dataTableModel.CountSince(ctx, table, since, 100, 100); err != nil || changes != 12 || rows != 9 {
		t.Errorf("count of every change: %d changes, %d rows, %v; want 12 changes over 9 rows", changes, rows, err)
	}
	withoutIndexes(t, env.PG, func(tx *sql.Tx) {
		var changes, rows int
		if err := tx.QueryRowContext(ctx, tableDomain.PutBackCountSQL, table, since, 4, 100).Scan(&changes, &rows); err != nil {
			t.Fatal(err)
		}
		if changes != 4 || rows != 1 {
			t.Errorf("count bounded at 4 changes with no index: %d changes, %d rows; want the earliest 4 changes' one row, not the stored or the ids' order", changes, rows)
		}
	})
}

// The put back's read orders by the set's time, the set's id and the change's
// place in it, a total order, so at LIMIT cap+1 it returns the same changes in
// the same order under any plan, even where sets share a time across the cap.
// 5,003 sets of four changes (20,012), seven to a time, stored in reverse.
func TestThePutBacksReadKeepsItsOrderAcrossEqualTimesAtTheCap_Integration(t *testing.T) {
	const putBackCap = 20000 // business/DataTable maxPutBackChanges: the put back reads cap+1
	const n, perTime = 5003, 7
	ctx := context.Background()
	since := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	if edge := putBackCap / 4; edge/perTime != (edge-1)/perTime || edge+1 >= n {
		t.Fatalf("the cap's edge (set %d) must fall inside sets that share a time", edge)
	}
	// In time order: set p at since + (p/7 + 1) s; sets that share a time
	// sorted by id, ids otherwise random.
	ordered := make([]ledgerSet, n)
	pool := make([]uuid.UUID, 500)
	for i := range pool {
		pool[i] = uuid.New()
	}
	for p := range ordered {
		ordered[p] = ledgerSet{id: uuid.New(), at: since.Add(time.Duration(p/perTime+1) * time.Second)}
		for k := range 4 {
			ordered[p].rows = append(ordered[p].rows, pool[(p*4+k)%len(pool)])
		}
	}
	for g := 0; g < n; g += perTime {
		slices.SortFunc(ordered[g:min(g+perTime, n)], func(a, b ledgerSet) int { return bytes.Compare(a.id[:], b.id[:]) })
	}
	stored := slices.Clone(ordered)
	slices.Reverse(stored)
	var want []string
	for p := range ordered {
		for k := 1; k <= 4; k++ {
			want = append(want, fmt.Sprintf("%d-%d", n-1-p, k))
		}
	}
	want = want[:putBackCap+1]
	env, table := putBackLedger(t, stored)

	check := func(how string, got []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Errorf("%s: %d changes, want %d", how, len(got), len(want))
			return
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: change %d is %s, want %s (by time, then the set's id, then its place in the set)", how, i+1, got[i], want[i])
				return
			}
		}
	}
	all, err := dataTableModel.ChangesSince(ctx, table, since, putBackCap+1)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(all))
	for i, c := range all {
		got[i] = c.Field
	}
	check("the put back's read", got)
	withoutIndexes(t, env.PG, func(tx *sql.Tx) {
		rows, err := tx.QueryContext(ctx, tableDomain.PutBackChangesSQL, table, since, putBackCap+1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		var got []string
		for rows.Next() {
			var row uuid.UUID
			var field string
			var before, after []byte
			if err := rows.Scan(&row, &field, &before, &after); err != nil {
				t.Fatal(err)
			}
			got = append(got, field)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		check("the read with no index", got)
	})
}

// The read stops at its bound in sets that change a row (CR-576 FIX-3), so
// sets of column changes alone, however many come first, never use it up.
// Three of those, then two sets that each change a row, read at a bound of
// three: both changes.
func TestThePutBacksReadBoundSkipsSetsOfColumnChangesAlone_Integration(t *testing.T) {
	ctx := context.Background()
	since := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	sets := make([]ledgerSet, 5)
	for i := range sets {
		sets[i] = ledgerSet{id: uuid.New(), at: since.Add(time.Duration(i+1) * time.Minute), rows: []uuid.UUID{uuid.New()}}
	}
	env, table := putBackLedger(t, sets)
	columns := []string{sets[0].id.String(), sets[1].id.String(), sets[2].id.String()}
	if _, err := env.PG.ExecContext(ctx, `UPDATE data_table_changes SET field = '#column' WHERE change_set = ANY(string_to_array($1, ',')::uuid[])`,
		strings.Join(columns, ",")); err != nil {
		t.Fatal(err)
	}
	all, err := dataTableModel.ChangesSince(ctx, table, since, 3)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, len(all))
	for i, c := range all {
		got[i] = c.Field
	}
	if want := []string{"3-1", "4-1"}; !slices.Equal(got, want) {
		t.Errorf("the read at a bound of 3 after three sets of column changes alone: %v, want %v (the two sets that change a row)", got, want)
	}
}
