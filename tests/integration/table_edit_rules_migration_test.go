//go:build integration
// +build integration

package integration_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/akashc777/OneCamp/tests/integration"
)

// TestTableEditRulesMigrationUpDownUp: migration 618 (a table's edit rules)
// goes up, down and up again cleanly: the table with its two foreign key
// indexes after each up, nothing after each down.
func TestTableEditRulesMigrationUpDownUp(t *testing.T) {
	read := func(dir string) string {
		t.Helper()
		_, here, _, _ := runtime.Caller(0)
		b, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "..", "migrations", "618_data_table_edit_rules."+dir+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	up, down := read("up"), read("down")
	env := integration.SetupEnv(t)
	for i, step := range []struct {
		sql             string
		tables, indexes int
	}{{down, 0, 0}, {up, 1, 2}, {down, 0, 0}, {up, 1, 2}, {up, 1, 2}} {
		if _, err := env.PG.Exec(step.sql); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		var tables, indexes int
		if err := env.PG.QueryRow(`SELECT
			(SELECT count(*) FROM information_schema.tables WHERE table_name = 'data_table_edit_rules'),
			(SELECT count(*) FROM pg_indexes WHERE tablename = 'data_table_edit_rules' AND indexname LIKE 'idx_fk_data_table_edit_rules_%')`).Scan(&tables, &indexes); err != nil {
			t.Fatal(err)
		}
		if tables != step.tables || indexes != step.indexes {
			t.Errorf("step %d: %d tables and %d foreign key indexes, want %d and %d", i, tables, indexes, step.tables, step.indexes)
		}
	}
}
