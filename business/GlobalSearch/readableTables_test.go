package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	"github.com/google/uuid"
)

func tableHit(id string) *openSearchStruct.GlobalSearchOpenSearchResp {
	return &openSearchStruct.GlobalSearchOpenSearchResp{Type: openSearchStruct.TABLE_TYPE, Table: &openSearchStruct.OpenSearchTable{Uuid: id}}
}

func rowHit(table, id string) *openSearchStruct.GlobalSearchOpenSearchResp {
	return &openSearchStruct.GlobalSearchOpenSearchResp{Type: openSearchStruct.TABLE_ROW_TYPE,
		Row: &openSearchStruct.OpenSearchTableRow{Uuid: id, TableUuid: table, Title: "as indexed"}}
}

// An admin opens every table, as the tables list shows them, so their reach
// on tables and rows is everything; anyone else's is the table view's rule.
// Read as the query has it (sourceQuery), where a nil reach would be a null
// clause matching nothing.
func TestAnAdminFindsEveryTable(t *testing.T) {
	admin := sample
	admin.Who = accessBusiness.Subject{UserUUID: "U", Admin: true}
	for _, s := range sources {
		if s.kind != KindTable && s.kind != KindRow {
			continue
		}
		raw, _ := json.Marshal(sourceQuery(s, admin, part{always: true}))
		if strings.Contains(string(raw), "null") || strings.Contains(string(raw), "_public") || !strings.Contains(string(raw), `"match_all":{}`) {
			t.Errorf("%s: an admin's reach should be every table, got %s", s.index, raw)
		}
		// Every table that isn't in the trash: the trash is nobody's, an
		// admin's included, in the hits and in every count.
		if trash, _ := json.Marshal(notDeleted); !strings.Contains(string(raw), string(trash)) {
			t.Errorf("%s: an admin's reach takes in the trash, got %s", s.index, raw)
		}
		raw, _ = json.Marshal(sourceQuery(s, sample, part{always: true}))
		if strings.Contains(string(raw), "match_all") || !strings.Contains(string(raw), "_public") {
			t.Errorf("%s: a member's reach should be the table view's rule, got %s", s.index, raw)
		}
	}
}

// A table's hit and its rows' say whether the table is shown to the
// workspace, as the table's settings do (left out of the answer, every one
// said it isn't); a row's cells and its table's creator never come back.
func TestATablesHitSaysWhetherItIsShownToTheWorkspace(t *testing.T) {
	for _, f := range []string{"table_public", "row_table_public"} {
		if contains(unreturned, f) {
			t.Errorf("hits never carry %s, so every table and row says it isn't shown to the workspace", f)
		}
	}
	for _, f := range []string{"row_text", "row_table_created_by"} {
		if !contains(unreturned, f) {
			t.Errorf("hits carry %s", f)
		}
	}
}

// A page keeps the tables the Access Resolver lets the asker open at view,
// and the rows the "table_row" rule does (one pass that names them too), and
// nothing either refuses; a check that fails leaves its own kind out and
// every other hit in, and so does one that opens none of its kind.
func TestTablesAndRowsTheAskerCantOpenAreLeftOut(t *testing.T) {
	was, wasRows, wasRepair, wasGo := readableTableThings, readableRowTitles, repairEntry, goRepairs
	defer func() {
		readableTableThings, readableRowTitles, repairEntry, goRepairs = was, wasRows, wasRepair, wasGo
	}()
	repaired := map[string]bool{}
	goRepairs = func(f func()) { f() }
	repairEntry = func(kind, id string) { repaired[kind+" "+id] = true }
	// The tables check and the rows check run at once (keepReadable), so
	// what they were asked is kept under a lock.
	var mu sync.Mutex
	asked := map[string][]string{}
	ask := func(kind string, ids []string) {
		mu.Lock()
		defer mu.Unlock()
		asked[kind] = append(asked[kind], ids...)
	}
	// Fresh ids each run: a repair runs once in its window (registry.SearchEntryRepair).
	t1, t2, r1, r2 := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	readableTableThings = func(_ context.Context, _ accessBusiness.Subject, kind string, ids []string) (map[string]bool, error) {
		ask(kind, ids)
		return map[string]bool{t1: true}, nil
	}
	readableRowTitles = func(_ context.Context, _ accessBusiness.Subject, ids []string) (map[string]dataTableBusiness.RowTitle, bool, error) {
		ask(tableAccess.KindTableRow, ids)
		return map[string]dataTableBusiness.RowTitle{r1: {Title: "Acme"}}, true, nil
	}
	doc := &openSearchStruct.GlobalSearchOpenSearchResp{Type: openSearchStruct.DOC_TYPE, Doc: &openSearchStruct.OpenSearchDoc{}}
	hits := []*openSearchStruct.GlobalSearchOpenSearchResp{tableHit(strings.ToUpper(t1)), tableHit(t2), rowHit(t1, r1), rowHit(t1, r2), doc}

	kept := keepReadable(context.Background(), hits, readChecks(sample, &pageRows{}))
	if len(kept) != 3 || kept[0] != hits[0] || kept[1] != hits[2] || kept[2] != doc {
		t.Fatalf("kept %d hits, want the open table, the open row and the doc", len(kept))
	}
	if len(asked[tableAccess.KindTable]) != 2 || len(asked[tableAccess.KindTableRow]) != 2 || len(asked) != 2 {
		t.Errorf("asked %v, want each table as a table and each row once, by the rows' own rule", asked)
	}
	if !repaired["table "+t2] || !repaired["row "+t1+":"+r2] || len(repaired) != 2 {
		t.Errorf("repaired %v, want the dropped table and the dropped row with its table", repaired)
	}

	readableRowTitles = func(context.Context, accessBusiness.Subject, []string) (map[string]dataTableBusiness.RowTitle, bool, error) {
		return nil, false, errors.New("store down")
	}
	rows := &pageRows{}
	kept = keepReadable(context.Background(), hits, readChecks(sample, rows))
	for _, h := range kept {
		if h.Row != nil {
			t.Errorf("a row was kept though its check failed")
		}
	}
	if len(kept) != 2 {
		t.Errorf("kept %d hits, want the open table and the doc", len(kept))
	}
	if rows.named || len(rows.titles) != 0 {
		t.Errorf("a failed rows check left names to give: %+v", rows)
	}

	// A check that opens none of a page's rows keeps none of them
	// (CODE-REVIEWER-892's R6 showed every row when none was open).
	readableRowTitles = func(context.Context, accessBusiness.Subject, []string) (map[string]dataTableBusiness.RowTitle, bool, error) {
		return map[string]dataTableBusiness.RowTitle{}, true, nil
	}
	rows = &pageRows{}
	kept = keepReadable(context.Background(), hits, readChecks(sample, rows))
	if len(kept) != 2 || kept[0] != hits[0] || kept[1] != doc {
		t.Errorf("every row refused: kept %d hits, want the open table and the doc", len(kept))
	}
	if len(rows.titles) != 0 {
		t.Errorf("every row refused, yet the page has names to give: %+v", rows.titles)
	}
}

// Each row on a page is named as it is now, its naming field and its
// table's name, from the pass that decided it: the page's rows are asked
// once, together, and naming them reads nothing more. A row in the trash
// keeps its entry's name, and so does every row when the names couldn't be
// read.
func TestRowsOnAPageAreNamedAsTheyAreNow(t *testing.T) {
	was := readableRowTitles
	defer func() { readableRowTitles = was }()
	r1, r2 := uuid.NewString(), uuid.NewString()
	calls, named := 0, true
	readableRowTitles = func(_ context.Context, _ accessBusiness.Subject, ids []string) (map[string]dataTableBusiness.RowTitle, bool, error) {
		calls++
		if len(ids) != 2 {
			t.Errorf("asked of %d rows, want the page's two at once", len(ids))
		}
		if !named {
			return map[string]dataTableBusiness.RowTitle{r1: {}, r2: {}}, false, nil
		}
		return map[string]dataTableBusiness.RowTitle{
			r1: {Title: "Acme Corp", TableName: "Vendors"},
			r2: {Title: "A deleted row", TableName: "Vendors", Deleted: true},
		}, true, nil
	}
	page := func() []*openSearchStruct.GlobalSearchOpenSearchResp {
		hits := []*openSearchStruct.GlobalSearchOpenSearchResp{rowHit("t", strings.ToUpper(r1)), rowHit("t", r2), tableHit("t")}
		rows := &pageRows{}
		hits = keepReadableRowHits(context.Background(), sample.Who, hits, rows)
		nameTableRows(hits, rows)
		return hits
	}
	hits := page()
	if calls != 1 {
		t.Errorf("the page's rows were asked %d times, want once", calls)
	}
	if len(hits) != 3 {
		t.Fatalf("kept %d hits, want both rows and the table", len(hits))
	}
	if hits[0].Row.Title != "Acme Corp" || hits[0].Row.TableName != "Vendors" {
		t.Errorf("row named %q in %q, want Acme Corp in Vendors", hits[0].Row.Title, hits[0].Row.TableName)
	}
	if hits[1].Row.Title != "as indexed" || hits[1].Row.TableName != "" {
		t.Errorf("a row in the trash was renamed %q", hits[1].Row.Title)
	}

	named = false
	hits = page()
	if hits[0].Row.Title != "as indexed" || hits[1].Row.Title != "as indexed" {
		t.Errorf("rows whose names couldn't be read show %q and %q", hits[0].Row.Title, hits[1].Row.Title)
	}
	nameTableRows(hits, nil) // a page no rows check ran on names nothing
}

// A table's hit and a row's count as tables and rows, and their repairs name
// the table, and the row with its table.
func TestTableAndRowHitsAreTheirKinds(t *testing.T) {
	if k := kindOfHit(tableHit("t")); k != KindTable {
		t.Errorf("a table's hit is %q", k)
	}
	if k := kindOfHit(rowHit("t", "r")); k != KindRow {
		t.Errorf("a row's hit is %q", k)
	}
	if got := rowOfHit(rowHit("T", "R")); got != "t:r" {
		t.Errorf("a row's repair names %q, want t:r", got)
	}
	if tableOfHit(rowHit("t", "r")) != "" || rowOfHit(tableHit("t")) != "" {
		t.Errorf("a hit named a kind it isn't")
	}
}
