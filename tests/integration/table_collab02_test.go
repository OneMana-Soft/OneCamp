//go:build integration
// +build integration

package integration_test

// gsheets-collab-02 on Postgres 12: a row's followers of all of it, read for
// many rows at once; a page's comment counts by row and by cell, in the one
// read the grid already made; and one list of a table's threads on its live
// rows, a page at a time.
//
// Run: PKGS=./tests/integration/ integ_rel.sh <tree> <log> '^(TestFollowersOfManyReadsOneModeOfManyRows|TestOpenCommentCountsByCellCountTheRowAndEachCell|TestTableThreadsPageListsOneTablesLiveRows)$'

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	followModels "github.com/akashc777/OneCamp/models/postgres/Follow"
	threadModels "github.com/akashc777/OneCamp/models/postgres/Thread"
	"github.com/akashc777/OneCamp/tests/integration"
)

// collab02World is a connected database with a person, a table and its rows.
type collab02World struct {
	env   *integration.Env
	owner uuid.UUID
}

func newCollab02World(t *testing.T) *collab02World {
	t.Helper()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(context.Background(), env.DSN); err != nil {
		t.Fatal(err)
	}
	w := &collab02World{env: env, owner: uuid.New()}
	w.exec(t, `INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'maya@acme.test', 'maya', 'Maya', NOW(), NOW())`, w.owner)
	return w
}

func (w *collab02World) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := w.env.PG.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func (w *collab02World) table(t *testing.T, name string, rows int) (uuid.UUID, []uuid.UUID) {
	t.Helper()
	id := uuid.New()
	w.exec(t, `INSERT INTO data_tables (id, name, created_by) VALUES ($1, $2, $3)`, id, name, w.owner)
	out := make([]uuid.UUID, rows)
	for i := range out {
		out[i] = uuid.New()
		w.exec(t, `INSERT INTO data_table_rows (id, table_id, position, created_by) VALUES ($1, $2, $3, $4)`, out[i], id, i, w.owner)
	}
	return id, out
}

// thread starts a thread on a row (on its cell field, or the row when field
// is empty) at the time given, with n live comments and one deleted.
func (w *collab02World) thread(t *testing.T, row uuid.UUID, field, status string, at time.Time, n int) uuid.UUID {
	t.Helper()
	id := uuid.New()
	anchor, meta := "none", any(nil)
	if field != "" {
		anchor, meta = "cell", `{"field":"`+field+`"}`
	}
	var resolvedAt any
	var resolvedBy any
	if status == "resolved" {
		resolvedAt, resolvedBy = at, w.owner
	}
	w.exec(t, `INSERT INTO threads (id, resource_kind, resource_uuid, anchor_kind, anchor_meta, status, resolved_by, resolved_at, created_by, created_at, updated_at)
		VALUES ($1, 'table_row', $2, $3, $4::jsonb, $5, $6, $7, $8, $9, $9)`, id, row.String(), anchor, meta, status, resolvedBy, resolvedAt, w.owner, at)
	for i := 0; i <= n; i++ {
		var deletedAt, deletedBy any
		if i == 0 {
			deletedAt, deletedBy = at, w.owner // the first written, then deleted: never counted, never shown
		}
		w.exec(t, `INSERT INTO thread_comments (id, thread_id, resource_kind, resource_uuid, author_uuid, body, created_at, deleted_at, deleted_by)
			VALUES ($1, $2, 'table_row', $3, $4, $5, $6, $7, $8)`, uuid.New(), id, row.String(), w.owner,
			"<p>comment "+string(rune('a'+i))+"</p>", at.Add(time.Duration(i)*time.Minute), deletedAt, deletedBy)
	}
	return id
}

// Who follows all of each of many rows is one read, by the follows' resource
// index; other modes, other kinds and other rows are left out.
func TestFollowersOfManyReadsOneModeOfManyRows(t *testing.T) {
	newCollab02World(t)
	ctx := context.Background()
	a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
	maya, bo, sam := uuid.New(), uuid.New(), uuid.New()
	for _, f := range []struct {
		who       uuid.UUID
		kind, res string
		mode      string
	}{{maya, "table_row", a, "all"}, {bo, "table_row", a, "all"}, {sam, "table_row", a, "mentions"}, {bo, "table_row", b, "all"}, {maya, "doc", c, "all"}, {sam, "table_row", c, "all"}} {
		if err := followModels.SetFollow(ctx, f.who, f.kind, f.res, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	got, err := followModels.FollowersOfMany(ctx, "table_row", []string{a, b, uuid.NewString()}, "all")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got[a]) != 2 || len(got[b]) != 1 || got[b][0] != bo.String() {
		t.Errorf("followers of all: %v", got)
	}
	for _, id := range got[a] {
		if id != maya.String() && id != bo.String() {
			t.Errorf("row a's followers of all name %s", id)
		}
	}
	if none, err := followModels.FollowersOfMany(ctx, "table_row", nil, "all"); err != nil || len(none) != 0 {
		t.Errorf("no rows: %v, %v", none, err)
	}
}

// A page's counts are each row's open comments, by the cell they're on ("" for
// the row's own threads), in one read: resolved threads and deleted comments
// aren't counted.
func TestOpenCommentCountsByCellCountTheRowAndEachCell(t *testing.T) {
	w := newCollab02World(t)
	ctx := context.Background()
	_, rows := w.table(t, "Deals", 3)
	at := time.Now().Add(-time.Hour)
	w.thread(t, rows[0], "", "open", at, 2)
	w.thread(t, rows[0], "status", "open", at, 1)
	w.thread(t, rows[0], "status", "open", at, 2)
	w.thread(t, rows[0], "amount", "resolved", at, 4)
	w.thread(t, rows[1], "amount", "open", at, 1)
	got, err := threadModels.OpenCommentCountsByCell(ctx, "table_row", []string{rows[0].String(), rows[1].String(), rows[2].String()})
	if err != nil {
		t.Fatal(err)
	}
	r0, r1 := got[rows[0].String()], got[rows[1].String()]
	if len(got) != 2 || len(r0) != 2 || r0[""] != 2 || r0["status"] != 3 || len(r1) != 1 || r1["amount"] != 1 {
		t.Errorf("counts by cell: %v", got)
	}
}

// One table's threads on its live rows, newest first, a page at a time:
// another table's, a row in the trash's and the status not asked for are left
// out; each carries its first live comment and how many live comments it holds.
func TestTableThreadsPageListsOneTablesLiveRows(t *testing.T) {
	w := newCollab02World(t)
	ctx := context.Background()
	deals, rows := w.table(t, "Deals", 3)
	_, others := w.table(t, "Vendors", 1)
	base := time.Now().Add(-10 * time.Hour).UTC().Truncate(time.Microsecond)
	newest := w.thread(t, rows[0], "status", "open", base.Add(3*time.Hour), 2)
	middle := w.thread(t, rows[1], "", "open", base.Add(2*time.Hour), 1)
	oldest := w.thread(t, rows[0], "amount", "open", base.Add(1*time.Hour), 3)
	resolved := w.thread(t, rows[1], "", "resolved", base.Add(4*time.Hour), 1)
	w.thread(t, others[0], "", "open", base.Add(5*time.Hour), 1)
	w.thread(t, rows[2], "", "open", base.Add(6*time.Hour), 1)
	w.exec(t, `UPDATE data_table_rows SET deleted_at = NOW() WHERE id = $1`, rows[2])

	page, err := threadModels.TableThreadsPage(ctx, deals, []string{"open"}, time.Time{}, uuid.Nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || page[0].ID != newest || page[1].ID != middle {
		t.Fatalf("the first page: %+v", page)
	}
	first := page[0]
	if first.Row != rows[0] || first.Field != "status" || first.Status != "open" || first.Body != "<p>comment b</p>" ||
		first.Author != w.owner || first.Comments != 2 || !first.CreatedAt.Equal(base.Add(3*time.Hour)) {
		t.Errorf("the newest thread reads %+v", first)
	}
	next, err := threadModels.TableThreadsPage(ctx, deals, []string{"open"}, page[1].CreatedAt, page[1].ID, 2)
	if err != nil || len(next) != 1 || next[0].ID != oldest || next[0].Comments != 3 {
		t.Errorf("the next page: %+v, %v", next, err)
	}
	both, err := threadModels.TableThreadsPage(ctx, deals, []string{"open", "resolved"}, time.Time{}, uuid.Nil, 10)
	if err != nil || len(both) != 4 || both[0].ID != resolved || both[0].Status != "resolved" {
		t.Errorf("open and resolved: %+v, %v", both, err)
	}
}
