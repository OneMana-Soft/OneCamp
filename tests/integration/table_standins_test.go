//go:build integration

package integration_test

// A table world's helper on this edition: the AI edition keeps lastHow in its
// table_changes_seen_test.go, which drives the AI's table tool and so isn't
// here, and the shared table_rules_test.go and table_rules_maker_test.go call
// it. The code is the AI edition's as it is.

import (
	"testing"

	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// lastHow is who made table's newest change set, and how.
func (w *tableWorld) lastHow(t *testing.T, tb *dataTableModel.DataTable) (uuid.UUID, string) {
	t.Helper()
	var actor uuid.UUID
	var kind string
	if err := w.env.PG.QueryRow(`SELECT actor, actor_kind FROM data_table_change_sets WHERE table_id = $1 ORDER BY at DESC, id DESC LIMIT 1`, tb.Id).Scan(&actor, &kind); err != nil {
		t.Fatal(err)
	}
	return actor, kind
}
