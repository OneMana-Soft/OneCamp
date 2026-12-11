//go:build integration

package business_test

import (
	"context"
	"testing"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Reads a pooled connection made before a window must not land in it
// (V-1502). Postgres 12 sends a backend's counts at the end of a statement
// only once half a second has passed since it last sent them, or when the
// backend ends: a connection that read the rows and went back to the pool
// idle keeps that read to itself until its next statement, which may be the
// next window's. Counts that only "held still for a second" are read before
// it arrives.
func TestReadsMadeBeforeAWindowStayOutOfIt(t *testing.T) {
	integration.ConnectServerPostgres(t)
	ctx := context.Background()
	db := postgresInit.DBConn.SqlDB
	a, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// a sends its counts at the end of a statement more than half a second
	// after it last sent them, then reads the rows at once: that read waits
	// in a for a's next statement.
	if _, err := a.ExecContext(ctx, `SELECT pg_sleep(0.55)`); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExecContext(ctx, `SELECT count(*) FROM data_table_rows`); err != nil {
		t.Fatal(err)
	}
	// a goes back to the pool first, so the reads below take b: the pool
	// hands out the connection that went back last.
	_ = a.Close()
	_ = b.Close()
	before := readsNow(ctx, t)

	// The window: its one statement lands on a, as a window's work may.
	b, err = db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err = db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.ExecContext(ctx, `SELECT 1`); err != nil {
		t.Fatal(err)
	}
	_ = b.Close()
	_ = a.Close()
	after := readsNow(ctx, t)

	if after != before {
		t.Errorf("a window that read nothing counted %d scans through the rows, %d rows and %d index entries: a read made before it opened",
			after.seqScans-before.seqScans, after.seqTuples-before.seqTuples, after.indexTuples-before.indexTuples)
	}
}

// Every read a window makes lands in it, however soon after the window its
// counts are read. Postgres 12 serves a statistics snapshot up to half a
// second old, so one read straight after the window's connections end can
// still be served the snapshot taken as the window opened, without the counts
// those connections sent as they ended: the settle reads until two reads
// agree.
func TestReadsMadeInsideAWindowAllLandInIt(t *testing.T) {
	integration.ConnectServerPostgres(t)
	ctx := context.Background()
	db := postgresInit.DBConn.SqlDB
	// Half a second on, the window's opening read takes a fresh snapshot.
	if _, err := db.ExecContext(ctx, `SELECT pg_sleep(0.55)`); err != nil {
		t.Fatal(err)
	}
	before := readsNow(ctx, t)
	const scans = 3
	for i := 0; i < scans; i++ {
		if _, err := db.ExecContext(ctx, `SELECT count(*) FROM data_table_rows`); err != nil {
			t.Fatal(err)
		}
	}
	after := readsNow(ctx, t)
	if got := after.seqScans - before.seqScans; got != scans {
		t.Errorf("a window that read the rows through %d times counted %d scans: its own last counts were left out", scans, got)
	}
}
