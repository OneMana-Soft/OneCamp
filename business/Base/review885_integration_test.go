//go:build integration

package business

// CODE-REVIEWER-885 (AT17 R1) proofs. Each test states the rule it holds the
// head to; a FAIL here is a finding.

import (
	"context"
	"testing"
	"time"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	baseDomain "github.com/akashc777/OneCamp/domain/Base"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/Base"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

// R1: a person without access never sees an item's title. A member's own
// table, deleted, in a workspace base its owner then closes: the member no
// longer opens it, so the tables' trash must not name it to them.
func TestR885TrashNamesNoTableInABaseClosedToItsReader(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	ws, pv := "workspace", "private"
	b, err := Create(ctx, Input{Name: "Team", Visibility: ws}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	tb := w.table("Secret plans", tableModel.VisibilityWorkspace, b.Id, w.member)
	if err := tableBusiness.DeleteTable(ctx, tb.Id, w.member); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := Update(ctx, b.Id, Patch{Visibility: &pv, Confirm: true}, w.owner); err != nil {
		t.Fatalf("close: %v", err)
	}
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, tb.Id); ok {
		t.Fatal("precondition: the member still opens the table")
	}
	trash, err := tableBusiness.TablesTrash(ctx, w.member)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range trash {
		if it.Table.Id == tb.Id {
			t.Errorf("the trash names %q to a member whose base closed to them", it.Table.Name)
		}
	}
	if _, err := tableBusiness.RestoreTable(ctx, tb.Id, w.member); err == nil {
		t.Error("the member restored a table in a base closed to them")
	}
}

// R2: a deleted base holds no live table. Restoring a table from the trash
// whose base was deleted meanwhile must not leave a live table in a deleted
// base (listed nowhere as a base, shown by the web under "Tables").
func TestR885ARestoredTableNeverLivesInADeletedBase(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Scratch"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	tb := w.table("Draft", tableModel.VisibilityWorkspace, b.Id, w.owner)
	if err := tableBusiness.DeleteTable(ctx, tb.Id, w.owner); err != nil {
		t.Fatalf("delete table: %v", err)
	}
	if err := Delete(ctx, b.Id, w.owner); err != nil {
		t.Fatalf("delete base: %v", err)
	}
	if _, err := tableBusiness.RestoreTable(ctx, tb.Id, w.owner); err != nil {
		t.Logf("restore refused (fine): %v", err)
		return
	}
	got, err := tableModel.GetTableByID(ctx, tb.Id)
	if err != nil || got == nil {
		t.Fatalf("read back: %v", err)
	}
	if got.BaseID == b.Id {
		listed, _ := List(ctx, w.owner)
		inList := false
		for _, it := range listed {
			inList = inList || it.Id == b.Id
		}
		t.Errorf("a restored table is live in deleted base %s (base listed: %v, closed %v)", b.Id, inList, got.BaseClosed)
	}
}

// R3: a delete of a base and a move into it at the same moment. The move
// holds the base FOR SHARE (MoveTableSQL) and SoftDeleteSQL counts the base's
// live tables in a NOT EXISTS read with the statement's snapshot: the delete
// must never succeed with the moved table live in it.
func TestR885ADeleteRacingAMoveLeavesNoTableInADeletedBase(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Empty"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	tb := w.table("Mover", tableModel.VisibilityWorkspace, b.Id, w.owner)
	// Out to the Tables base first, so the base is empty.
	if _, err := MoveTable(ctx, tb.Id, MoveInput{Base: DefaultBase, Confirm: true}, w.owner); err != nil {
		t.Fatalf("move out: %v", err)
	}
	tx, err := postgresInit.DBConn.SqlDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var moved string
	if err := tx.QueryRowContext(ctx, baseDomain.MoveTableSQL, tb.Id, b.Id).Scan(&moved); err != nil {
		_ = tx.Rollback()
		t.Fatalf("the move (in its transaction): %v", err)
	}
	type res struct {
		done bool
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		d, err := model.SoftDelete(context.Background(), b.Id, w.owner.UserID)
		ch <- res{d, err}
	}()
	time.Sleep(700 * time.Millisecond) // the delete is waiting on the move's FOR SHARE
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatalf("delete: %v", r.err)
	}
	got, _ := tableModel.GetTableByID(ctx, tb.Id)
	if r.done && got != nil && got.DeletedAt == nil && got.BaseID == b.Id {
		t.Errorf("the base was deleted while the table that moved into it is live there (closed %v)", got.BaseClosed)
	}
}
