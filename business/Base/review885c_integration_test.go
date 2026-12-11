//go:build integration

package business

// CODE-REVIEWER-885 (AT17 R1): Duplicate runs in the request. How long a
// copy of 10,000 rows takes (50,000 is the cap), and what a copy cut halfway
// (a client gone, a deadline) leaves behind.

import (
	"context"
	"fmt"
	"testing"
	"time"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

func TestR885ADuplicateCutHalfwayLeavesNothingLive(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Big", Visibility: "workspace"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	const n = 10000
	rows := func(page func([]tableBusiness.ImportRow) error) error {
		for from := 0; from < n; from += 1000 {
			p := make([]tableBusiness.ImportRow, 0, 1000)
			for i := from; i < from+1000; i++ {
				p = append(p, tableBusiness.ImportRow{Key: fmt.Sprint(i), Cells: map[string]any{"name": fmt.Sprintf("Row %d", i), "n": i}})
			}
			if err := page(p); err != nil {
				return err
			}
		}
		return nil
	}
	start := time.Now()
	if _, err := tableBusiness.ImportBaseAs(ctx, w.owner, tableBusiness.ImportBase{Base: b.Id, Tables: []tableBusiness.ImportTable{
		{Key: "big", Name: "Big", Fields: []tableBusiness.ImportField{
			{Key: "name", Name: "Name", Type: tableModel.FieldText},
			{Key: "n", Name: "N", Type: tableModel.FieldNumber},
		}, Rows: rows},
		{Key: "small", Name: "Small", Fields: []tableBusiness.ImportField{{Key: "name", Name: "Name", Type: tableModel.FieldText}}},
	}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	t.Logf("TIMING seed of %d rows through the importer: %v", n, time.Since(start))

	start = time.Now()
	whole, err := Duplicate(ctx, b.Id, DuplicateInput{WithRows: true}, w.member)
	took := time.Since(start)
	if err != nil {
		t.Fatalf("a whole duplicate: %v", err)
	}
	t.Logf("TIMING a whole duplicate of %d rows: %v (x5 for the 50,000 cap: ~%v)", n, took, 5*took)
	if err := Delete(ctx, whole.Base.Id, w.member); err == nil {
		t.Log("the whole copy's base deleted while it holds tables?")
	}

	live := func(sql string) int {
		var c int
		if err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, sql, w.member.UserID).Scan(&c); err != nil {
			t.Fatalf("count: %v", err)
		}
		return c
	}
	basesBefore := live(`SELECT count(*) FROM bases WHERE created_by = $1 AND deleted_at IS NULL`)
	tablesBefore := live(`SELECT count(*) FROM data_tables WHERE created_by = $1 AND deleted_at IS NULL`)
	trashBefore, _ := tableBusiness.TablesTrash(ctx, w.member)

	cut, cancel := context.WithTimeout(ctx, took/2)
	defer cancel()
	_, cerr := Duplicate(cut, b.Id, DuplicateInput{WithRows: true}, w.member)
	t.Logf("a duplicate cut at %v answered: %v", took/2, cerr)
	time.Sleep(2 * time.Second)
	if cerr == nil {
		t.Skip("the copy finished before the cut")
	}
	if got := live(`SELECT count(*) FROM bases WHERE created_by = $1 AND deleted_at IS NULL`); got != basesBefore {
		t.Errorf("a cut duplicate left %d live bases of the maker's (%d before)", got, basesBefore)
	}
	if got := live(`SELECT count(*) FROM data_tables WHERE created_by = $1 AND deleted_at IS NULL`); got != tablesBefore {
		t.Errorf("a cut duplicate left %d live tables of the maker's (%d before)", got, tablesBefore)
	}
	trash, _ := tableBusiness.TablesTrash(ctx, w.member)
	t.Logf("LEFT the maker's tables trash grew by %d (copies taken back, each restorable into a deleted base)", len(trash)-len(trashBefore))
	for _, it := range trash {
		if _, err := tableBusiness.RestoreTable(ctx, it.Table.Id, w.member); err == nil {
			got, _ := tableModel.GetTableByID(ctx, it.Table.Id)
			if got != nil {
				var deleted bool
				_ = postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM bases WHERE id = $1`, got.BaseID).Scan(&deleted)
				if deleted {
					t.Errorf("a cut copy's table %q restored from the trash lives in a deleted base", got.Name)
				}
			}
			break
		}
	}
}
