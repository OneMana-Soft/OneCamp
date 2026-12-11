package business

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	globalSearchModels "github.com/akashc777/OneCamp/models/openSearch/GlobalSearch"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// A change set names the rows whose cells it changed, each once; a move or a
// link changes nothing an entry holds; a column's change names the table.
func TestAChangeSetNamesTheRowsItsEntriesChange(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	cs := &rowLedger.ChangeSet{Changes: []rowLedger.Change{
		{Row: a, Field: "f1"}, {Row: b, Field: rowLedger.FieldPosition}, {Row: a, Field: "f2"},
		{Row: b, Field: rowLedger.LinksPrefix + "f3"}, {Row: b, Field: rowLedger.WholeRow},
	}}
	rows, whole := searchRowsOf(cs)
	if whole || len(rows) != 2 || rows[0] != a.String() || rows[1] != b.String() {
		t.Errorf("named %v (whole %v), want %s then %s", rows, whole, a, b)
	}
	if rows, _ := searchRowsOf(&rowLedger.ChangeSet{Changes: []rowLedger.Change{{Row: a, Field: rowLedger.FieldPosition}}}); len(rows) != 0 {
		t.Errorf("a move named %v", rows)
	}
	if _, whole := searchRowsOf(&rowLedger.ChangeSet{Changes: []rowLedger.Change{{Row: a, Field: "f"}, {Row: b, Field: rowLedger.FieldColumn}}}); !whole {
		t.Errorf("a column's change didn't name the table")
	}
	col := func(before, after string) rowLedger.Change {
		return rowLedger.Change{Row: b, Field: rowLedger.FieldColumn, Before: json.RawMessage(before), After: json.RawMessage(after)}
	}
	text := `{"name":"Label","type":"text","config":{},"position":1}`
	looks := `{"name":"Sign","type":"text","config":{"wrap":true},"position":1}`
	if rows, whole := searchRowsOf(&rowLedger.ChangeSet{Changes: []rowLedger.Change{col(text, looks)}}); whole || len(rows) != 0 {
		t.Errorf("a rename and a wrap named %v (whole %v), want nothing", rows, whole)
	}
	if _, whole := searchRowsOf(&rowLedger.ChangeSet{Changes: []rowLedger.Change{col(text, `{"name":"Label","type":"number","config":{},"position":1}`)}}); !whole {
		t.Errorf("a retype didn't name the table")
	}
}

// Rows are asked for a page at a time, each event keyed by its table so a
// table's run in order.
func TestRowsAreAskedForAPageAtATimeKeyedByTheirTable(t *testing.T) {
	table := uuid.New()
	rows := make([]string, searchRowPage+1)
	for i := range rows {
		rows[i] = uuid.NewString()
	}
	es := rowSearchEntries(table, rows)
	if len(es) != 2 || len(strings.Split(es[0].Entities["rows"], ",")) != searchRowPage || es[1].Entities["rows"] != rows[searchRowPage] {
		t.Fatalf("asked %d events, want a page of %d and one of 1", len(es), searchRowPage)
	}
	for _, e := range es {
		if e.Key != "table:"+table.String() || e.Entities["table"] != table.String() || e.Topic != tableSearchTopic {
			t.Errorf("event %+v isn't keyed by its table", e)
		}
	}
}

func searchFixture() (*model.DataTable, []*model.Field, *model.Row) {
	by := uuid.New()
	t := &model.DataTable{Id: uuid.New(), Name: " Vendors ", Visibility: model.VisibilityWorkspace, CreatedBy: by}
	f := func(kind string) *model.Field { return &model.Field{Id: uuid.New(), Type: kind} }
	fields := []*model.Field{f(model.FieldText), f(model.FieldNumber), f(model.FieldMultiSelect), f(model.FieldPerson), f(model.FieldLongText), f(model.FieldAttachment)}
	gone := time.Now()
	fields = append(fields, &model.Field{Id: uuid.New(), Type: model.FieldText, DeletedAt: &gone})
	values, _ := json.Marshal(map[string]any{
		fields[0].Id.String(): "Acme Corp",
		fields[1].Id.String(): 1250.5,
		fields[2].Id.String(): []any{"Hardware", "Net 30"},
		fields[3].Id.String(): []any{map[string]any{"id": "u-secret", "name": "Somebody"}},
		fields[4].Id.String(): "Ships from Pune",
		fields[5].Id.String(): []any{map[string]any{"id": "file-1", "name": "contract.pdf"}},
		fields[6].Id.String(): "a deleted column's words",
	})
	r := &model.Row{Id: uuid.New(), TableId: t.Id, Values: string(values), CreatedBy: &by, CreatedAt: time.Unix(100, 0), UpdatedAt: time.Unix(200, 0)}
	return t, fields, r
}

// A row's entry is its name, its own written and chosen cells as text (no
// person, file or deleted column), and who finds it: its table's.
func TestARowsEntryIsItsNameItsWordsAndItsTablesReach(t *testing.T) {
	table, fields, r := searchFixture()
	e := rowSearchEntryOf(table, fields, r, "Acme Corp")
	if e.Title != "Acme Corp" || e.Uuid != r.Id.String() || e.TableUuid != table.Id.String() {
		t.Errorf("entry %+v doesn't name the row", e)
	}
	if e.Text != "1250.5\nHardware\nNet 30\nShips from Pune" {
		t.Errorf("text %q, want the number, the labels and the long text, without the title", e.Text)
	}
	for _, leak := range []string{"u-secret", "Somebody", "contract.pdf", "deleted column"} {
		if strings.Contains(e.Text, leak) {
			t.Errorf("the entry holds %q", leak)
		}
	}
	if !e.TablePublic || e.TableCreatedBy != table.CreatedBy.String() || e.DeletedAt != nil {
		t.Errorf("reach %v %q deleted %v, want its table's, live", e.TablePublic, e.TableCreatedBy, e.DeletedAt)
	}
	if e.CreatedAt != 100 || e.UpdatedAt != 200 {
		t.Errorf("dates %d %d", e.CreatedAt, e.UpdatedAt)
	}
	if e := rowSearchEntryOf(table, fields, r, clipLabel("")); e.Title != "" {
		t.Errorf("an unnamed row's entry is titled %q", e.Title)
	}

	table.Visibility = model.VisibilityPrivate
	at := time.Unix(300, 0)
	table.DeletedAt = &at
	e = rowSearchEntryOf(table, fields, r, "Acme Corp")
	if e.TablePublic || e.DeletedAt == nil || *e.DeletedAt != 300 || e.DeletedBy == nil || *e.DeletedBy != trashedByTable {
		t.Errorf("a private table in the trash: public %v, deleted %v by %v", e.TablePublic, e.DeletedAt, e.DeletedBy)
	}
}

// A row's text stops at searchTextMax characters.
func TestARowsTextIsCapped(t *testing.T) {
	table, fields, r := searchFixture()
	values, _ := json.Marshal(map[string]any{fields[4].Id.String(): strings.Repeat("é", searchTextMax+50)})
	r.Values = string(values)
	if got := []rune(rowSearchEntryOf(table, fields, r, "").Text); len(got) != searchTextMax {
		t.Errorf("text is %d characters, want %d", len(got), searchTextMax)
	}
}

type searchWrites struct {
	bulk                   []string
	marked, cleared        []string
	reach                  [][]string
	forgot                 []string
	enqueued               []outboxBusiness.Entry
	tables                 map[uuid.UUID]*model.DataTable
	rows                   map[uuid.UUID]*model.Row
	fields                 []*model.Field
	tableReads             int
	fieldReads, pagesAsked int
}

// stubSearch has the entries' reads and writes go to w.
func stubSearch(t *testing.T, w *searchWrites) {
	t.Helper()
	wasConn, wasWrite, wasMark, wasClear, wasReach, wasForget := tableSearchConnected, writeTableSearch, markTableTrashed, clearTableTrashed, syncTableReach, forgetTableEntries
	wasTables, wasRows, wasAfter, wasFields, wasEnqueue, wasLive := tablesByIDs, searchRowsByIDs, searchRowsAfter, searchFieldsOf, enqueueTableSearch, liveTableIDsAfter
	t.Cleanup(func() {
		tableSearchConnected, writeTableSearch, markTableTrashed, clearTableTrashed, syncTableReach, forgetTableEntries = wasConn, wasWrite, wasMark, wasClear, wasReach, wasForget
		tablesByIDs, searchRowsByIDs, searchRowsAfter, searchFieldsOf, enqueueTableSearch, liveTableIDsAfter = wasTables, wasRows, wasAfter, wasFields, wasEnqueue, wasLive
	})
	tableSearchConnected = func() bool { return true }
	writeTableSearch = func(_ context.Context, body string) error { w.bulk = append(w.bulk, body); return nil }
	markTableTrashed = func(_ context.Context, f map[string][]string, _ int64, idx []string, by string) error {
		w.marked = append(w.marked, strings.Join(f["table_uuid"], ",")+" "+strings.Join(f[openSearchStruct.TABLE_ROW_TABLE_FIELD], ",")+" "+by+" "+strings.Join(idx, ","))
		return nil
	}
	clearTableTrashed = func(_ context.Context, f map[string][]string, _ []string, by string) error {
		w.cleared = append(w.cleared, strings.Join(f["table_uuid"], ",")+" "+by)
		return nil
	}
	syncTableReach = func(_ context.Context, reach []globalSearchModels.TableReach) error {
		var ids []string
		for _, r := range reach {
			ids = append(ids, r.Table)
		}
		w.reach = append(w.reach, ids)
		return nil
	}
	forgetTableEntries = func(_ context.Context, idx, fields, values []string) (int, error) {
		w.forgot = append(w.forgot, strings.Join(idx, ",")+" "+strings.Join(fields, ",")+" "+strings.Join(values, ","))
		return 0, nil
	}
	tablesByIDs = func(_ context.Context, ids []uuid.UUID) ([]*model.DataTable, error) {
		w.tableReads++
		var out []*model.DataTable
		for _, id := range ids {
			if t := w.tables[id]; t != nil {
				out = append(out, t)
			}
		}
		return out, nil
	}
	searchRowsByIDs = func(_ context.Context, _ uuid.UUID, ids []uuid.UUID) ([]*model.Row, error) {
		var out []*model.Row
		for _, id := range ids {
			if r := w.rows[id]; r != nil && r.DeletedAt == nil {
				out = append(out, r)
			}
		}
		return out, nil
	}
	searchRowsAfter = func(_ context.Context, table, after uuid.UUID, _ int) ([]*model.Row, error) {
		w.pagesAsked++
		if after != uuid.Nil {
			return nil, nil
		}
		var out []*model.Row
		for _, r := range w.rows {
			if r.DeletedAt == nil && (table == uuid.Nil || r.TableId == table) {
				out = append(out, r)
			}
		}
		return out, nil
	}
	searchFieldsOf = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID][]*model.Field, error) {
		w.fieldReads++
		out := map[uuid.UUID][]*model.Field{}
		for _, id := range ids {
			out[id] = w.fields
		}
		return out, nil
	}
	enqueueTableSearch = func(_ context.Context, es ...outboxBusiness.Entry) error {
		w.enqueued = append(w.enqueued, es...)
		return nil
	}
}

// A row that is live has its entry written whole, named by its table's naming
// field; one in the trash, or gone, has its entry deleted; in one bulk write
// after one read of the table and one of its fields.
func TestRowsEntriesAreWrittenAsTheStoreHasThem(t *testing.T) {
	table, fields, r := searchFixture()
	at := time.Now()
	trashed := &model.Row{Id: uuid.New(), TableId: table.Id, Values: "{}", DeletedAt: &at}
	gone := uuid.New()
	w := &searchWrites{tables: map[uuid.UUID]*model.DataTable{table.Id: table}, rows: map[uuid.UUID]*model.Row{r.Id: r, trashed.Id: trashed}, fields: fields}
	stubSearch(t, w)

	if err := writeRowSearchEntries(context.Background(), table.Id, []uuid.UUID{r.Id, trashed.Id, gone, r.Id}); err != nil {
		t.Fatal(err)
	}
	if len(w.bulk) != 1 {
		t.Fatalf("%d bulk writes, want one", len(w.bulk))
	}
	body := w.bulk[0]
	if strings.Count(body, `"index"`) != 1 || !strings.Contains(body, `"_id" : "`+r.Id.String()+`"`) || !strings.Contains(body, `"row_title":"Acme Corp"`) {
		t.Errorf("the live row wasn't written once whole: %s", body)
	}
	for _, id := range []uuid.UUID{trashed.Id, gone} {
		if !strings.Contains(body, `{ "delete" : { "_index" : "table_rows", "_id" : "`+id.String()+`" } }`) {
			t.Errorf("row %s kept its entry", id)
		}
	}
	if w.tableReads != 1 || w.fieldReads != 1 {
		t.Errorf("the table was read %d times and its fields %d, want once each", w.tableReads, w.fieldReads)
	}
}

// A live table has its entry written, the trash's mark cleared, who finds its
// rows written onto them, and each live row's entry; one in the trash has its
// entries marked by it; one that is gone has every entry forgotten.
func TestATablesEntriesFollowTheTable(t *testing.T) {
	table, fields, r := searchFixture()
	w := &searchWrites{tables: map[uuid.UUID]*model.DataTable{table.Id: table}, rows: map[uuid.UUID]*model.Row{r.Id: r}, fields: fields}
	stubSearch(t, w)
	id := table.Id.String()

	if err := writeTableSearchEntries(context.Background(), table.Id); err != nil {
		t.Fatal(err)
	}
	if len(w.cleared) != 1 || w.cleared[0] != id+" table" || len(w.reach) != 1 || strings.Join(w.reach[0], ",") != id || len(w.marked) != 0 {
		t.Errorf("cleared %v reach %v marked %v", w.cleared, w.reach, w.marked)
	}
	if len(w.bulk) != 2 || !strings.Contains(w.bulk[0], `"table_name":"Vendors"`) || !strings.Contains(w.bulk[0], `"_index" : "tables"`) ||
		!strings.Contains(w.bulk[1], `"_id" : "`+r.Id.String()+`"`) {
		t.Errorf("bulk %v, want the table's entry then its row's", w.bulk)
	}

	*w = searchWrites{tables: w.tables, rows: w.rows, fields: fields}
	at := time.Unix(500, 0)
	table.DeletedAt = &at
	if err := writeTableSearchEntries(context.Background(), table.Id); err != nil {
		t.Fatal(err)
	}
	if len(w.marked) != 1 || w.marked[0] != id+" "+id+" table tables,table_rows" || len(w.bulk) != 0 || len(w.cleared) != 0 || w.pagesAsked != 0 {
		t.Errorf("a table in the trash: marked %v, bulk %d, cleared %v, row pages %d", w.marked, len(w.bulk), w.cleared, w.pagesAsked)
	}

	*w = searchWrites{tables: map[uuid.UUID]*model.DataTable{}, fields: fields}
	if err := writeRowSearchEntries(context.Background(), table.Id, []uuid.UUID{r.Id}); err != nil {
		t.Fatal(err)
	}
	if len(w.forgot) != 1 || w.forgot[0] != "tables,table_rows table_uuid,row_table_id "+id || len(w.bulk) != 0 {
		t.Errorf("a table gone: forgot %v, bulk %d", w.forgot, len(w.bulk))
	}
}

// A page of tables is written with one read and one write of each kind for
// them all, never a table at a time: the gone forgotten together, the trashed
// marked together, the live ones' entries in one bulk with one clear and one
// reach.
func TestAPageOfTablesIsWrittenTogether(t *testing.T) {
	a, fields, _ := searchFixture()
	b, _, _ := searchFixture()
	trashed, _, _ := searchFixture()
	at := time.Unix(700, 0)
	trashed.DeletedAt = &at
	gone := uuid.New()
	w := &searchWrites{tables: map[uuid.UUID]*model.DataTable{a.Id: a, b.Id: b, trashed.Id: trashed}, fields: fields}
	stubSearch(t, w)

	live, err := writeTablesSearchEntries(context.Background(), []uuid.UUID{a.Id, gone, b.Id, trashed.Id, a.Id})
	if err != nil {
		t.Fatal(err)
	}
	ab := a.Id.String() + "," + b.Id.String()
	if len(live) != 2 || live[0] != a.Id || live[1] != b.Id {
		t.Errorf("live %v, want a and b", live)
	}
	if w.tableReads != 2 || len(w.bulk) != 1 || strings.Count(w.bulk[0], `"index"`) != 2 || len(w.enqueued) != 0 {
		t.Errorf("%d reads, bulks %v, asked again %v: want one read, one bulk of two entries and one read after it", w.tableReads, w.bulk, w.enqueued)
	}
	if len(w.cleared) != 1 || w.cleared[0] != ab+" table" || len(w.reach) != 1 || strings.Join(w.reach[0], ",") != ab {
		t.Errorf("cleared %v reach %v, want both in one of each", w.cleared, w.reach)
	}
	if len(w.forgot) != 1 || !strings.HasSuffix(w.forgot[0], " "+gone.String()) || len(w.marked) != 1 || !strings.HasPrefix(w.marked[0], trashed.Id.String()+" ") {
		t.Errorf("forgot %v marked %v", w.forgot, w.marked)
	}
}

// The ledger's observer asks for the changed rows' entries, keyed by their
// table, and the table's whole when a column changed; the sink writes what
// an event names.
func TestTheLedgersChangesReachTheSink(t *testing.T) {
	table, fields, r := searchFixture()
	w := &searchWrites{tables: map[uuid.UUID]*model.DataTable{table.Id: table}, rows: map[uuid.UUID]*model.Row{r.Id: r}, fields: fields}
	stubSearch(t, w)

	searchObserved(context.Background(), &rowLedger.ChangeSet{Table: table.Id, Changes: []rowLedger.Change{{Row: r.Id, Field: "f"}}})
	if len(w.enqueued) != 1 || w.enqueued[0].Entities["rows"] != r.Id.String() {
		t.Fatalf("enqueued %+v, want the row", w.enqueued)
	}
	if err := runTableSearchSink(context.Background(), outboxBusiness.Event{Entities: w.enqueued[0].Entities}); err != nil {
		t.Fatal(err)
	}
	if len(w.bulk) != 1 || len(w.reach) != 0 {
		t.Errorf("a row's event wrote %d bulks and %d reaches, want its row alone", len(w.bulk), len(w.reach))
	}

	searchObserved(context.Background(), &rowLedger.ChangeSet{Table: table.Id, Changes: []rowLedger.Change{{Row: uuid.New(), Field: rowLedger.FieldColumn}}})
	if len(w.enqueued) != 2 || w.enqueued[1].Entities["rows"] != "" || w.enqueued[1].Entities["table"] != table.Id.String() {
		t.Fatalf("a column's change enqueued %+v, want the table", w.enqueued[1:])
	}
	if err := runTableSearchSink(context.Background(), outboxBusiness.Event{Entities: w.enqueued[1].Entities}); err != nil {
		t.Fatal(err)
	}
	if len(w.reach) != 1 || w.pagesAsked != 2 {
		t.Errorf("a table's event wrote reach %v and read its rows %d times (a page and the end)", w.reach, w.pagesAsked)
	}

	searchObserved(context.Background(), &rowLedger.ChangeSet{Table: table.Id, Changes: []rowLedger.Change{{Row: r.Id, Field: rowLedger.FieldPosition}}})
	if len(w.enqueued) != 2 {
		t.Errorf("a move asked for entries")
	}
}

// The pass writes every live table's entry a page of tables at a time, then
// every live row's a page of rows at a time across tables: one bulk per page.
func TestThePassWritesEveryLiveTable(t *testing.T) {
	table, fields, r := searchFixture()
	other, _, _ := searchFixture()
	r2 := &model.Row{Id: uuid.New(), TableId: other.Id, Values: r.Values, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	w := &searchWrites{tables: map[uuid.UUID]*model.DataTable{table.Id: table, other.Id: other}, rows: map[uuid.UUID]*model.Row{r.Id: r, r2.Id: r2}, fields: fields}
	stubSearch(t, w)
	pages := 0
	liveTableIDsAfter = func(_ context.Context, after uuid.UUID, n int) ([]uuid.UUID, error) {
		pages++
		if after != uuid.Nil {
			return nil, nil
		}
		return []uuid.UUID{table.Id, other.Id}, nil
	}
	if err := WriteEveryTableSearchEntry(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pages != 2 || len(w.reach) != 1 || len(w.reach[0]) != 2 || len(w.bulk) != 2 {
		t.Fatalf("pages %d reach %v bulk %d, want one page of two tables and one page of their rows", pages, w.reach, len(w.bulk))
	}
	if strings.Count(w.bulk[1], `"_index" : "table_rows"`) != 2 || w.pagesAsked != 2 || w.fieldReads != 1 {
		t.Errorf("rows bulk %q, %d row pages, %d field reads", w.bulk[1], w.pagesAsked, w.fieldReads)
	}
}

// A pass that read a table in the trash and wrote its rows marked while the
// table's restore ran beside it asks for the table's entries again, by the
// table's own event, which runs after the restore's: its rows don't stay
// marked until the next pass. A table nobody changed is asked for again by
// nobody.
func TestAPassThatRacedARestoreAsksForTheTableAgain(t *testing.T) {
	table, fields, r := searchFixture()
	other, _, r2 := searchFixture()
	r2.TableId = other.Id
	at := time.Unix(900, 0)
	trashed := *table
	trashed.DeletedAt = &at
	w := &searchWrites{tables: map[uuid.UUID]*model.DataTable{table.Id: &trashed, other.Id: other}, rows: map[uuid.UUID]*model.Row{r.Id: r, r2.Id: r2}, fields: fields}
	stubSearch(t, w)
	stubbed := tablesByIDs
	tablesByIDs = func(ctx context.Context, ids []uuid.UUID) ([]*model.DataTable, error) {
		got, err := stubbed(ctx, ids)
		// The restore commits once the pass has read the tables.
		w.tables[table.Id] = table
		return got, err
	}

	if err := writeRowsAfter(context.Background(), uuid.Nil); err != nil {
		t.Fatal(err)
	}
	if len(w.bulk) != 1 || !strings.Contains(w.bulk[0], `"deleted_by":"table"`) {
		t.Fatalf("bulk %v, want the rows written as the table was read, marked", w.bulk)
	}
	if len(w.enqueued) != 1 || w.enqueued[0].Entities["table"] != table.Id.String() || w.enqueued[0].Entities["rows"] != "" || w.enqueued[0].Key != "table:"+table.Id.String() {
		t.Errorf("asked again %+v, want the restored table alone, by its own key", w.enqueued)
	}
}
