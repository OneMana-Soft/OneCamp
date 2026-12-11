package models

import (
	"context"
	"encoding/json"
	"fmt"

	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
)

// TableReach is who finds a table's rows: whether the table is shown to the
// workspace (Public), and its creator.
type TableReach struct {
	Table     string
	Public    bool
	CreatedBy string
}

// tableReachScript writes who finds a table's rows (its table's visibility and
// creator, from params.reach by the row's table) onto a row's entry.
const tableReachScript = `def r = params.reach[ctx._source.` + openSearchStruct.TABLE_ROW_TABLE_FIELD + `]; ctx._source.row_table_public = r.public; ctx._source.row_table_created_by = r.created_by;`

// tableReachBody is the update-by-query body that writes who finds each
// table's rows onto each of their entries that says otherwise, and on no
// other: a table whose reach didn't change matches nothing. One clause per
// table, any of which matches. Pure.
func tableReachBody(reach []TableReach) string {
	clauses := make([]map[string]any, 0, len(reach))
	params := make(map[string]any, len(reach))
	for _, r := range reach {
		clauses = append(clauses, map[string]any{"bool": map[string]any{
			"filter": []map[string]any{{"term": map[string]any{openSearchStruct.TABLE_ROW_TABLE_FIELD: r.Table}}},
			"must_not": []map[string]any{{"bool": map[string]any{"filter": []map[string]any{
				{"term": map[string]any{"row_table_public": r.Public}},
				{"term": map[string]any{"row_table_created_by": r.CreatedBy}},
			}}}},
		}})
		params[r.Table] = map[string]any{"public": r.Public, "created_by": r.CreatedBy}
	}
	query := map[string]any{"bool": map[string]any{"should": clauses, "minimum_should_match": 1}}
	raw, _ := json.Marshal(query)
	return markBody(tableReachScript, string(raw), map[string]any{"reach": params})
}

// SyncTableReachInOpenSearch keeps the entries of tables' rows in step with
// who may find them: each table's visibility (public, shown to the workspace)
// and its creator, as the table has them now. One update-by-query for them
// all, settled (updateByQuerySettled), over the rows whose entries say
// otherwise.
func SyncTableReachInOpenSearch(ctx context.Context, reach []TableReach) error {
	var asked []TableReach
	for _, r := range reach {
		if r.Table != "" {
			asked = append(asked, r)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	if _, err := updateByQuerySettled(ctx, []string{openSearchStruct.TABLE_ROW_INDEX}, tableReachBody(asked)); err != nil {
		return fmt.Errorf("search: who finds the rows of %d tables wasn't written: %w", len(asked), err)
	}
	return nil
}
