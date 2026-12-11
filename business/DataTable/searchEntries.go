package business

// Tables and their rows in global search (notion-db-13; tables B16). Each
// table has one entry in the tables index and each of its rows one in the
// table_rows index, written whole from the store; business/GlobalSearch reads
// them (its sources.go says who finds one, readableTables.go checks each page
// against the Access Resolver).
//
// WHO FINDS ONE. A table's, and its rows', are found by whoever may open the
// table today (canView): its creator, an admin, and everyone in the workspace
// while it is shown to the workspace. Each entry carries that (public, created
// by), so a search counts only what its asker may open; a table's change of
// either is written onto its rows' entries by one update-by-query
// (SyncTableReachInOpenSearch). Search then asks the Access Resolver about
// every table and row on a page, so an entry that is behind costs a result,
// and never shows a row to someone who may not open it.
//
// HOW AN ENTRY IS KEPT. Every change set the row ledger writes is heard
// (searchObserved): the rows it changed are named in an outbox event, keyed
// by their table so a table's events run one at a time in order, and the
// outbox's sink writes their entries as the store has them when it runs: a
// repeat writes the same, a late one what is there now, and a row that is
// gone or in the trash loses its entry. A change to a table itself (made,
// renamed, shown or hidden, deleted, restored, purged) names the table: its
// entry is written, and its rows' entries are marked by the existing search
// marks (deleted by "table" while it is in the trash, cleared on restore,
// forgotten when purged). A change to its columns names every row. A pass at
// start and every night writes every live table's and row's entry, so an
// index that is new, emptied or restored without them fills again.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	bulkModel "github.com/akashc777/OneCamp/models/openSearch/Bulk"
	globalSearchModels "github.com/akashc777/OneCamp/models/openSearch/GlobalSearch"
	"github.com/akashc777/OneCamp/models/pgexec"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// The entries' outbox topic, its one sink and its events' kind.
const (
	tableSearchTopic = "tables.search"
	tableSearchSink  = "tables.search"
	kindRowsChanged  = "entries.changed"
	// searchRowPage is how many rows one outbox event names, and one page of
	// a table's rows written at once: one read of each store and one bulk
	// write.
	searchRowPage = 200
	// searchTextMax is how much of a row's cells its entry holds, in
	// characters: a long text is found by what it starts with.
	searchTextMax = 16 << 10
	// trashedByTable is the search mark a table's trash puts on its entry and
	// its rows' (the existing marks: SyncCascadingDeletion and Unarchive).
	trashedByTable = "table"
)

func init() {
	outboxBusiness.Sinks.Register(outboxBusiness.Sink{Topic: tableSearchTopic, Name: tableSearchSink, Run: runTableSearchSink})
	rowLedger.Observers.Register(rowLedger.Observer{Name: "tables.search", Committed: searchObserved})
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: "tables.search", Every: 24 * time.Hour, RunAtStart: true, Run: WriteEveryTableSearchEntry})
}

// The entries' reads and writes, seams for tests: the outbox event asking
// for them, whether there is a search index to write to, the bulk write, the
// marks a table's trash and restore put on its entries, keeping who finds its
// rows in step, forgetting a purged table's, and the store's pages.
var (
	enqueueTableSearch   = outboxBusiness.Enqueue
	tableSearchConnected = func() bool { return opensearchInit.OpenSearchClient != nil }
	writeTableSearch     = bulkModel.BulkIndexChecked
	markTableTrashed     = globalSearchModels.SyncCascadingDeletionInOpenSearchCombined
	clearTableTrashed    = globalSearchModels.SyncCascadingUnarchiveInOpenSearchCombined
	syncTableReach       = globalSearchModels.SyncTableReachInOpenSearch
	forgetTableEntries   = globalSearchModels.ForgetWhere
	liveTableIDsAfter    = model.LiveTableIDsAfter
	searchRowsByIDs      = model.RowsByIDs
	searchRowsAfter      = model.SearchRowsAfter
	searchFieldsOf       = model.FieldsOfTables
)

// tableSearchFields name a table in each index: a table's own entry by its
// id, a row's by its table's.
func tableSearchFields(ids []string) map[string][]string {
	return map[string][]string{"table_uuid": ids, openSearchStruct.TABLE_ROW_TABLE_FIELD: ids}
}

var tableSearchIndices = []string{openSearchStruct.TABLE_INDEX, openSearchStruct.TABLE_ROW_INDEX}

// searchObserved is the ledger's observer: the rows a change set changed have
// their entries written again; a change to a column that can change what an
// entry holds (columnChangesEntries), every row of the table. A move, a link,
// a column's rename or a change to how it looks changes nothing an entry
// holds.
func searchObserved(ctx context.Context, cs *rowLedger.ChangeSet) {
	if cs == nil || cs.Table == uuid.Nil {
		return
	}
	rows, whole := searchRowsOf(cs)
	switch {
	case whole:
		TableSearchChanged(ctx, cs.Table)
	case len(rows) > 0:
		enqueueTableSearchEntries(ctx, rowSearchEntries(cs.Table, rows))
	}
}

// searchRowsOf are the rows whose entries a change set changes, each once in
// its order, or whole when it changed a column in a way an entry shows. Pure.
func searchRowsOf(cs *rowLedger.ChangeSet) (rows []string, whole bool) {
	seen := map[uuid.UUID]bool{}
	for _, c := range cs.Changes {
		switch {
		case c.Field == rowLedger.FieldColumn:
			if columnChangesEntries(c) {
				return nil, true
			}
			continue
		case c.Field == rowLedger.FieldPosition, strings.HasPrefix(c.Field, rowLedger.LinksPrefix):
			continue
		}
		if c.Row != uuid.Nil && !seen[c.Row] {
			seen[c.Row] = true
			rows = append(rows, c.Row.String())
		}
	}
	return rows, false
}

// columnChangesEntries is whether a column's change can change what its
// table's row entries hold (rowSearchEntryOf): a column made, deleted or
// brought back, retyped or moved (the first column that can name rows names
// them, labelField), or the config of a column whose config can name rows (a
// formula, a link, people). A rename, a description, or the config of a
// searched kind (a select's colours, a text's wrap: its cells are read as
// they are) changes no entry. Pure.
func columnChangesEntries(c rowLedger.Change) bool {
	was, now := model.ColumnOf(c.Before), model.ColumnOf(c.After)
	if was == nil || now == nil || was.Type != now.Type || was.Deleted != now.Deleted || was.Position != now.Position {
		return true
	}
	return !searchedKinds[now.Type] && string(was.Config) != string(now.Config)
}

// rowSearchEntries are the outbox events asking for the entries of table's
// rows to be written again, one per searchRowPage of them, keyed by the
// table. Pure.
func rowSearchEntries(table uuid.UUID, rows []string) []outboxBusiness.Entry {
	var es []outboxBusiness.Entry
	for from := 0; from < len(rows); from += searchRowPage {
		page := rows[from:min(from+searchRowPage, len(rows))]
		es = append(es, outboxBusiness.Entry{
			Topic: tableSearchTopic, Kind: kindRowsChanged, Key: "table:" + table.String(),
			Entities: map[string]string{"table": table.String(), "rows": strings.Join(page, ",")},
			Sinks:    []string{tableSearchSink},
		})
	}
	return es
}

// RowSearchChanged has the entries of table's rows written again, as the
// store has them when the outbox's sink runs (a search's repair of an entry
// it found behind). It never fails the caller.
func RowSearchChanged(ctx context.Context, table uuid.UUID, rows ...uuid.UUID) {
	ids := make([]string, 0, len(rows))
	for _, r := range uniqueIDs(rows) {
		ids = append(ids, r.String())
	}
	enqueueTableSearchEntries(ctx, rowSearchEntries(table, ids))
}

// TableSearchChanged has the entries of tables written again, each with its
// rows': once its change has committed when ctx carries a transaction. It
// never fails the caller: an entry it couldn't ask for is tonight's pass's.
func TableSearchChanged(ctx context.Context, tables ...uuid.UUID) {
	var es []outboxBusiness.Entry
	for _, t := range uniqueIDs(tables) {
		es = append(es, outboxBusiness.Entry{
			Topic: tableSearchTopic, Kind: kindRowsChanged, Key: "table:" + t.String(),
			Entities: map[string]string{"table": t.String()},
			Sinks:    []string{tableSearchSink},
		})
	}
	enqueueTableSearchEntries(ctx, es)
}

// enqueueTableSearchEntries asks for es in one write, once the transaction
// ctx carries has committed (at once without one).
func enqueueTableSearchEntries(ctx context.Context, es []outboxBusiness.Entry) {
	if len(es) == 0 {
		return
	}
	pgexec.AfterCommit(ctx, func(ctx context.Context) {
		if err := enqueueTableSearch(ctx, es...); err != nil {
			helpers.LogErrorWithContext(ctx, "business/DataTable: %d search writes weren't asked for, so tonight's pass writes them: %v", len(es), err)
		}
	})
}

// runTableSearchSink is the outbox's sink: the entries its event names,
// written as the store has them now. An event naming rows writes theirs; one
// naming its table alone writes the table's and every row's.
func runTableSearchSink(ctx context.Context, ev outboxBusiness.Event) error {
	table, err := uuid.Parse(ev.Entities["table"])
	if err != nil {
		return nil
	}
	if rows := ev.Entities["rows"]; rows != "" {
		var ids []uuid.UUID
		for _, id := range strings.Split(rows, ",") {
			if u, err := uuid.Parse(id); err == nil {
				ids = append(ids, u)
			}
		}
		return writeRowSearchEntries(ctx, table, ids)
	}
	return writeTableSearchEntries(ctx, table)
}

// WriteEveryTableSearchEntry is the pass, at start and every night: every
// live table's entry, a page of tables at a time in order of id, then every
// live row's, a page of rows at a time in order of id. Each page is one read
// and one set of writes for the whole page (writeTablesSearchEntries,
// writeRowsAfter): nothing is read or written a table at a time, and no
// table's rows are held whole.
func WriteEveryTableSearchEntry(ctx context.Context) error {
	if !tableSearchConnected() {
		return nil
	}
	after := uuid.Nil
	for {
		ids, err := liveTableIDsAfter(ctx, after, searchRowPage)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			break
		}
		if _, err := writeTablesSearchEntries(ctx, ids); err != nil {
			return err
		}
		after = ids[len(ids)-1]
	}
	return writeRowsAfter(ctx, uuid.Nil)
}

// writeTableSearchEntries writes a table's entry and its rows' as the store
// has them (writeTablesSearchEntries) and, while it is live, every live
// row's entry, a page at a time.
func writeTableSearchEntries(ctx context.Context, table uuid.UUID) error {
	if !tableSearchConnected() {
		return nil
	}
	live, err := writeTablesSearchEntries(ctx, []uuid.UUID{table})
	if err != nil || len(live) == 0 {
		return err
	}
	return writeRowsAfter(ctx, table)
}

// writeTablesSearchEntries writes the entries of tables as the store has
// them, with one read of the tables and one write of each kind for them all:
// the ones that are gone have every entry forgotten; the ones in the trash
// have their entries and their rows' marked deleted by "table"; the live ones
// have their entries written whole in one bulk, the trash's mark cleared,
// and who finds their rows written onto theirs where it changed. It returns
// the live ones.
func writeTablesSearchEntries(ctx context.Context, tables []uuid.UUID) ([]uuid.UUID, error) {
	found, err := tablesByIDs(ctx, tables)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]*model.DataTable, len(found))
	for _, t := range found {
		byID[t.Id] = t
	}
	var gone, trashed, live []string
	var liveIDs []uuid.UUID
	var trashedAt int64
	var reach []globalSearchModels.TableReach
	var b strings.Builder
	for _, id := range uniqueIDs(tables) {
		t := byID[id]
		switch {
		case t == nil:
			gone = append(gone, id.String())
		case t.DeletedAt != nil:
			// One mark for them all, at the latest of their times: a mark
			// is read by its being there (GlobalSearch notDeleted), never
			// by its time.
			trashed = append(trashed, id.String())
			trashedAt = max(trashedAt, t.DeletedAt.Unix())
		default:
			e := tableSearchEntryOf(t)
			doc, err := json.Marshal(e)
			if err != nil {
				return nil, err
			}
			b.WriteString(indexLine(openSearchStruct.TABLE_INDEX, id.String(), doc))
			live, liveIDs = append(live, id.String()), append(liveIDs, id)
			reach = append(reach, globalSearchModels.TableReach{Table: id.String(), Public: e.TablePublic, CreatedBy: e.CreatedBy})
		}
	}
	if len(gone) > 0 {
		if _, err := forgetTableEntries(ctx, tableSearchIndices, []string{"table_uuid", openSearchStruct.TABLE_ROW_TABLE_FIELD}, gone); err != nil {
			return nil, err
		}
	}
	if len(trashed) > 0 {
		if err := markTableTrashed(ctx, tableSearchFields(trashed), trashedAt, tableSearchIndices, trashedByTable); err != nil {
			return nil, err
		}
	}
	if len(live) == 0 {
		return nil, nil
	}
	if err := clearTableTrashed(ctx, tableSearchFields(live), tableSearchIndices, trashedByTable); err != nil {
		return nil, err
	}
	if err := writeTableSearch(ctx, b.String()); err != nil {
		return nil, err
	}
	if err := syncTableReach(ctx, reach); err != nil {
		return nil, err
	}
	return liveIDs, askAgainIfChanged(ctx, found)
}

// writeRowsAfter writes the entries of table's live rows (every table's when
// table is uuid.Nil), a page of rows at a time in order of id: each page one
// read of its rows, whole, and one writeRowPage.
func writeRowsAfter(ctx context.Context, table uuid.UUID) error {
	after := uuid.Nil
	for {
		rows, err := searchRowsAfter(ctx, table, after, searchRowPage)
		if err != nil || len(rows) == 0 {
			return err
		}
		if err := writeRowPage(ctx, nil, rows, nil); err != nil {
			return err
		}
		after = rows[len(rows)-1].Id
	}
}

// writeRowSearchEntries writes the entries of table's rows among ids as the
// store has them: a live row's whole, and none for a row that is gone or in
// the trash; while the table is in the trash its live rows' entries are
// written marked by it, so its restore brings them back; a table that is
// gone takes every entry with it (writeTableSearchEntries).
func writeRowSearchEntries(ctx context.Context, table uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 || !tableSearchConnected() {
		return nil
	}
	found, err := tablesByIDs(ctx, []uuid.UUID{table})
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return writeTableSearchEntries(ctx, table)
	}
	rows, err := searchRowsByIDs(ctx, table, ids)
	if err != nil {
		return err
	}
	return writeRowPage(ctx, found, rows, ids)
}

// writeRowPage writes the entries of a page of rows in one bulk write: each
// of rows' whole, as its table and their fields are now (one read of the
// fields of every table among them, and one of the tables unless tables has
// them), and none for each of asked that isn't among them.
func writeRowPage(ctx context.Context, tables []*model.DataTable, rows []*model.Row, asked []uuid.UUID) error {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.TableId)
	}
	ids = uniqueIDs(ids)
	read := tables == nil
	if read && len(ids) > 0 {
		var err error
		if tables, err = tablesByIDs(ctx, ids); err != nil {
			return err
		}
	}
	fields, err := searchFieldsOf(ctx, ids)
	if err != nil {
		return err
	}
	bulk, err := rowPageBulk(tables, fields, rows, asked)
	if err != nil || bulk == "" {
		return err
	}
	if err := writeTableSearch(ctx, bulk); err != nil {
		return err
	}
	if read {
		return askAgainIfChanged(ctx, tables)
	}
	return nil
}

// askAgainIfChanged has the entries of each of tables (as they were read for
// a write just made) asked for again, by the table's own event
// (TableSearchChanged), when the store has it otherwise now: trashed or
// restored, shown or hidden, renamed, or gone. The pass reads and writes
// beside a table's own events, not in their order, so a restore whose event
// ran between its read and its write would leave its rows marked deleted
// until the next pass: this read, after the write, asks for them again, and
// that event runs after every one before it.
func askAgainIfChanged(ctx context.Context, tables []*model.DataTable) error {
	if len(tables) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(tables))
	for _, t := range tables {
		ids = append(ids, t.Id)
	}
	now, err := tablesByIDs(ctx, ids)
	if err != nil {
		return err
	}
	TableSearchChanged(ctx, changedTables(tables, now)...)
	return nil
}

// changedTables are the tables of was whose entries now says otherwise: in
// or out of the trash, shown or hidden, made by someone else, changed since
// (updated), or gone. Pure.
func changedTables(was, now []*model.DataTable) []uuid.UUID {
	byID := make(map[uuid.UUID]*model.DataTable, len(now))
	for _, t := range now {
		byID[t.Id] = t
	}
	var changed []uuid.UUID
	for _, a := range was {
		b := byID[a.Id]
		if b == nil || (a.DeletedAt == nil) != (b.DeletedAt == nil) || a.Visibility != b.Visibility || a.CreatedBy != b.CreatedBy || a.BaseID != b.BaseID || a.BaseClosed != b.BaseClosed || a.BaseOwner != b.BaseOwner || !a.UpdatedAt.Equal(b.UpdatedAt) {
			changed = append(changed, a.Id)
		}
	}
	return changed
}

// rowPageBulk is writeRowPage's bulk body: an index action for each of rows
// whose table is among tables, as rowSearchEntryOf has it, named as links
// name it (rowNamer); a delete for each of asked that has none. Pure.
func rowPageBulk(tables []*model.DataTable, fields map[uuid.UUID][]*model.Field, rows []*model.Row, asked []uuid.UUID) (string, error) {
	byID := make(map[uuid.UUID]*model.DataTable, len(tables))
	for _, t := range tables {
		byID[t.Id] = t
	}
	namers := map[uuid.UUID]func(*model.Row) string{}
	written := make(map[uuid.UUID]bool, len(rows))
	var b strings.Builder
	for _, r := range rows {
		t := byID[r.TableId]
		if t == nil || written[r.Id] {
			// Its table went between the reads (its purge forgets it), or
			// it was written already.
			continue
		}
		name := namers[t.Id]
		if name == nil {
			name, _ = rowNamer(fields[t.Id])
			namers[t.Id] = name
		}
		doc, err := json.Marshal(rowSearchEntryOf(t, fields[t.Id], r, name(r)))
		if err != nil {
			return "", err
		}
		b.WriteString(indexLine(openSearchStruct.TABLE_ROW_INDEX, r.Id.String(), doc))
		written[r.Id] = true
	}
	for _, id := range uniqueIDs(asked) {
		if !written[id] {
			fmt.Fprintf(&b, "{ \"delete\" : { \"_index\" : %q, \"_id\" : %q } }\n", openSearchStruct.TABLE_ROW_INDEX, id.String())
		}
	}
	return b.String(), nil
}

// indexLine is one bulk index action: doc as the entry id has in index. Pure.
func indexLine(index, id string, doc []byte) string {
	return fmt.Sprintf("{ \"index\" : { \"_index\" : %q, \"_id\" : %q } }\n%s\n", index, id, doc)
}

// shownToWorkspace is whether every member finds t and its rows: shown to the
// workspace in a base that is too. Pure.
func shownToWorkspace(t *model.DataTable) bool {
	return t.Visibility == model.VisibilityWorkspace && !t.BaseClosed
}

// searchFinder is the one person besides admins who finds t (and its rows) when
// it isn't shown to everyone, by canView's rule: in an open base, its maker;
// in a closed base, its owner, who opens a table shown to the workspace and
// their own private one (a private table of someone else's opens to nobody
// there but admins). Pure.
func searchFinder(t *model.DataTable) uuid.UUID {
	switch {
	case !t.BaseClosed:
		return t.CreatedBy
	case t.Visibility == model.VisibilityWorkspace, t.CreatedBy == t.BaseOwner:
		return t.BaseOwner
	}
	return uuid.Nil
}

// tableSearchEntryOf is a live table's entry. Pure.
func tableSearchEntryOf(t *model.DataTable) openSearchStruct.OpenSearchTable {
	e := openSearchStruct.OpenSearchTable{
		Uuid: t.Id.String(), Name: strings.TrimSpace(t.Name),
		TablePublic: shownToWorkspace(t),
		CreatedAt:   t.CreatedAt.Unix(), UpdatedAt: t.UpdatedAt.Unix(),
	}
	if by := searchFinder(t); by != uuid.Nil {
		e.CreatedBy = by.String()
	}
	if t.Description != nil {
		e.Description = strings.TrimSpace(*t.Description)
	}
	if t.Icon != nil {
		e.Icon = *t.Icon
	}
	return e
}

// rowSearchEntryOf is a live row's entry in t: its name as links show it
// ("" for none), the rest of its own cells as text, and who finds it (its
// table's); marked by the table's trash while t is in it. Pure.
func rowSearchEntryOf(t *model.DataTable, fields []*model.Field, r *model.Row, name string) openSearchStruct.OpenSearchTableRow {
	if name == clipLabel("") {
		name = ""
	}
	e := openSearchStruct.OpenSearchTableRow{
		Uuid: r.Id.String(), TableUuid: t.Id.String(), Title: name,
		Text:        rowSearchText(fields, r, name),
		TablePublic: shownToWorkspace(t),
		CreatedAt:   r.CreatedAt.Unix(), UpdatedAt: r.UpdatedAt.Unix(),
	}
	if by := searchFinder(t); by != uuid.Nil {
		e.TableCreatedBy = by.String()
	}
	if r.CreatedBy != nil && *r.CreatedBy != uuid.Nil {
		e.CreatedBy = r.CreatedBy.String()
	}
	if t.DeletedAt != nil {
		at, by := t.DeletedAt.Unix(), trashedByTable
		e.DeletedAt, e.DeletedBy = &at, &by
	}
	return e
}

// searchedKinds are the fields whose cells a row's entry holds as text: what
// a person wrote or chose by name. A person, a file or a linked row is named
// for each reader as they may see it (TB9), never stored here; a formula's
// or a rollup's is worked out on reading.
var searchedKinds = map[string]bool{
	model.FieldText: true, model.FieldLongText: true, model.FieldURL: true, model.FieldEmail: true, model.FieldPhone: true,
	model.FieldSelect: true, model.FieldStatus: true, model.FieldMultiSelect: true,
	model.FieldNumber: true, model.FieldDate: true,
}

// rowSearchText is r's cells of the searched kinds as text, in the fields'
// order, one per line, but for the one that names it (title), at most
// searchTextMax characters. Pure.
func rowSearchText(fields []*model.Field, r *model.Row, title string) string {
	var values map[string]any
	if json.Unmarshal([]byte(r.Values), &values) != nil {
		return ""
	}
	var b strings.Builder
	for _, f := range fields {
		if f.DeletedAt != nil || !searchedKinds[f.Type] {
			continue
		}
		for _, s := range cellTexts(values[f.Id.String()]) {
			if s = strings.TrimSpace(s); s == "" || s == title {
				continue
			}
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(s)
		}
		if b.Len() >= searchTextMax {
			break
		}
	}
	s := b.String()
	if utf8.RuneCountInString(s) > searchTextMax {
		s = string([]rune(s)[:searchTextMax])
	}
	return s
}

// cellTexts is a stored cell as the text it says: a string, a number, or a
// list's strings (a multi-select's labels). Pure.
func cellTexts(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case float64:
		return []string{strconv.FormatFloat(x, 'f', -1, 64)}
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}
