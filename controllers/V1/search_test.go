package controllers

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	appBusiness "github.com/akashc777/OneCamp/business/App"
	globalSearchBusiness "github.com/akashc777/OneCamp/business/GlobalSearch"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
)

// searched answers V1 /search for q as app (nil: a member's token) when the
// token owner's search answers owners, and the page it answered with.
func searched(t *testing.T, app *appBusiness.Identity, owners globalSearchBusiness.GlobalSearchPagination, q string) (page map[string]json.RawMessage, raw string) {
	t.Helper()
	prevApp, prevSearch := appOf, searchWorkspace
	t.Cleanup(func() { appOf, searchWorkspace = prevApp, prevSearch })
	appOf = func(*http.Request) *appBusiness.Identity { return app }
	searchWorkspace = func(context.Context, accessBusiness.Subject, string, []*dgraphStruct.DgraphChannel, []*dgraphStruct.DgraphProject, []*dgraphStruct.DgraphTeam, string) (globalSearchBusiness.GlobalSearchPagination, error) {
		return owners, nil
	}
	rec := httptest.NewRecorder()
	SearchV1(rec, httptest.NewRequest(http.MethodGet, "/v1/search?q="+q, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("searching %q: %d %s", q, rec.Code, rec.Body)
	}
	var out struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("the answer: %v %s", err, rec.Body)
	}
	raw = out.Data[structuredKey]
	if err := json.Unmarshal([]byte(raw), &page); err != nil {
		t.Fatalf("the page: %v %s", err, raw)
	}
	return page, raw
}

// ownersPage is what the token owner's search finds for "deploys": a message
// in #deploys, a message in #deploys-payroll and that channel, a table shown
// to the workspace and one of its rows, counted over all they reach, with
// more after it.
func ownersPage() globalSearchBusiness.GlobalSearchPagination {
	return globalSearchBusiness.GlobalSearchPagination{
		Page: []*openSearchStruct.GlobalSearchOpenSearchResp{
			{Type: openSearchStruct.POST_TYPE, Post: &openSearchStruct.OpenSearchPost{Uuid: "p1", PostChannelUuid: "deploys"}},
			{Type: openSearchStruct.POST_TYPE, Post: &openSearchStruct.OpenSearchPost{Uuid: "p2", PostChannelUuid: "payroll"}},
			{Type: openSearchStruct.CHANNEL_TYPE, Channel: &openSearchStruct.OpenSearchChannel{Uuid: "payroll", ChannelName: "deploys-payroll"}},
			{Type: openSearchStruct.TABLE_TYPE, Table: &openSearchStruct.OpenSearchTable{Uuid: "t1", Name: "Deploys", TablePublic: true}},
			{Type: openSearchStruct.TABLE_ROW_TYPE, Row: &openSearchStruct.OpenSearchTableRow{Uuid: "r1", TableUuid: "t1", Title: "Deploys week", TablePublic: true}},
		},
		HasMore: true, Next: "the-owners-cursor",
		Totals: map[string]int{"message": 40, "channel": 1, "table": 1, "row": 3},
		Total:  45,
	}
}

// An app added to #deploys that searches a word also found in a channel it
// wasn't added to is answered with its own hit and counted by it alone: not
// the owner's counts of messages, channels, tables and rows it can't see,
// nor that the owner's search goes on.
func TestAnAppsSearchCountsOnlyWhatItCanSee(t *testing.T) {
	app := &appBusiness.Identity{Name: "Deploy bot", Audience: appBusiness.Audience{Places: []appBusiness.Place{{Kind: "channel", ID: "deploys"}}}}
	page, raw := searched(t, app, ownersPage(), "deploys")

	var hits []struct {
		Post *struct {
			ID string `json:"post_id"`
		} `json:"post"`
	}
	var totals map[string]int
	var total int
	var more bool
	_ = json.Unmarshal(page["page"], &hits)
	_ = json.Unmarshal(page["totals"], &totals)
	_ = json.Unmarshal(page["total"], &total)
	_ = json.Unmarshal(page["has_more"], &more)
	if len(hits) != 1 || hits[0].Post == nil || hits[0].Post.ID != "p1" {
		t.Errorf("the app's hits: %s, want the message in #deploys alone", page["page"])
	}
	if want := map[string]int{"message": 1}; !reflect.DeepEqual(totals, want) || total != 1 {
		t.Errorf("the app's counts: totals %v, total %d; want %v, 1 (%s)", totals, total, want, raw)
	}
	if _, next := page["next"]; more || next {
		t.Errorf("the app is told the owner's search goes on: %s", raw)
	}
}

// A member's token is answered as the member's own search: every hit and
// count they reach, the page after it, and whether each table is shown to
// the workspace as the table says.
func TestAMembersSearchIsAnsweredAsTheirOwn(t *testing.T) {
	page, raw := searched(t, nil, ownersPage(), "deploys")

	var hits []struct {
		Table *struct {
			Public *bool `json:"table_public"`
		} `json:"table"`
		Row *struct {
			Public *bool `json:"row_table_public"`
		} `json:"row"`
	}
	var totals map[string]int
	var total int
	var more bool
	var next string
	_ = json.Unmarshal(page["page"], &hits)
	_ = json.Unmarshal(page["totals"], &totals)
	_ = json.Unmarshal(page["total"], &total)
	_ = json.Unmarshal(page["has_more"], &more)
	_ = json.Unmarshal(page["next"], &next)
	owners := ownersPage()
	if len(hits) != len(owners.Page) || !reflect.DeepEqual(totals, owners.Totals) || total != owners.Total || !more || next != owners.Next {
		t.Errorf("a member's answer: %s, want the owner's page as it was", raw)
	}
	tables, rows := 0, 0
	for _, h := range hits {
		if h.Table != nil {
			tables++
			if h.Table.Public == nil || !*h.Table.Public {
				t.Errorf("a table shown to the workspace says it isn't: %s", raw)
			}
		}
		if h.Row != nil {
			rows++
			if h.Row.Public == nil || !*h.Row.Public {
				t.Errorf("a row of a table shown to the workspace says it isn't: %s", raw)
			}
		}
	}
	if tables != 1 || rows != 1 {
		t.Errorf("a member's answer holds %d tables and %d rows, want 1 and 1: %s", tables, rows, raw)
	}
}

// Every search a token may run here answers through narrowedSearch, and only
// it cuts a page by hitPlaces: a handler that narrowed a search page by hand
// would keep the token owner's counts, and an app would learn from them how
// much it can't see. A search is the search box's search or any package var
// set from it (a seam such as searchWorkspace), whatever the var is named,
// and a handler is any func here: a declared one, init's, or one held in a
// package var.
func TestEverySearchHereIsCountedByWhatAnAppKeeps(t *testing.T) {
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	namesIn := func(n ast.Node) map[string]bool {
		names := map[string]bool{}
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.Ident:
				names[x.Name] = true
			case *ast.SelectorExpr:
				names[x.Sel.Name] = true
			}
			return true
		})
		return names
	}
	searchNames := map[string]bool{"GetUnifiedGlobalSearch": true, "GetUnifiedGlobalSearchPage": true}
	searchesIn := func(names map[string]bool) bool {
		for n := range names {
			if searchNames[n] {
				return true
			}
		}
		return false
	}
	type unit struct {
		file, name string
		body       ast.Node
	}
	var units []unit
	vars := func(each func(file, name string, value ast.Expr)) {
		for file, f := range files {
			for _, decl := range f.Decls {
				if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
					for _, spec := range gen.Specs {
						vs := spec.(*ast.ValueSpec)
						for i, v := range vs.Values {
							if i < len(vs.Names) {
								each(file, vs.Names[i].Name, v)
							}
						}
					}
				}
			}
		}
	}
	for grew := true; grew; {
		grew = false
		vars(func(_, name string, v ast.Expr) {
			if _, handler := v.(*ast.FuncLit); !handler && !searchNames[name] && searchesIn(namesIn(v)) {
				searchNames[name], grew = true, true
			}
		})
	}
	vars(func(file, name string, v ast.Expr) {
		if lit, ok := v.(*ast.FuncLit); ok {
			units = append(units, unit{file, name, lit.Body})
		}
	})
	for file, f := range files {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				units = append(units, unit{file, fn.Name.Name, fn.Body})
			}
		}
	}
	searches := 0
	for _, u := range units {
		calls := namesIn(u.body)
		if searchesIn(calls) {
			searches++
			if !calls["narrowedSearch"] {
				t.Errorf("%s: %s searches without narrowedSearch, so an app's answer would carry the owner's counts", u.file, u.name)
			}
		}
		if calls["hitPlaces"] && u.name != "narrowedSearch" {
			t.Errorf("%s: %s cuts a search page by hitPlaces itself; cut it with narrowedSearch, which counts what it kept", u.file, u.name)
		}
	}
	if searches == 0 {
		t.Error("found no search here: the check reads nothing")
	}
}
