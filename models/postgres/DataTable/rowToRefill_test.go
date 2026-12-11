package models

import (
	"strings"
	"testing"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
)

// The row an autofill's turn reads (RowToRefill) is scanned as every row is
// (scanRow), so its statement names rowColumns, in their order.
func TestRowToRefillReadsTheRowsColumns(t *testing.T) {
	if !strings.HasPrefix(tableDomain.RowToRefillSQL, "SELECT "+rowColumns+"\n") {
		t.Errorf("tableDomain.RowToRefillSQL doesn't select rowColumns, in their order: %.160s", tableDomain.RowToRefillSQL)
	}
}
