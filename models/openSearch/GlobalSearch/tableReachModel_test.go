package models

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Who finds each table's rows is written onto the entries of its rows that
// say otherwise, and on no other: a table whose reach didn't change matches
// none. Several tables go in one update-by-query, each row given its own
// table's.
func TestTableReachWritesOnlyTheRowsThatSayOtherwise(t *testing.T) {
	var body struct {
		Script struct {
			Source string         `json:"source"`
			Params map[string]any `json:"params"`
		} `json:"script"`
		Query map[string]any `json:"query"`
	}
	if err := json.Unmarshal([]byte(tableReachBody([]TableReach{{"T", true, "U"}, {"S", false, "V"}})), &body); err != nil {
		t.Fatal(err)
	}
	wantParams := map[string]any{"reach": map[string]any{
		"T": map[string]any{"public": true, "created_by": "U"},
		"S": map[string]any{"public": false, "created_by": "V"},
	}}
	if body.Script.Source != tableReachScript || !reflect.DeepEqual(body.Script.Params, wantParams) {
		t.Errorf("script %+v", body.Script)
	}
	raw, _ := json.Marshal(body.Query)
	want := `{"bool":{"minimum_should_match":1,"should":[` +
		`{"bool":{"filter":[{"term":{"row_table_id":"T"}}],"must_not":[{"bool":{"filter":[{"term":{"row_table_public":true}},{"term":{"row_table_created_by":"U"}}]}}]}},` +
		`{"bool":{"filter":[{"term":{"row_table_id":"S"}}],"must_not":[{"bool":{"filter":[{"term":{"row_table_public":false}},{"term":{"row_table_created_by":"V"}}]}}]}}]}}`
	if string(raw) != want {
		t.Errorf("query %s, want %s", raw, want)
	}
}
