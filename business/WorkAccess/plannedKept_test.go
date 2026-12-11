package business

import (
	"context"
	"database/sql"
	"testing"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	taskReadGeneration "github.com/akashc777/OneCamp/models/taskread/generation"
	"github.com/google/uuid"
)

// A reader's restriction rows planned for a reading request are kept for the
// next requests at the count of committed changes taken when they were
// planned, as the Cache's own read keeps them: a change committed while they
// were being read (between the plan and its Then) may not be in them, so the
// next read asks again instead of being served them.
func TestPlannedRestrictionRowsAreKeptAtTheCountTheyWerePlannedAt(t *testing.T) {
	old := postgresInit.DBConn
	t.Cleanup(func() { postgresInit.DBConn = old })
	postgresInit.DBConn = &postgresInit.DB{SqlDB: &sql.DB{}}
	ctx := taskReadGeneration.Cacheable(taskReadGeneration.With(context.Background(), 7, true))
	plan := func(reader uuid.UUID) pgexec.Planned {
		t.Helper()
		_, p := planCandidates(ctx, reader.String())
		if len(p.Reads) != 1 || p.Then == nil {
			t.Fatalf("a reader with nothing kept: planned %d reads, then %v; want one read and a Then", len(p.Reads), p.Then != nil)
		}
		return p
	}

	still := uuid.New()
	p := plan(still)
	p.Then()
	if _, ok := keptCandidates.Kept(ctx, still.String()); !ok {
		t.Fatal("rows read with no change committed meanwhile: not kept for the next read")
	}

	moved := uuid.New()
	p = plan(moved)
	taskReadGeneration.Bump(context.Background(), "plannedKept_test")
	p.Then()
	if _, ok := keptCandidates.Kept(ctx, moved.String()); ok {
		t.Error("rows read across a committed change: kept as if read after it, want the next read to ask again")
	}
}
