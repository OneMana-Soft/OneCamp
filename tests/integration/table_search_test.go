//go:build integration
// +build integration

package integration_test

// Tables and their rows in global search (notion-db-13), against a real
// OpenSearch mapped as the server maps it, Postgres 12 and Dgraph, through
// the tables' own write paths, the row ledger's observer and the outbox. The
// people are the references' world (work_graph_refs_test.go): olu (an
// admin), mia and out, in one workspace.
//
//   - mia's "Vendors" is shown to the workspace; its row "Acme Corp" says
//     Pune. Her "Salaries" is private; its row "Raise for Kim" says Quokka.
//
// Whoever may open a table (its creator, an admin, everyone while it is shown
// to the workspace) finds it and its rows, by name and by a cell's words,
// named live with the table's name, and no hit carries a row's cells; each
// hit says whether its table is shown to the workspace, in the app's answer
// and V1 /search's. Anyone else finds nothing and counts nothing, a hit a
// page, and among rows they may open and more they may not, counts only what
// they may open. A row's and a table's
// trash take them out of search and their restore brings them back; hiding a
// table takes its rows from the members it no longer shows them to; a purge
// forgets every entry; the pass writes back what the index lost, never what
// is in the trash; and a pass racing a table's restore leaves no row marked.
//
// Run: integ_rel.sh <wt> <log> '^TestTablesAndRowsInGlobalSearch$'

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	globalSearchBusiness "github.com/akashc777/OneCamp/business/GlobalSearch"
	globalSearchController "github.com/akashc777/OneCamp/controllers/GlobalSearch"
	v1Controller "github.com/akashc777/OneCamp/controllers/V1"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/akashc777/OneCamp/tests/searchprobe"
)

func TestTablesAndRowsInGlobalSearch(t *testing.T) {
	w := newRefsWorld(t)
	search := integration.SetupOpenSearch(t)
	// Every index, mapped as the server maps them at boot.
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("create the indices: %v", err)
	}
	ctx := context.Background()
	user := func(name string) *userModels.UserInfo {
		u := w.as(name).Value(helpers.UserInfoContextKey).(userModels.UserInfo)
		return &u
	}
	actor := func(name string) dataTableBusiness.Actor {
		return dataTableBusiness.Actor{UserID: w.people[name], IsAdmin: name == "olu"}
	}
	// settle waits for the writes' background work and the outbox, then has
	// both indices show what was written.
	settle := func(t *testing.T) {
		t.Helper()
		helpers.SettleBackground(30 * time.Second)
		w.settleOutbox()
		if err := opensearchInit.RefreshIndices(ctx, openSearchStruct.TABLE_INDEX, openSearchStruct.TABLE_ROW_INDEX); err != nil {
			t.Fatal(err)
		}
	}
	// addRow adds mia a row to tb, titled title (its first field) and saying
	// city in its City column, and returns it.
	addRow := func(tb *dataTableModel.DataTable, title, city string) uuid.UUID {
		t.Helper()
		fields, err := dataTableModel.ListFields(ctx, tb.Id)
		if err != nil || len(fields) == 0 {
			t.Fatalf("%s's fields: %v %v", tb.Name, fields, err)
		}
		values := map[string]interface{}{fields[0].Id.String(): title}
		for _, f := range fields[1:] {
			if f.Name == "City" {
				values[f.Id.String()] = city
			}
		}
		if len(values) != 2 {
			t.Fatalf("%s has no City column", tb.Name)
		}
		row, err := dataTableBusiness.CreateRow(w.as("mia"), tb.Id, dataTableBusiness.RowInput{Values: values}, actor("mia"))
		if err != nil {
			t.Fatal(err)
		}
		return row.Id
	}
	// table makes a table of mia's with a City column and one row, and
	// returns it and the row.
	table := func(name, visibility, title, city string) (*dataTableModel.DataTable, uuid.UUID) {
		t.Helper()
		tb, err := dataTableBusiness.CreateTable(w.as("mia"), dataTableBusiness.TableInput{Name: name, Visibility: visibility}, actor("mia"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dataTableBusiness.CreateField(w.as("mia"), tb.Id, dataTableBusiness.FieldInput{Name: "City", Type: "text"}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		return tb, addRow(tb, title, city)
	}
	vendors, acme := table("Vendors", "workspace", "Acme Corp", "Pune")
	salaries, raise := table("Salaries", "private", "Raise for Kim", "Quokka")
	settle(t)

	type found struct {
		tables map[string]*openSearchStruct.OpenSearchTable
		rows   map[string]*openSearchStruct.OpenSearchTableRow
	}
	// finds is the tables and rows a search for text finds as who ("tok" is
	// mia through an API token); every count is what the page shows.
	finds := func(t *testing.T, who, text string) found {
		t.Helper()
		u := user(who)
		subject := accessBusiness.SubjectOf(u)
		if who == "tok" {
			subject = accessBusiness.TokenSubjectOf(u, "")
		}
		p, err := globalSearchBusiness.GetUnifiedGlobalSearch(w.as(who), subject, u.UserPostgresInfo.EmailID, nil, nil, nil, text)
		if err != nil {
			t.Fatalf("%s searching %q: %v", who, text, err)
		}
		countsOnlyWhatShows(t, who+" searching "+text, p)
		out := found{tables: map[string]*openSearchStruct.OpenSearchTable{}, rows: map[string]*openSearchStruct.OpenSearchTableRow{}}
		for _, h := range p.Page {
			if h.Table != nil {
				out.tables[h.Table.Uuid] = h.Table
			}
			if h.Row != nil {
				out.rows[h.Row.Uuid] = h.Row
				if h.Row.Text != "" {
					raw, _ := json.Marshal(h)
					t.Errorf("%s searching %q: a row's hit carries its cells: %s", who, text, raw)
				}
			}
		}
		if p.Totals[globalSearchBusiness.KindTable] != len(out.tables) || p.Totals[globalSearchBusiness.KindRow] != len(out.rows) {
			t.Errorf("%s searching %q: counted %d tables and %d rows, shown %d and %d", who, text,
				p.Totals[globalSearchBusiness.KindTable], p.Totals[globalSearchBusiness.KindRow], len(out.tables), len(out.rows))
		}
		return out
	}
	// countsRows checks that who counts rows rows and no table for text, a
	// hit a page, so a leak in the query's reach can't hide behind a page
	// whose every hit the read check drops and takes off the counts. Narrowed
	// to tables, the page has none and the counts are still every kind's.
	countsRows := func(t *testing.T, who, text string, rows int) {
		t.Helper()
		u := user(who)
		reach := globalSearchBusiness.ReachOf(accessBusiness.SubjectOf(u), u.UserPostgresInfo.EmailID, nil, nil, nil)
		for name, kinds := range map[string][]string{"every kind": nil, "tables": {globalSearchBusiness.KindTable}, "rows": {globalSearchBusiness.KindRow}} {
			got := searchprobe.SearchAs(t, w.as(who), reach, text, globalSearchBusiness.Page{Size: 1, Kinds: kinds})
			total := rows
			if name == "tables" {
				total = 0
			}
			if got.Total != total || got.Totals[globalSearchBusiness.KindTable] != 0 || got.Totals[globalSearchBusiness.KindRow] != rows || got.HasMore {
				t.Errorf("%s, %s searching %q: total %d, tables %d, rows %d, more %v; want total %d, %d rows, no more", name, who, text, got.Total,
					got.Totals[globalSearchBusiness.KindTable], got.Totals[globalSearchBusiness.KindRow], got.HasMore, total, rows)
			}
		}
	}
	countsNothing := func(t *testing.T, who, text string) {
		t.Helper()
		countsRows(t, who, text, 0)
	}
	// answers is what the app's search box and V1 /search answer who with
	// for text, by the answer's name: each hit's table or row, and whether it
	// says its table is shown to the workspace (nil when it doesn't say).
	type said struct {
		Page []struct {
			Table *struct {
				Uuid   string `json:"table_uuid"`
				Public *bool  `json:"table_public"`
			} `json:"table"`
			Row *struct {
				Uuid   string `json:"row_uuid"`
				Public *bool  `json:"row_table_public"`
			} `json:"row"`
		} `json:"page"`
	}
	answers := func(t *testing.T, who, text string) map[string]said {
		t.Helper()
		ask := func(h http.HandlerFunc, body map[string]string) []byte {
			t.Helper()
			raw, _ := json.Marshal(body)
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(w.as(who)))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s searching %q: %d %s", who, text, rec.Code, rec.Body.String())
			}
			return rec.Body.Bytes()
		}
		var app struct {
			Data said `json:"data"`
		}
		if err := json.Unmarshal(ask(globalSearchController.GetUnifiedGlobalSearch, map[string]string{"global_search_text": text}), &app); err != nil {
			t.Fatalf("the app's answer for %q: %v", text, err)
		}
		var v1 struct {
			Data map[string]string `json:"data"`
		}
		var api said
		if err := json.Unmarshal(ask(v1Controller.SearchV1, map[string]string{"query": text}), &v1); err != nil {
			t.Fatalf("V1 /search's answer for %q: %v", text, err)
		}
		if err := json.Unmarshal([]byte(v1.Data["structured_json"]), &api); err != nil {
			t.Fatalf("V1 /search's page for %q: %v", text, err)
		}
		return map[string]said{"the app": app.Data, "V1 /search": api}
	}
	hasRow := func(f found, id uuid.UUID) bool { return f.rows[id.String()] != nil }
	hasTable := func(f found, tb *dataTableModel.DataTable) bool { return f.tables[tb.Id.String()] != nil }

	t.Run("everyone the workspace table is shown to finds it and its row, named with the table", func(t *testing.T) {
		for _, who := range []string{"mia", "olu", "out", "tok"} {
			got := finds(t, who, "Pune")
			r := got.rows[acme.String()]
			if r == nil || r.Title != "Acme Corp" || r.TableName != "Vendors" || r.TableUuid != vendors.Id.String() {
				t.Errorf("%s searching Pune: the row is %+v", who, r)
			}
			if !hasTable(finds(t, who, "Vendors"), vendors) {
				t.Errorf("%s can't find the Vendors table by its name", who)
			}
		}
	})

	t.Run("the private table and its row are its creator's and an admin's, and nobody else's, counts included", func(t *testing.T) {
		for _, who := range []string{"mia", "olu"} {
			if !hasRow(finds(t, who, "Quokka"), raise) || !hasTable(finds(t, who, "Salaries"), salaries) {
				t.Errorf("%s can't find the private table or its row", who)
			}
		}
		for _, text := range []string{"Quokka", "Salaries", "Raise for Kim"} {
			if got := finds(t, "out", text); len(got.rows)+len(got.tables) != 0 {
				t.Errorf("out searching %q found %+v", text, got)
			}
			countsNothing(t, "out", text)
		}
	})

	t.Run("a table's hit and its rows' say whether it is shown to the workspace, in the app's answer and V1 /search's", func(t *testing.T) {
		for _, c := range []struct {
			text, table, row string
			public           bool
		}{
			{"Vendors", vendors.Id.String(), "", true}, {"Pune", "", acme.String(), true},
			{"Salaries", salaries.Id.String(), "", false}, {"Quokka", "", raise.String(), false},
		} {
			for shape, got := range answers(t, "mia", c.text) {
				found, says := false, "nothing"
				for _, h := range got.Page {
					var public *bool
					switch {
					case c.table != "" && h.Table != nil && h.Table.Uuid == c.table:
						found, public = true, h.Table.Public
					case c.row != "" && h.Row != nil && h.Row.Uuid == c.row:
						found, public = true, h.Row.Public
					default:
						continue
					}
					if public != nil {
						says = map[bool]string{true: "shown", false: "not shown"}[*public]
					}
				}
				if want := map[bool]string{true: "shown", false: "not shown"}[c.public]; !found || says != want {
					t.Errorf("%s, mia searching %q: found %v, the hit says %s, want %s", shape, c.text, found, says, want)
				}
			}
		}
	})

	t.Run("an outsider counts only the rows they may open, among more they may not", func(t *testing.T) {
		// Two rows of the private table and one of the workspace's say
		// Wombat: counted outside the reach they are three, and a page of one
		// drops at most one of them.
		addRow(salaries, "Bonus for Ada", "Wombat")
		addRow(salaries, "Bonus for Lee", "Wombat")
		bolt := addRow(vendors, "Bolt Supplies", "Wombat")
		settle(t)
		if got := finds(t, "mia", "Wombat"); len(got.rows) != 3 {
			t.Fatalf("mia finds %d of the three Wombat rows: %+v", len(got.rows), got.rows)
		}
		if got := finds(t, "out", "Wombat"); len(got.rows) != 1 || !hasRow(got, bolt) {
			t.Errorf("out searching Wombat found %+v", got.rows)
		}
		countsRows(t, "out", "Wombat", 1)
	})

	t.Run("a row's trash takes it out of search and its restore brings it back", func(t *testing.T) {
		if _, err := dataTableBusiness.DeleteRow(w.as("mia"), vendors.Id, acme, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		for _, who := range []string{"mia", "olu", "out"} {
			if hasRow(finds(t, who, "Pune"), acme) {
				t.Errorf("%s still finds the trashed row", who)
			}
		}
		if _, err := dataTableBusiness.RestoreFromTrash(w.as("mia"), vendors.Id, dataTableBusiness.RestoreInput{Rows: []uuid.UUID{acme}}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if !hasRow(finds(t, "out", "Pune"), acme) {
			t.Errorf("out can't find the restored row")
		}
	})

	t.Run("a table's trash takes it and its rows out of search and its restore brings them back", func(t *testing.T) {
		if err := dataTableBusiness.DeleteTables(w.as("mia"), []uuid.UUID{vendors.Id}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		for _, who := range []string{"mia", "olu", "out"} {
			if got := finds(t, who, "Pune"); hasRow(got, acme) {
				t.Errorf("%s still finds the trashed table's row", who)
			}
			if hasTable(finds(t, who, "Vendors"), vendors) {
				t.Errorf("%s still finds the trashed table", who)
			}
		}
		countsNothing(t, "out", "Pune")
		if _, err := dataTableBusiness.RestoreTable(w.as("mia"), vendors.Id, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if got := finds(t, "out", "Pune"); !hasRow(got, acme) {
			t.Errorf("out can't find the restored table's row")
		}
	})

	t.Run("hiding the table takes it and its rows from the members it no longer shows them to", func(t *testing.T) {
		private, workspace := "private", "workspace"
		if _, _, err := dataTableBusiness.UpdateTable(w.as("mia"), vendors.Id, dataTableBusiness.TablePatch{Visibility: &private}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if got := finds(t, "out", "Pune"); len(got.rows) != 0 {
			t.Errorf("out still finds the hidden table's row: %+v", got.rows)
		}
		countsNothing(t, "out", "Pune")
		countsNothing(t, "out", "Vendors")
		if !hasRow(finds(t, "mia", "Pune"), acme) || !hasRow(finds(t, "olu", "Pune"), acme) {
			t.Errorf("its creator or an admin lost the hidden table's row")
		}
		if _, _, err := dataTableBusiness.UpdateTable(w.as("mia"), vendors.Id, dataTableBusiness.TablePatch{Visibility: &workspace}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if !hasRow(finds(t, "out", "Pune"), acme) {
			t.Errorf("shown again, out can't find the row")
		}
	})

	t.Run("the pass writes back what the index lost, and never what is in the trash", func(t *testing.T) {
		gone, err := dataTableBusiness.CreateRow(w.as("mia"), vendors.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{}}, actor("mia"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dataTableBusiness.DeleteRow(w.as("mia"), vendors.Id, gone.Id, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		for _, doc := range []struct{ index, id string }{
			{openSearchStruct.TABLE_ROW_INDEX, acme.String()}, {openSearchStruct.TABLE_INDEX, vendors.Id.String()},
			{openSearchStruct.TABLE_ROW_INDEX, raise.String()},
		} {
			if err := opensearchInit.DeleteDocument(ctx, doc.index, doc.id); err != nil {
				t.Fatal(err)
			}
		}
		settle(t)
		if hasRow(finds(t, "olu", "Pune"), acme) || hasTable(finds(t, "olu", "Vendors"), vendors) {
			t.Fatalf("the lost entries are still found")
		}
		if err := dataTableBusiness.WriteEveryTableSearchEntry(ctx); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if !hasRow(finds(t, "out", "Pune"), acme) || !hasTable(finds(t, "out", "Vendors"), vendors) || !hasRow(finds(t, "mia", "Quokka"), raise) {
			t.Errorf("after the pass, a lost entry is still missing")
		}
		if got := finds(t, "out", "Quokka"); len(got.rows) != 0 {
			t.Errorf("the pass showed out the private row: %+v", got.rows)
		}
		if n := entriesOf(t, search.URL, openSearchStruct.TABLE_ROW_INDEX, gone.Id.String()); n != 0 {
			t.Errorf("the pass wrote the trashed row's entry back")
		}
	})

	t.Run("a pass racing a table's restore leaves none of its rows out of search", func(t *testing.T) {
		if err := dataTableBusiness.DeleteTables(w.as("mia"), []uuid.UUID{vendors.Id}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := dataTableBusiness.WriteEveryTableSearchEntry(ctx); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := dataTableBusiness.RestoreTable(w.as("mia"), vendors.Id, actor("mia")); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		settle(t)
		if !hasRow(finds(t, "out", "Pune"), acme) || !hasTable(finds(t, "out", "Vendors"), vendors) {
			t.Errorf("after a pass beside the restore, the restored table or its row is missing")
		}
	})

	t.Run("a purge forgets the table's every entry", func(t *testing.T) {
		if err := dataTableBusiness.DeleteTables(w.as("mia"), []uuid.UUID{salaries.Id}, actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if err := dataTableBusiness.PurgeTable(w.as("mia"), salaries.Id, accessBusiness.SubjectOf(user("mia")), actor("mia")); err != nil {
			t.Fatal(err)
		}
		settle(t)
		if n := entriesOf(t, search.URL, openSearchStruct.TABLE_ROW_INDEX, raise.String()) + entriesOf(t, search.URL, openSearchStruct.TABLE_INDEX, salaries.Id.String()); n != 0 {
			t.Errorf("%d entries of the purged table are left", n)
		}
		if got := finds(t, "olu", "Quokka"); len(got.rows) != 0 {
			t.Errorf("an admin still finds the purged table's row")
		}
	})
}

// entriesOf is how many entries of index carry id (0 or 1), marked or not.
func entriesOf(t *testing.T, url, index, id string) int {
	t.Helper()
	res, err := http.Get(url + "/" + index + "/_doc/" + id)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var got struct {
		Found bool `json:"found"`
	}
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil {
		t.Fatalf("read %s/%s: %v", index, id, err)
	}
	if got.Found {
		return 1
	}
	return 0
}
