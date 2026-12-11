package business

import (
	"context"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/akashc777/OneCamp/helpers"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
)

// Tables and their rows in search (business/DataTable searchEntries.go): who
// finds an entry is written on it (sources.go), and each page is checked here
// against the Access Resolver as the table view decides, "table" for a table
// and "table_row" for a row (a row is its table's, and nobody's in the
// trash), so an entry that is behind never shows a table or a row to someone
// who may not open it. Each row a page keeps is named as it is now: its
// table's naming field, and its table's name, from the same read of the rows
// and their tables that decided them (dataTableBusiness.ReadableRowTitles).

// tableOfHit is the table a hit is; "" for anything else.
func tableOfHit(h *openSearchStruct.GlobalSearchOpenSearchResp) string {
	if h == nil || h.Table == nil {
		return ""
	}
	return strings.ToLower(h.Table.Uuid)
}

// rowOfHit is the row a hit is, as "table:row" (what its repair names); ""
// for anything else.
func rowOfHit(h *openSearchStruct.GlobalSearchOpenSearchResp) string {
	if h == nil || h.Row == nil || h.Row.Uuid == "" {
		return ""
	}
	return strings.ToLower(h.Row.TableUuid + ":" + h.Row.Uuid)
}

// The seams the tables' checks read through: which tables who may open now
// (the Access Resolver, at view), and which rows, each named as it is now,
// in one pass over the rows and their tables.
var (
	readableTableThings = func(ctx context.Context, who accessBusiness.Subject, kind string, ids []string) (map[string]bool, error) {
		res := make([]accessBusiness.Resource, len(ids))
		for i, id := range ids {
			res[i] = accessBusiness.Resource{Kind: kind, UUID: id}
		}
		open, err := accessBusiness.Rules.Filter(ctx, who, res, accessBusiness.LevelView)
		if err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(open))
		for _, r := range open {
			out[strings.ToLower(r.UUID)] = true
		}
		return out, nil
	}
	readableRowTitles = dataTableBusiness.ReadableRowTitles
)

// tableReach is who finds a table's entries, by the fields that say it on
// them: everyone in the workspace while it is shown to the workspace, and
// its creator; an admin finds every table, as the tables list shows them.
func tableReach(public, createdBy string) func(r Reach) map[string]any {
	return func(r Reach) map[string]any {
		if r.Who.Admin {
			// Every table: a clause that matches all, since sourceQuery
			// puts whatever reach gives in the filter (a nil there is a
			// null clause, which matches nothing).
			return map[string]any{"match_all": map[string]any{}}
		}
		return anyOf(term(public, true), term(createdBy, r.UserUUID))
	}
}

// idsOfHits are the ids of hits that of names (a "table:row" as its row),
// each once in the page's order, and the id of each hit ("" for none).
func idsOfHits(hits []*openSearchStruct.GlobalSearchOpenSearchResp, of func(*openSearchStruct.GlobalSearchOpenSearchResp) string) (ids []string, idOf func(*openSearchStruct.GlobalSearchOpenSearchResp) string) {
	idOf = func(h *openSearchStruct.GlobalSearchOpenSearchResp) string {
		id := of(h)
		if i := strings.IndexByte(id, ':'); i >= 0 {
			id = id[i+1:]
		}
		return id
	}
	seen := map[string]bool{}
	for _, h := range hits {
		if id := idOf(h); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, idOf
}

// keepOpen is hits less those idOf names that open doesn't keep. Pure.
func keepOpen(hits []*openSearchStruct.GlobalSearchOpenSearchResp, idOf func(*openSearchStruct.GlobalSearchOpenSearchResp) string, open func(id string) bool) []*openSearchStruct.GlobalSearchOpenSearchResp {
	kept := make([]*openSearchStruct.GlobalSearchOpenSearchResp, 0, len(hits))
	for _, h := range hits {
		if id := idOf(h); id != "" && !open(id) {
			continue
		}
		kept = append(kept, h)
	}
	return kept
}

// keepReadableTableHits returns hits without the tables who can't open now:
// in the trash, gone, or private to someone else. A check that fails leaves
// every table out. Hits on anything else are kept as they are.
func keepReadableTableHits(ctx context.Context, who accessBusiness.Subject, hits []*openSearchStruct.GlobalSearchOpenSearchResp) []*openSearchStruct.GlobalSearchOpenSearchResp {
	ids, idOf := idsOfHits(hits, tableOfHit)
	if len(ids) == 0 {
		return hits
	}
	readable, err := readableTableThings(ctx, who, tableAccess.KindTable, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "search: could not check %d tables, leaving them out: %v", len(ids), err)
		readable = nil
	}
	return keepOpen(hits, idOf, func(id string) bool { return readable[id] })
}

// pageRows is what a page's rows check found: the title of each row who may
// open, by its id as its hit names it (lower case), and whether the names
// were read. The check fills it; nameTableRows, after every check, reads it.
type pageRows struct {
	titles map[string]dataTableBusiness.RowTitle
	named  bool
}

// keepReadableRowHits returns hits without the rows who can't open now (in
// the trash, gone, or in a table private to someone else) and keeps in rows
// the names of those it kept, as they are now: one pass over the rows and
// their tables decides and names them. A check that fails leaves every row
// out. Hits on anything else are kept as they are.
func keepReadableRowHits(ctx context.Context, who accessBusiness.Subject, hits []*openSearchStruct.GlobalSearchOpenSearchResp, rows *pageRows) []*openSearchStruct.GlobalSearchOpenSearchResp {
	ids, idOf := idsOfHits(hits, rowOfHit)
	if len(ids) == 0 {
		return hits
	}
	open, named, err := readableRowTitles(ctx, who, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "search: could not check %d rows, leaving them out: %v", len(ids), err)
		open = nil
	}
	rows.titles, rows.named = open, named
	return keepOpen(hits, idOf, func(id string) bool { _, ok := open[id]; return ok })
}

// nameTableRows names each row on a page as it is now: its title (its
// table's naming field, as links show it) and its table's name, as the rows
// check read them (keepReadableRowHits); it reads nothing. A page whose
// names couldn't be read keeps the names its entries hold.
func nameTableRows(hits []*openSearchStruct.GlobalSearchOpenSearchResp, rows *pageRows) {
	if rows == nil || !rows.named {
		return
	}
	for _, h := range hits {
		if h == nil || h.Row == nil {
			continue
		}
		if t, ok := rows.titles[strings.ToLower(h.Row.Uuid)]; ok && !t.Deleted {
			h.Row.Title, h.Row.TableName = t.Title, t.TableName
		}
	}
}
