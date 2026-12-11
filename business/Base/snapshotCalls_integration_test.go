//go:build integration

package business

// What a base snapshot costs the store (MAIN's grant CR 4852 of the two
// per-table loops, take and restore): each table a snapshot names costs a
// fixed number of Postgres trips, whatever the number of tables, and no
// graph call. The bounds are the measured costs, so a change that adds a
// trip per table fails here first.

import (
	"testing"
	"time"

	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Postgres trips per table a snapshot covers, as measured 8 Dec 2026 on
// at17-be c9c523ebf (logs/at17/integ-base2.log: 1 table took 4 trips and
// restored in 10, 3 tables took 8 and restored in 24): a take names one
// version a table (2 trips), a restore puts one table back (7); the fixed
// cost besides is take 2, restore 3. A loop that costs more per table fails
// here (MAIN's GRANT CR 4852 for the four store-loop lines).
const (
	takeTripsPerTable    = 2
	restoreTripsPerTable = 7
)

func TestASnapshotsStoreCallsGrowByTable(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	calls := integration.CountStoreCalls(t, w.env, "127.0.0.1:1")
	type cost struct{ take, restore int }
	measure := func(n int) cost {
		b, err := Create(ctx, Input{Name: "Measured", Visibility: "workspace"}, w.owner)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			tb := w.table("T", tableModel.VisibilityWorkspace, b.Id, w.owner)
			w.row(tb, w.owner, "a")
		}
		time.Sleep(5 * time.Millisecond)
		calls.Reset()
		snap, err := TakeSnapshot(calls.Context(ctx), b.Id, SnapshotInput{Name: "Measured"}, w.owner)
		if err != nil || snap.Tables != n {
			t.Fatalf("take over %d tables: %+v %v", n, snap, err)
		}
		take, graph := calls.Trips(), calls.Graph()
		calls.Reset()
		res, err := RestoreSnapshot(calls.Context(ctx), b.Id, snap.Id, RestoreInput{}, w.owner)
		if err != nil || len(res.Tables) != n {
			t.Fatalf("restore over %d tables: %+v %v", n, res, err)
		}
		if graph+calls.Graph() != 0 {
			t.Errorf("a snapshot over %d tables made %d graph calls, want none", n, graph+calls.Graph())
		}
		t.Logf("%d tables: take %d trips, restore %d trips", n, take, calls.Trips())
		return cost{take, calls.Trips()}
	}
	one, three := measure(1), measure(3)
	take, restore := (three.take-one.take)/2, (three.restore-one.restore)/2
	t.Logf("per table: take %d trips, restore %d trips (fixed: take %d, restore %d)", take, restore, one.take-take, one.restore-restore)
	if take > takeTripsPerTable || restore > restoreTripsPerTable {
		t.Errorf("a snapshot's table costs take %d and restore %d trips, want at most %d and %d", take, restore, takeTripsPerTable, restoreTripsPerTable)
	}
}
