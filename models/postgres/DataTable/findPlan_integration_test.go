//go:build integration

package models_test

// A view's find is planned for its own run (rowQueryModel.go
// plannedForItsFind, airtable-16, CODE-REVIEWER-875 item 3). Its statement
// text is the same for every table and every word, and the pool prepares a
// statement once a session: after five runs Postgres may keep the generic
// plan, which reads the find's trigram index over every table's rows. So on
// ONE pooled session, after six finds on a 100,000-row table, a 300-row
// table's find must still read its own rows: its count, its window and its
// summaries each read at most a find's budget of the index's entries.
//
// The test asserts the index entries the read took on the rows' indexes,
// not a time: a plan reads the same entries whatever the machine's load. The
// generic plan reads the find index's entries of every row that holds a word
// every big row holds (100,030); a plan for the small table's own run reads
// its own rows' few. The counts are read once the one session has sent them,
// with the session kept (integration.SettledTableStatsKeepingSessions).
//
// Run: integ.sh with PKGS='./models/postgres/DataTable/' and
// '^TestASmallTablesFindAfterABigTablesFindsReadsItsOwnRows$'

import (
	"context"
	"testing"
	"time"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// findBudget is the most index entries one find's read may take: a window's
// (business/RowQuery windowEntries).
const findBudget = 4040

func TestASmallTablesFindAfterABigTablesFindsReadsItsOwnRows(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	integration.StatementsGetAMinute(t)
	fill := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("fill: %v", err)
		}
	}
	me, big, small := uuid.New(), uuid.New(), uuid.New()
	fill(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'owner@example.test', 'owner', 'Owner', NOW(), NOW())`, me)
	fill(`INSERT INTO data_tables (id, name, created_by, created_at, updated_at)
		VALUES ($1, 'Big', $3, NOW(), NOW()), ($2, 'Small', $3, NOW(), NOW())`, big, small, me)
	// Every big row holds alpha, deal, note, pune and office; deal01 to
	// deal06 are each in a tenth of them; deal000042 is in one. A tenth of the
	// small rows hold alpha.
	fill(`INSERT INTO data_table_rows (id, table_id, "values", position, row_no, created_by, created_at, updated_at)
		SELECT md5('big' || g)::uuid, $1, jsonb_build_object('a', 'Alpha deal' || lpad(g::text, 6, '0'), 'b', g % 1000,
			'c', 'note ' || md5(g::text), 'd', 'Pune office'), g, g, $2, NOW(), NOW()
		FROM generate_series(1, 100000) g`, big, me)
	fill(`INSERT INTO data_table_rows (id, table_id, "values", position, row_no, created_by, created_at, updated_at)
		SELECT md5('small' || g)::uuid, $1, jsonb_build_object('a', 'Item ' || g,
			'b', CASE WHEN g % 10 = 0 THEN 'alpha' ELSE 'beta' END), g, g, $2, NOW(), NOW()
		FROM generate_series(1, 300) g`, small, me)
	fill(`VACUUM ANALYZE data_table_rows`)

	// ONE pooled session for every read, for as long as the test runs.
	db := postgresInit.DBConn.SqlDB
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	session := func() (pid int64) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("the session: %v", err)
		}
		return pid
	}
	pid := session()

	// A find of one word, as business/RowQuery searchSQL writes it.
	where := tableDomain.RowFindSQL + `$2::text`
	count := func(table uuid.UUID, like string) (int, error) {
		return model.CountRowsWhere(ctx, table, where, []any{like}, 100000) // business/RowQuery CountCap
	}
	window := func(table uuid.UUID, like string) (int, error) {
		rows, err := model.QueryRowWindow(ctx, table, "", where, nil, "ORDER BY r.position, r.id", []any{like}, 0, 101)
		return len(rows), err
	}
	summary := func(table uuid.UUID, like string) (n int, err error) {
		err = model.SummarizeRowsWhere(ctx, table, "", "count(*)", where, "", []any{like}, 0, func(r pgexec.Row) error { return r.Scan(&n) })
		return n, err
	}

	// The counts see the session's reads: a big table's find of a word in
	// one row reads its few entries through the index. Its count stops at 10,
	// a statement of its own, so the count's plans below are made from the
	// big table's six finds alone.
	before := entries(ctx, t)
	if n, err := model.CountRowsWhere(ctx, big, where, []any{"%deal000042%"}, 10); err != nil || n != 1 {
		t.Fatalf("the big table's find of deal000042: %d rows, %v; want 1", n, err)
	}
	if read := entries(ctx, t) - before; read < 1 {
		t.Fatalf("the big table's find of deal000042 read %d index entries; want some: the counts don't see the session's reads", read)
	}

	words := []string{"%alpha%", "%deal%", "%office%", "%note%", "%pune%", "%alpha%"}
	medium := []string{"%deal01%", "%deal02%", "%deal03%", "%deal04%", "%deal05%", "%deal06%"}
	for _, r := range []struct {
		name string
		big  []string
		read func(uuid.UUID, string) (int, error)
		want int
	}{
		{"count", words, count, 30},
		{"window", medium, window, 30},
		{"summaries", words, summary, 30},
	} {
		for _, w := range r.big {
			if _, err := r.read(big, w); err != nil {
				t.Fatalf("%s: the big table's find of %s: %v", r.name, w, err)
			}
		}
		before := entries(ctx, t)
		start := time.Now()
		n, err := r.read(small, "%alpha%")
		took := time.Since(start)
		read := entries(ctx, t) - before
		t.Logf("%s: the small table's find of alpha after six on the big table: %d rows in %v, %d index entries", r.name, n, took, read)
		if err != nil || n != r.want {
			t.Fatalf("%s: the small table's find of alpha: %d rows, %v; want %d", r.name, n, err, r.want)
		}
		if read > findBudget {
			t.Errorf("%s: the small table's find of alpha, after six finds on the big table in the same session, read %d index entries, past a find's budget of %d: it ran a plan made for no table, over every table's rows", r.name, read, findBudget)
		}
	}
	if now := session(); now != pid {
		t.Fatalf("the reads ran on sessions %d and %d; want one", pid, now)
	}
}

// entries is the index entries the rows' reads have taken, once the one
// pooled session has sent its counts, the session kept.
func entries(ctx context.Context, t *testing.T) int64 {
	t.Helper()
	return integration.SettledTableStatsKeepingSessions(ctx, t, "data_table_rows").IndexTuples
}
