//go:build integration

package integration_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
)

// The put back (domain/DataTable putBack.go) reads a table's changes after a
// time: s.table_id = $1 AND s.at > $2, counted first and then read in time
// order. The ledger's only other index led by table_id puts actor before at,
// so at 20,000 changes Postgres read every table's change sets instead (a
// Parallel Seq Scan, 258/686 ms). Migration 616 indexes a table's change sets
// by time. The statements planned are the put back's own
// (tableDomain.PutBackCountSQL and PutBackChangesSQL), so the two can't drift.
// Each set's changes are then found by data_table_changes' key, set by set
// (putBackChangesProbe), and never by reading every table's changes
// (putBackChangesScan, Parallel or not; CR-576 FIX-1). A few thousand
// changes are too few for the planner to pick that scan at its own costs,
// though from 1.5M on it did (a hash join over a Parallel Seq Scan, 83-122
// ms whatever the table held), so each statement is planned again with seq
// scans allowed and nested loops priced out: the statement itself must leave
// no plan but the per-set probe.
const (
	putBackIndex        = "idx_data_table_change_sets_table_at"
	putBackIndexDef     = "CREATE INDEX " + putBackIndex + " ON public.data_table_change_sets USING btree (table_id, at)"
	putBackChangesScan  = "Seq Scan on data_table_changes "
	putBackChangesProbe = "Index Cond: (change_set = s.id)"
)

// Migration 616 on a database every migration has run on, then down and up
// again as sqlx-cli runs them: the up outside a transaction only when its first
// line says so (CONCURRENTLY can't run inside one), the down inside one
// whatever its first line says. Each time the index is up it is exactly
// (table_id, at), whole (no predicate) and valid, and the put back's count and
// read are planned through it for a table among others.
func TestTheRowLedgerReadsATablesChangesByTimeThroughATableAndTimeIndex(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	owner, mine := uuid.New(), uuid.New()
	exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'ledger@putback.test', 'ledger', 'Ledger', NOW(), NOW())`, owner)
	// Mine: 3,000 change sets a minute apart. Forty others (a workspace has
	// many tables, which is what makes a table's own sets few among them):
	// 150 each over the same two days. Two changes a set, across 500 rows.
	type seed struct {
		id         uuid.UUID
		sets, step int // change sets, minutes apart
	}
	tables := []seed{{mine, 3000, 1}}
	for range 40 {
		tables = append(tables, seed{uuid.New(), 150, 20})
	}
	for _, table := range tables {
		exec(`INSERT INTO data_tables (id, name, visibility, created_by) VALUES ($1, 'Launch budget', 'private', $2)`, table.id, owner)
		exec(`INSERT INTO data_table_change_sets (id, table_id, actor, actor_kind, kind, rows, at)
			SELECT md5($1::uuid::text || i)::uuid, $1::uuid, $2, 'person', 'edit', 1, timestamptz '2026-01-01 00:00:00+00' + i * $4::int * interval '1 minute'
			FROM generate_series(1, $3::int) i`, table.id, owner, table.sets, table.step)
	}
	exec(`INSERT INTO data_table_changes (change_set, seq, table_id, row_id, field, before, after, at)
		SELECT s.id, k, s.table_id, md5(s.table_id::text || ((abs(hashtext(s.id::text)) + k) % 500))::uuid, 'f' || k, '"was"', '"is"', s.at
		FROM data_table_change_sets s, generate_series(1, 2) k`)
	exec(`ANALYZE data_table_change_sets`)
	exec(`ANALYZE data_table_changes`)
	since := "2026-01-02 21:00:00+00" // the last 300 of mine's change sets

	checkUp := func(stage string) {
		t.Helper()
		var def string
		var valid, whole bool
		err := env.PG.QueryRowContext(ctx, `SELECT pg_get_indexdef(i.indexrelid), i.indisvalid, i.indpred IS NULL
			FROM pg_index i JOIN pg_class ic ON ic.oid = i.indexrelid JOIN pg_class tc ON tc.oid = i.indrelid
			WHERE ic.relname = $1 AND tc.relname = 'data_table_change_sets'`, putBackIndex).Scan(&def, &valid, &whole)
		switch {
		case err == sql.ErrNoRows:
			t.Errorf("%s: no %s on data_table_change_sets", stage, putBackIndex)
		case err != nil:
			t.Fatal(err)
		default:
			if def != putBackIndexDef {
				t.Errorf("%s: %s is\n  %s\nwant\n  %s", stage, putBackIndex, def, putBackIndexDef)
			}
			if !valid {
				t.Errorf("%s: %s is INVALID (a CONCURRENTLY build that failed)", stage, putBackIndex)
			}
			if !whole {
				t.Errorf("%s: %s is partial: the put back reads every change set after a time", stage, putBackIndex)
			}
		}
		for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
			for _, q := range putBackStatements(mine, since) {
				plan := putBackPlan(t, ctx, env.PG, noSeqScans, mode, q.name, q.text, q.run)
				// CR-576 FIX-3 (24 Nov): a range of one on table_id never let
				// at > $2 bound this index's cost, and the count walked the
				// ledger's index by time instead.
				if walk := strings.Contains(plan, putBackTimeIndex); walk || !strings.Contains(plan, putBackIndex) || strings.Contains(plan, putBackSetsScan) {
					t.Errorf("%s: the put back's %s (%s) reads a table's changes without %s (a walk of every table's by time: %t):\n%s",
						stage, q.name, mode, putBackIndex, walk, plan)
				}
				// CR-576 FIX-1: the changes are each set's own, found by the
				// key, never every table's: a seq scan of data_table_changes
				// grows with the whole ledger (83-122 ms at 1.5-2M changes for
				// 20,000 read), whatever this table holds or the cap.
				for _, pin := range []string{noSeqScans, noNestedLoops} {
					if pin != noSeqScans {
						plan = putBackPlan(t, ctx, env.PG, pin, mode, q.name, q.text, q.run)
					}
					if scan, probe := strings.Contains(plan, putBackChangesScan), strings.Contains(plan, putBackChangesProbe); scan || !probe {
						t.Errorf("%s: the put back's %s (%s, %s) reads data_table_changes other than by %q, set by set (a seq scan of it: %t, the probe: %t):\n%s",
							stage, q.name, mode, pin, putBackChangesProbe, scan, probe, plan)
					}
				}
			}
		}
	}
	checkUp("after every migration")

	read := func(dir string) string {
		t.Helper()
		files, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*_data_table_change_sets_table_at."+dir+".sql"))
		if err != nil || len(files) != 1 {
			t.Fatalf("its %s file: %v %v", dir, files, err)
		}
		b, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	inTx := func(step, q string) {
		t.Helper()
		tx, err := env.PG.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, q); err != nil {
			_ = tx.Rollback()
			t.Fatalf("%s, in a transaction as sqlx runs it: %v", step, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("%s: commit: %v", step, err)
		}
	}
	up, down := read("up"), read("down")
	inTx("down", down)
	var left int
	if err := env.PG.QueryRowContext(ctx, `SELECT count(*) FROM pg_indexes WHERE indexname = $1`, putBackIndex).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("the down left %s", putBackIndex)
	}
	// With the index gone, no other may hand the count's or the read's sets
	// in their order: the plan sorts them by (table_id, at). An order the
	// ledger's index by time alone hands too (table_id = $1, ordered by at) is
	// the planner's to take by cost, and it takes it, walking every table's
	// sets since $2, whenever it overestimates this table's (CR-576 FIX-3).
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, q := range putBackStatements(mine, since) {
			if plan := putBackPlan(t, ctx, env.PG, noSeqScans, mode, q.name, q.text, q.run); !strings.Contains(plan, putBackSetsOrder) {
				t.Errorf("without %s, the put back's %s (%s) takes its sets in an order another index hands (no %q):\n%s",
					putBackIndex, q.name, mode, putBackSetsOrder, plan)
			}
		}
	}
	applyUp := func(step string) {
		t.Helper()
		if strings.HasPrefix(up, "-- no-transaction") {
			exec(up)
		} else {
			inTx(step, up)
		}
	}
	applyUp("up")
	checkUp("down and up again")
	// The up once more over the live index, as a rerun after a lost connection
	// finds it: IF NOT EXISTS makes it a no-op, never "already exists".
	applyUp("up over the index")
	checkUp("up again over the index")
}

// A table put back to a point after which other tables (or agents, or an
// import) wrote most of the ledger. The planner takes a set's table and its
// time as independent, so it expects the table's share of the ledger times
// the share written since: here about 68,000 sets where the table has 5,000
// (CR-576 FIX-3; run 1 expected 346,494 where there were 10,000). With
// nothing to stop it early, the read then took every table's change sets in a
// Seq Scan and sorted them: 423-538 ms at 2.5M sets, growing with the whole
// ledger. The count, for its part, walked the ledger's index by time alone
// (idx_data_table_change_sets_at), filtering out every other table's sets
// since: with no more than the cap there, its LIMIT never ended the walk
// (run 1's generic count, 473-1002 ms). Planned at the planner's own costs
// (seq scans allowed, the values a put back passes; the custom plan the app
// runs first and auto keeps, and the generic one), the count and the read
// each take the table's sets from the (table_id, at) index, earliest first,
// and stop at the cap. The ledger is stored in time order, as the app appends
// it, so its index by time looks cheap to walk.
func TestThePutBacksReadTakesATablesSetsFromTheIndexWhenOthersWroteMostOfTheLedgerSince(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// Mine: 100,000 change sets a minute apart, the last 5,000 after the point.
	// Busy: 200,000 sets ten seconds apart, every one after it. Two changes a set.
	const mineSets, mineSince, busySets = 100000, 5000, 200000
	owner, mine, busy := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'skew@putback.test', 'skew', 'Skew', NOW(), NOW())`, owner)
	for _, table := range []uuid.UUID{mine, busy} {
		exec(`INSERT INTO data_tables (id, name, visibility, created_by) VALUES ($1, 'Launch budget', 'private', $2)`, table, owner)
	}
	var since string
	if err := env.PG.QueryRowContext(ctx, `SELECT (timestamptz '2026-01-01 00:00:00+00' + $1::int * interval '1 minute')::text`, mineSets-mineSince).Scan(&since); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO data_table_change_sets (id, table_id, actor, actor_kind, kind, rows, at)
		SELECT md5(t::text || i)::uuid, t, $3, k, 'edit', 1, at FROM (
			SELECT $1::uuid, i, 'person', timestamptz '2026-01-01 00:00:00+00' + i * interval '1 minute' FROM generate_series(1, $4::int) i
			UNION ALL
			SELECT $2::uuid, i, 'agent', $5::timestamptz + i * interval '10 seconds' FROM generate_series(1, $6::int) i
		) s (t, i, k, at) ORDER BY at`, mine, busy, owner, mineSets, since, busySets)
	exec(`INSERT INTO data_table_changes (change_set, seq, table_id, row_id, field, before, after, at)
		SELECT s.id, k, s.table_id, md5(s.table_id::text || ((abs(hashtext(s.id::text)) + k) % 500))::uuid, 'f' || k, '"was"', '"is"', s.at
		FROM data_table_change_sets s, generate_series(1, 2) k ORDER BY s.at, s.id, k`)
	exec(`ANALYZE data_table_change_sets`)
	exec(`ANALYZE data_table_changes`)
	var there int
	if err := env.PG.QueryRowContext(ctx, `SELECT count(*) FROM data_table_change_sets WHERE table_id = $1 AND at > $2`, mine, since).Scan(&there); err != nil {
		t.Fatal(err)
	}
	if there != mineSince {
		t.Fatalf("mine has %d change sets after %s, want %d", there, since, mineSince)
	}
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, q := range putBackStatements(mine, since) {
			plan := putBackPlan(t, ctx, env.PG, seqScansAllowed, mode, q.name, q.text, q.run)
			var sets string // the plan's line that reads the change sets, with the rows the planner expects there
			for line := range strings.Lines(plan) {
				if strings.Contains(line, " on data_table_change_sets ") {
					sets = strings.TrimSpace(line)
					break
				}
			}
			scan, walk := strings.Contains(plan, putBackSetsScan), strings.Contains(plan, putBackTimeIndex)
			// In order from the index, so the LIMIT stops it at the cap: a sort
			// of the sets reads every one since $2 first.
			sorted := strings.Contains(plan, putBackSetsOrder)
			if scan || walk || sorted || !strings.Contains(plan, putBackIndex) || strings.Contains(plan, putBackChangesScan) {
				t.Errorf("the put back's %s (%s, %s) takes table %s's change sets other than in order from %s (a seq scan of every table's: %t; "+
					"a walk of every table's by time: %t; sorted, not stopped at the cap: %t); the planner expects %s; %d are there:\n%s",
					q.name, mode, seqScansAllowed, mine, putBackIndex, scan, walk, sorted, sets, there, plan)
			}
		}
	}
}

// The planner settings putBackPlan plans under: no whole-table scans (so the
// plan shows which index a statement can use, whatever the rows' count),
// scans allowed and nested loops priced out (so the plan shows whether a
// statement can be read other than set by set), or nothing priced out (so the
// plan is the one the planner picks at its own costs).
const (
	noSeqScans      = "enable_seqscan = off"
	noNestedLoops   = "enable_nestloop = off"
	seqScansAllowed = "enable_seqscan = on"
	putBackSetsScan = "Seq Scan on data_table_change_sets "
	// The ledger's index by time alone, every table's sets in one order: a
	// put back walking it from $2 filters out every other table's sets since.
	putBackTimeIndex = "idx_data_table_change_sets_at "
	// The order only the (table_id, at) index hands: without it, a sort.
	putBackSetsOrder = "Sort Key: s.table_id, s.at"
)

// putBackStatements are the put back's count and read, prepared as the
// statements putBackPlan explains, for table mine after since at the
// shipped caps.
func putBackStatements(mine uuid.UUID, since string) []struct{ name, text, run string } {
	return []struct{ name, text, run string }{
		{"count", tableDomain.PutBackCountSQL, `EXPLAIN EXECUTE putback_count('` + mine.String() + `', '` + since + `', 20001, 10001)`},
		{"read", tableDomain.PutBackChangesSQL, `EXPLAIN EXECUTE putback_read('` + mine.String() + `', '` + since + `', 20001)`},
	}
}

// putBackPlan is EXPLAIN's text for one of the put back's statements on a
// connection with the planner setting pin.
func putBackPlan(t *testing.T, ctx context.Context, db *sql.DB, pin, mode, name, text, run string) string {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	params := "(uuid, timestamptz, int, int)"
	if name == "read" {
		params = "(uuid, timestamptz, int)"
	}
	for _, q := range []string{
		`SET LOCAL ` + pin,
		`SET LOCAL plan_cache_mode = ` + mode,
		`PREPARE putback_` + name + ` ` + params + ` AS ` + text,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// A prepared statement outlives the transaction: the connection goes back
	// to the pool without it.
	defer func() { _, _ = tx.ExecContext(ctx, `DEALLOCATE putback_`+name) }()
	rows, err := tx.QueryContext(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "\n")
}
