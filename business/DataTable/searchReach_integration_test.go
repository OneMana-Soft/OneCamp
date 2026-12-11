//go:build integration

package business

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Who finds a table's rows moves with the table at once (notion-db-13): the
// table's own write (writeTablesSearchEntries) writes its visibility onto
// every row entry that says otherwise, in one update-by-query against a real
// OpenSearch mapped as the server maps it, before its rows are written again
// a page at a time (writeRowsAfter). So while a big table's rows are written
// again, nobody who just lost the table counts them, and a row write that
// fails part way leaves no row found by someone who may no longer open it.
// On a one-row table the rows' own write hides a reach update that never
// ran (tests/integration table_search_test.go), so this writes the table
// alone.
func TestATablesOwnWriteMovesWhoFindsItsRowsAtOnce(t *testing.T) {
	w := newRelationWorld(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("create the indices: %v", err)
	}
	tb, name := w.table("Vendors")
	row, err := CreateRow(w.ctx, tb.Id, RowInput{Values: map[string]interface{}{name.Id.String(): "Acme Corp"}}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTableSearchEntries(w.ctx, tb.Id); err != nil {
		t.Fatal(err)
	}
	if err := opensearchInit.RefreshIndices(w.ctx, openSearchStruct.TABLE_INDEX, openSearchStruct.TABLE_ROW_INDEX); err != nil {
		t.Fatal(err)
	}
	if !rowEntryIsTheWorkspaces(t, search.URL, row.Id.String()) {
		t.Fatalf("the workspace's table's row isn't found by the workspace")
	}

	// Hidden in the store, as UpdateTable leaves it, then the table alone
	// written: its rows' entries follow before any of them is written again.
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(w.ctx, `UPDATE data_tables SET visibility = $1 WHERE id = $2`, model.VisibilityPrivate, tb.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := writeTablesSearchEntries(w.ctx, []uuid.UUID{tb.Id}); err != nil {
		t.Fatal(err)
	}
	if rowEntryIsTheWorkspaces(t, search.URL, row.Id.String()) {
		t.Errorf("hidden, the table's row is found by the whole workspace until the row is written again")
	}
}

// rowEntryIsTheWorkspaces reads a row's entry as the index holds it now and
// says whether it is found by everyone in the workspace.
func rowEntryIsTheWorkspaces(t *testing.T, url, id string) bool {
	t.Helper()
	res, err := http.Get(url + "/" + openSearchStruct.TABLE_ROW_INDEX + "/_doc/" + id)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var got struct {
		Found  bool                                `json:"found"`
		Source openSearchStruct.OpenSearchTableRow `json:"_source"`
	}
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatalf("read the row's entry: %v", err)
	}
	if !got.Found {
		t.Fatalf("the row has no entry")
	}
	return got.Source.TablePublic
}
