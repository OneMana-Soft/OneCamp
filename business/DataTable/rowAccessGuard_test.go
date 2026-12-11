package business

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// A search's page decides its rows in one pass (ReadableRowTitles calls
// decideRows itself) where it once asked the Access Resolver's "table_row"
// (Rules.Filter at View: decideRows, then the row page's rule, pagesRuled,
// which never caps a row below Comment). The two must open the same rows to
// the same people: here they are asked of every kind of row (a table shown
// to the workspace or private, at each general level, with a maker or none,
// in the trash or not; a row in the trash or not; a row whose table is gone;
// ids that name no row) by every kind of asker, and must keep the same ones,
// each named from its own table. A rule for rows that one of them gains and
// the other doesn't (Table Access #66, A5, adds rules of its own for rows)
// fails here: put it where both ask it, in decideRows. CODE-REVIEWER-892's
// mutants: a member of a table shown at "view" losing its rows (R1) and a
// table in the trash showing its live rows (R2) both fail here.
//
// The tables here have no edit rules (a rule's owners are read with no seam),
// so pagesRuled caps nothing: it is ruled only when a row is at Edit or more.
func TestASearchPageOpensTheRowsTheResolverOpens(t *testing.T) {
	maker, member, granted, admin := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	w := &rowAccessWorld{
		homes: map[uuid.UUID]model.RowHome{}, tables: map[uuid.UUID]*model.DataTable{},
		fields: map[uuid.UUID][]*model.Field{}, cells: map[uuid.UUID]string{},
	}
	titles := map[string]string{} // each live row's title, by its id as asked
	var ids, viewRows, trashedTableRows []string
	now := time.Now()
	for _, vis := range []string{model.VisibilityWorkspace, model.VisibilityPrivate} {
		for _, general := range []string{model.GeneralView, model.GeneralComment, model.GeneralEdit, ""} {
			for _, tableTrashed := range []bool{false, true} {
				for _, madeBy := range []uuid.UUID{maker, uuid.Nil} {
					tid := uuid.New()
					tb := &model.DataTable{Id: tid, Name: "Table " + strconv.Itoa(len(w.tables)), CreatedBy: madeBy, Visibility: vis, GeneralLevel: general}
					if tableTrashed {
						tb.DeletedAt = &now
					}
					w.tables[tid] = tb
					name := &model.Field{Id: uuid.New(), TableId: tid, Name: "Name", Type: model.FieldText, Primary: true}
					w.fields[tid] = []*model.Field{name}
					for _, rowTrashed := range []bool{false, true} {
						rid := uuid.New()
						asked := rid.String()
						if len(ids)%3 == 0 {
							asked = strings.ToUpper(asked) // a row is kept by its id as asked
						}
						title := "Row " + strconv.Itoa(len(ids))
						w.homes[rid] = model.RowHome{Table: tid, Deleted: rowTrashed}
						w.cells[rid] = `{"` + name.Id.String() + `":"` + title + `"}`
						titles[asked] = title
						ids = append(ids, asked)
						switch {
						case tableTrashed && !rowTrashed:
							trashedTableRows = append(trashedTableRows, asked)
						case vis == model.VisibilityWorkspace && general == model.GeneralView && !rowTrashed:
							viewRows = append(viewRows, asked)
						}
					}
				}
			}
		}
	}
	orphan := uuid.New()
	w.homes[orphan] = model.RowHome{Table: uuid.New()}
	ids = append(ids, orphan.String(), "not-a-row", "")
	w.install(t)
	oldGrants := editGrantsAmong
	t.Cleanup(func() { editGrantsAmong = oldGrants })
	// granted holds an edit grant on every table it is asked about.
	editGrantsAmong = func(_ context.Context, users, tables []uuid.UUID) (map[uuid.UUID]map[uuid.UUID]bool, error) {
		out := map[uuid.UUID]map[uuid.UUID]bool{}
		for i, u := range users {
			if u == granted {
				if out[u] == nil {
					out[u] = map[uuid.UUID]bool{}
				}
				out[u][tables[i]] = true
			}
		}
		return out, nil
	}
	res := make([]accessBusiness.Resource, len(ids))
	for i, id := range ids {
		res[i] = accessBusiness.Resource{Kind: tableAccess.KindTableRow, UUID: id}
	}

	askers := map[string]accessBusiness.Subject{
		"the maker":             {UserUUID: maker.String()},
		"a member":              {UserUUID: member.String()},
		"an edit grantee":       {UserUUID: granted.String()},
		"an admin":              {UserUUID: admin.String(), Admin: true},
		"the maker as an admin": {UserUUID: maker.String(), Admin: true},
		"an admin with no id":   {Admin: true},
		"no one":                {},
		"a garbled id":          {UserUUID: "not-a-person"},
		"an agent alone":        {AgentUUID: uuid.NewString()},
	}
	total := 0
	for name, who := range askers {
		filtered, err := accessBusiness.Rules.Filter(context.Background(), who, res, accessBusiness.LevelView)
		if err != nil {
			t.Fatalf("%s: the resolver: %v", name, err)
		}
		want := make([]string, 0, len(filtered))
		for _, r := range filtered {
			want = append(want, r.UUID)
		}
		open, named, err := ReadableRowTitles(context.Background(), who, ids)
		if err != nil || !named {
			t.Fatalf("%s: the one pass: named %v, %v", name, named, err)
		}
		got := make([]string, 0, len(open))
		for id, rt := range open {
			got = append(got, id)
			home := w.homes[uuid.MustParse(id)]
			if rt.Deleted || rt.Title != titles[id] || rt.Table != home.Table || rt.TableName != w.tables[home.Table].Name {
				t.Errorf("%s: row %s is named %+v, want %q in %q", name, id, rt, titles[id], w.tables[home.Table].Name)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if strings.Join(want, " ") != strings.Join(got, " ") {
			t.Errorf("%s: the resolver opens %d rows at view and a search's page %d:\n resolver %v\n page     %v", name, len(want), len(got), want, got)
		}
		for _, id := range trashedTableRows {
			if _, ok := open[id]; ok {
				t.Errorf("%s: a search's page opens %s, a live row of a table in the trash", name, id)
			}
		}
		total += len(got)
	}
	// What the matrix is for: a member of a table shown to the workspace at
	// "view" opens its live rows, and a table in the trash shows its live
	// rows to no one, its maker and an admin included.
	open, _, err := ReadableRowTitles(context.Background(), askers["a member"], ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(viewRows) == 0 || len(trashedTableRows) == 0 || total == 0 {
		t.Fatalf("the matrix lost its view-level rows (%d), its trashed tables' rows (%d) or every open row (%d)", len(viewRows), len(trashedTableRows), total)
	}
	for _, id := range viewRows {
		if _, ok := open[id]; !ok {
			t.Errorf("a member can't open %s, a live row of a table shown to the workspace at view", id)
		}
	}
}
