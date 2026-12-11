//go:build integration

package business

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// V-1286: changing a row's links reads the table they point at first. A
// table that isn't there (or the actor can't open) is refused, 403; a read
// that failed is ours: it still changes nothing, but it is no refusal (the
// app answers it as the store's failure, 5xx), and the cause is logged at the
// check. The read fails for real: the linked table's created_at is NULL,
// which its scan refuses. That row is this test's own table and is put back
// before the test reads anything else, and again when it ends.
func TestChangeLinksWhoseOtherTableDidntReadIsNoRefusal(t *testing.T) {
	w := newRelationWorld(t)
	ctx := w.ctx
	vendors, vName := w.table("Vendors")
	budget, bName := w.table("Budget")
	vendor := w.field(budget, "Vendor", model.FieldRelation, map[string]interface{}{"relation_target": "table", "table_id": vendors.Id.String()})
	acme := w.row(vendors, map[string]interface{}{vName.Id.String(): "Acme"})
	booth := w.row(budget, map[string]interface{}{bName.Id.String(): "Booth"})
	exec := func(q string) {
		t.Helper()
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(context.Background(), q, vendors.Id); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const putBack = `UPDATE data_tables SET created_at = NOW() WHERE id = $1 AND created_at IS NULL`
	t.Cleanup(func() { exec(putBack) })

	exec(`UPDATE data_tables SET created_at = NULL WHERE id = $1`)
	logs := linkCheckLogs(t)
	_, _, err := ChangeLinks(ctx, budget.Id, booth, vendor.Id, []uuid.UUID{acme}, nil, w.member)
	exec(putBack)
	switch {
	case err == nil:
		t.Fatal("linked on a read that failed")
	case IsForbidden(err):
		t.Errorf("a read that failed answered as the refusal: %v", err)
	}
	if line := logs.String(); !strings.Contains(line, "ChangeLinks") || !strings.Contains(line, "created_at") {
		t.Errorf("the cause isn't logged at the check: %q", line)
	}
	if got := w.cells(budget, &w.me)[booth][vendor.Id.String()]; labels(got) != "" {
		t.Errorf("a read that failed still linked Booth to %q", labels(got))
	}

	// A table that isn't there any more is refused, as before.
	exec(`UPDATE data_tables SET deleted_at = NOW() WHERE id = $1`)
	if _, _, err := ChangeLinks(ctx, budget.Id, booth, vendor.Id, []uuid.UUID{acme}, nil, w.member); !IsForbidden(err) {
		t.Errorf("links to a table that's gone: %v, want the 403 refusal", err)
	}
}

// linkCheckLogs is what helpers logs at ERROR until the test ends.
func linkCheckLogs(t *testing.T) *linkLogBuffer {
	t.Helper()
	prev := helpers.Logger
	b := &linkLogBuffer{}
	helpers.Logger = slog.New(slog.NewTextHandler(b, &slog.HandlerOptions{Level: slog.LevelError}))
	t.Cleanup(func() { helpers.Logger = prev })
	return b
}

type linkLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *linkLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *linkLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
