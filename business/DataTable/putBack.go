package business

// Putting back from the row ledger (RLR1, gsheets-collab-03 items 1-2,
// claude-sheets-02 items 2-3; plan release-1011/logs/tables-198/rlr245/PLAN.md).
// One rule: what a row held at a point is what the earliest change after it
// found there (its before), read from the row as it stood, so the ledger
// answers it even for a write it never saw. A put back writes that as a NEW
// change set: the history after the point is kept, never cleared or
// rewritten, and Undo takes it back.

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	rowQuery "github.com/akashc777/OneCamp/business/RowQuery"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// The caps of a put back: the rows a table's put back changes, and the
// changes either reads. Past them it is refused before anything is written.
// 20,000 changes (MAIN 08:4x 20 Nov, held 11:4x 21 Nov): even with a table's
// change sets indexed by time (migration 616), 20,000 is the highest cap at
// which the count and the read each stay under 300 ms on Postgres 12 with
// 750,000 sets; at 50,000 they don't.
const (
	maxPutBackRows    = 10000
	maxPutBackChanges = 20000
)

var (
	errPutBackTooMany     = badInput("Over %s rows changed since then: pick a later time", "10,000")
	errPutBackTooLong     = badInput("Over %s changes since then to put back at once: pick a later time", "20,000")
	errPutBackInTrash     = badInput("This row is in the trash: bring it back from the trash first")
	errPutBackDeleted     = badInput("That change put the row in the trash: pick a change before it")
	errPutBackNotInRow    = badInput("That change isn't in this row's history")
	errPutBackFuture      = badInput("Pick a time that has passed")
	errPutBackBeforeTable = badInput("The table didn't exist then")
)

// PutBackRowInput puts a row back as it was right after one change set of its
// history; Fields, when named, puts back those cells alone.
type PutBackRowInput struct {
	ChangeSet uuid.UUID `json:"change_set"`
	Fields    []string  `json:"fields,omitempty"`
}

// PutBackTableInput puts a table's rows back as they were at At; Preview
// counts what it would change and writes nothing.
type PutBackTableInput struct {
	At      time.Time `json:"at"`
	Preview bool      `json:"preview,omitempty"`
}

// PutBackResult is what a put back changed, or, for a preview, would.
type PutBackResult struct {
	ChangeSet *uuid.UUID `json:"change_set,omitempty"`
	Operation *uuid.UUID `json:"operation,omitempty"`
	Rows      int        `json:"rows"`
	Back      int        `json:"rows_back"`
	Removed   int        `json:"rows_removed"`
	Cells     int        `json:"cells"`
	Skipped   int        `json:"skipped"`
	Preview   bool       `json:"preview,omitempty"`
}

// putBackPlan is what putting rows back to a point writes.
type putBackPlan struct {
	// rows is every row changed since the point, as the changes first name it.
	rows []uuid.UUID
	// cells is each row's cells at the point (a nil value: no cell then).
	cells map[uuid.UUID]map[string]json.RawMessage
	// back are rows live at the point and deleted since; gone, rows made or
	// brought back since.
	back, gone []uuid.UUID
	// keys is each moved row's place at the point.
	keys map[uuid.UUID]string
	// links is, by link field, the links to take away and to make again, and
	// said the row and field whose history says each.
	links map[uuid.UUID]*model.FieldLinks
	said  map[model.LinkKey]model.LinkSaid
}

// planPutBack is the plan for changes, every change after the point,
// earliest first: the first change of each row's cell, place and whole row
// decides it, and the first of each link (one made since is taken away, one
// taken away since is made again). Columns are left as they are. Pure.
func planPutBack(changes []model.Change) putBackPlan {
	p := putBackPlan{
		cells: map[uuid.UUID]map[string]json.RawMessage{}, keys: map[uuid.UUID]string{},
		links: map[uuid.UUID]*model.FieldLinks{}, said: map[model.LinkKey]model.LinkSaid{},
	}
	type cell struct {
		row   uuid.UUID
		field string
	}
	seen := map[cell]bool{}
	linked := map[model.LinkKey]bool{}
	named := map[uuid.UUID]bool{}
	whole := map[uuid.UUID]string{}
	link := func(field uuid.UUID) *model.FieldLinks {
		if p.links[field] == nil {
			p.links[field] = &model.FieldLinks{Field: field}
		}
		return p.links[field]
	}
	linkChanges := model.LinkChangesOf(changes)
	for i, c := range changes {
		if c.Field == model.FieldColumn {
			continue
		}
		if !named[c.Row] {
			named[c.Row] = true
			p.rows = append(p.rows, c.Row)
		}
		if lc, ok := linkChanges[i]; ok {
			for _, l := range lc.Add {
				if key := (model.LinkKey{Field: lc.Field, Link: l}); !linked[key] {
					linked[key], p.said[key] = true, model.LinkSaid{Row: c.Row, Field: c.Field}
					link(lc.Field).Remove = append(link(lc.Field).Remove, l)
				}
			}
			for _, l := range lc.Remove {
				if key := (model.LinkKey{Field: lc.Field, Link: l}); !linked[key] {
					linked[key], p.said[key] = true, model.LinkSaid{Row: c.Row, Field: c.Field}
					link(lc.Field).Add = append(link(lc.Field).Add, l)
				}
			}
			continue
		}
		if c.Field == model.WholeRow {
			if _, ok := whole[c.Row]; !ok {
				whole[c.Row] = c.RowEvent()
			}
			continue
		}
		if seen[cell{c.Row, c.Field}] {
			continue
		}
		seen[cell{c.Row, c.Field}] = true
		if c.Field == model.FieldPosition {
			var key string
			if json.Unmarshal(c.Before, &key) == nil && key != "" {
				p.keys[c.Row] = key
			}
			continue
		}
		if p.cells[c.Row] == nil {
			p.cells[c.Row] = map[string]json.RawMessage{}
		}
		p.cells[c.Row][c.Field] = c.Before
	}
	for _, r := range p.rows {
		switch whole[r] {
		case model.RowDeleted:
			p.back = append(p.back, r)
		case model.RowCreated, model.RowRestored:
			p.gone = append(p.gone, r)
			delete(p.cells, r)
			delete(p.keys, r)
		}
	}
	return p
}

// putBackCells is the rows' cells at the point as today's fields store them,
// a patch a row in rows' order: each cell through storedCells (its kind's
// check, computed fields out, live fields only), a cell no longer there as
// a null. A cell today's field refuses (an option gone, a type changed), a
// computed field's and a field's in the trash are left as they are and
// counted in skipped. The files a cell names are asked of the store once for
// every row: a first pass notes them, a second checks with the answer.
func putBackCells(ctx context.Context, table uuid.UUID, fields []*model.Field, rows []uuid.UUID, cells map[uuid.UUID]map[string]json.RawMessage) ([]model.CellsPatch, int, error) {
	writable := map[string]bool{}
	for _, f := range fields {
		writable[f.Id.String()] = true
	}
	computed := map[string]bool{}
	{
		all := map[string]interface{}{}
		for k := range writable {
			all[k] = true
		}
		kept := stripComputed(fields, all)
		for k := range writable {
			if _, ok := kept[k]; !ok {
				computed[k] = true
			}
		}
	}
	noted := map[string]bool{}
	var answer map[string]bool
	files := func(ids []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, id := range ids {
			if answer == nil {
				noted[id], out[id] = true, true
			} else {
				out[id] = answer[id]
			}
		}
		return out, nil
	}
	var patches []model.CellsPatch
	skipped := 0
	check := func() error {
		patches, skipped = patches[:0], 0
		for _, r := range rows {
			values := map[string]interface{}{}
			cleared := map[string]bool{}
			for f, v := range cells[r] {
				switch {
				case !writable[f] || computed[f]:
					skipped++
				case v == nil || string(v) == "null":
					cleared[f] = true
				default:
					var x interface{}
					if json.Unmarshal(v, &x) != nil {
						skipped++
						continue
					}
					values[f] = x
				}
			}
			stored := "{}"
			if len(values) > 0 {
				var err error
				stored, err = storedCells(fields, values, fieldTypes.Input{Files: files})
				var ce fieldTypes.CellErrors
				if errors.As(err, &ce) && len(ce) < len(values) {
					for _, e := range ce {
						delete(values, e.Field)
						skipped++
					}
					stored, err = storedCells(fields, values, fieldTypes.Input{Files: files})
				}
				if err != nil {
					skipped += len(values)
					stored = "{}"
				}
			}
			out := map[string]json.RawMessage{}
			if err := json.Unmarshal([]byte(stored), &out); err != nil {
				return err
			}
			for f := range cleared {
				out[f] = json.RawMessage("null")
			}
			if len(out) == 0 {
				continue
			}
			b, err := json.Marshal(out)
			if err != nil {
				return err
			}
			patches = append(patches, model.CellsPatch{Row: r, Cells: string(b)})
		}
		return nil
	}
	if err := check(); err != nil {
		return nil, 0, err
	}
	if len(noted) == 0 {
		return patches, skipped, nil
	}
	ids := make([]string, 0, len(noted))
	for id := range noted {
		ids = append(ids, id)
	}
	got, err := filesOf(ctx, table)(ids)
	if err != nil {
		return nil, 0, err
	}
	if answer = got; answer == nil {
		answer = map[string]bool{}
	}
	if err := check(); err != nil {
		return nil, 0, err
	}
	return patches, skipped, nil
}

// putBackLinks is the plan's links the actor may change, by the link rule
// (ChangeLinks): each through a live field of the table linking to a table
// the actor opens, read in one go by tablesByIDs (the model's TablesByIDs,
// passed in so a unit can fail it). The others are counted in skipped. It
// returns the tables they link with, to tell. A failed read is the store's
// failure, never the person's limit: it is refused, and both callers ask
// before anything is written.
func putBackLinks(
	ctx context.Context,
	actor Actor,
	fields []*model.Field,
	p putBackPlan,
	tablesByIDs func(ctx context.Context, ids []uuid.UUID) ([]*model.DataTable, error),
) ([]model.FieldLinks, []uuid.UUID, int, error) {
	if len(p.links) == 0 {
		return nil, nil, 0, nil
	}
	byID := map[string]*model.Field{}
	for _, f := range fields {
		byID[f.Id.String()] = f
	}
	other := map[string]uuid.UUID{}
	var ids []uuid.UUID
	for _, s := range p.said {
		shown := strings.TrimPrefix(s.Field, model.LinksPrefix)
		if _, done := other[shown]; done {
			continue
		}
		other[shown] = uuid.Nil
		if l, ok := linkOf(byID[shown]); ok {
			other[shown] = l.table
			ids = append(ids, l.table)
		}
	}
	opened := map[uuid.UUID]bool{}
	if len(ids) > 0 {
		tables, err := tablesByIDs(ctx, ids)
		if err != nil {
			return nil, nil, 0, storeFailed("failed to load table")
		}
		for _, t := range tables {
			opened[t.Id] = opens(ctx, t, actor)
		}
	}
	allowed := func(key model.LinkKey) bool {
		s, ok := p.said[key]
		if !ok {
			return false
		}
		t := other[strings.TrimPrefix(s.Field, model.LinksPrefix)]
		return t != uuid.Nil && opened[t]
	}
	var out []model.FieldLinks
	var tables []uuid.UUID
	told := map[uuid.UUID]bool{}
	skipped := 0
	for field, fl := range p.links {
		keep := model.FieldLinks{Field: field}
		for _, l := range fl.Add {
			if allowed(model.LinkKey{Field: field, Link: l}) {
				keep.Add = append(keep.Add, l)
			} else {
				skipped++
			}
		}
		for _, l := range fl.Remove {
			if allowed(model.LinkKey{Field: field, Link: l}) {
				keep.Remove = append(keep.Remove, l)
			} else {
				skipped++
			}
		}
		if len(keep.Add)+len(keep.Remove) > 0 {
			out = append(out, keep)
		}
	}
	for _, t := range other {
		if t != uuid.Nil && opened[t] && !told[t] {
			told[t] = true
			tables = append(tables, t)
		}
	}
	return out, tables, skipped, nil
}

// onlyFields is p with the cells and links of fields alone.
func onlyFields(p putBackPlan, fields []string) putBackPlan {
	if len(fields) == 0 {
		return p
	}
	named := map[string]bool{}
	for _, f := range fields {
		named[f] = true
	}
	for r, cells := range p.cells {
		for f := range cells {
			if !named[f] {
				delete(cells, f)
			}
		}
		if len(cells) == 0 {
			delete(p.cells, r)
		}
	}
	for field, fl := range p.links {
		var keep model.FieldLinks
		keep.Field = field
		for _, l := range fl.Add {
			if named[strings.TrimPrefix(p.said[model.LinkKey{Field: field, Link: l}].Field, model.LinksPrefix)] {
				keep.Add = append(keep.Add, l)
			}
		}
		for _, l := range fl.Remove {
			if named[strings.TrimPrefix(p.said[model.LinkKey{Field: field, Link: l}].Field, model.LinksPrefix)] {
				keep.Remove = append(keep.Remove, l)
			}
		}
		p.links[field] = &keep
	}
	return p
}

// putBackErr is a put back's write error in this package's words.
func putBackErr(err error) error {
	if errors.Is(err, model.ErrTooManyLinks) {
		return errTooManyLinks
	}
	if isLocked(err) {
		return err
	}
	return storeFailed("failed to put that back")
}

// rowsIn is the rows cs changed, added to seen.
func rowsIn(cs *model.ChangeSet, seen map[uuid.UUID]bool) {
	for _, c := range cs.Changes {
		seen[c.Row] = true
	}
}

// PutBackRow puts a row, or some of its cells, back as it was right after
// change set in.ChangeSet, for whoever may edit the row today (and AlsoFor's
// person): one new change set, the history after it kept, Undo takes it back.
// Its cells and links go back; a row in the trash, a change set not in its
// history, or the one that deleted it is refused.
func PutBackRow(ctx context.Context, tableId, rowId uuid.UUID, in PutBackRowInput, actor Actor) (*PutBackResult, error) {
	ctx = asViewer(ctx, actor)
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	live, err := model.RowsIn(ctx, tableId, []uuid.UUID{rowId})
	if err != nil {
		return nil, errRowsUnavailable
	}
	if isLive, found := live[rowId]; !found {
		return nil, errRowNotFound
	} else if !isLive {
		return nil, errPutBackInTrash
	}
	own, after, err := model.RowChangesSince(ctx, tableId, rowId, in.ChangeSet, maxPutBackChanges+1)
	switch {
	case err != nil:
		return nil, storeFailed("failed to read the row's history")
	case len(own) == 0:
		return nil, errPutBackNotInRow
	case len(own)+len(after) > maxPutBackChanges:
		return nil, errPutBackTooLong
	}
	for _, c := range own {
		if c.RowEvent() == model.RowDeleted {
			return nil, errPutBackDeleted
		}
	}
	p := onlyFields(planPutBack(after), in.Fields)
	fields, err := model.ListFields(ctx, tableId)
	if err != nil {
		return nil, storeFailed("failed to load fields")
	}
	patches, skipped, err := putBackCells(ctx, tableId, fields, []uuid.UUID{rowId}, p.cells)
	if err != nil {
		return nil, storeFailed("failed to check the cells")
	}
	links, linked, skippedLinks, err := putBackLinks(ctx, actor, fields, p, model.TablesByIDs)
	if err != nil {
		return nil, err
	}
	out := &PutBackResult{Skipped: skipped + skippedLinks}
	if len(patches) == 0 && len(links) == 0 {
		return out, nil
	}
	cs := newChangeSet(ctx, tableId, actor, rowLedger.ChangePutBack)
	wctx := rowQuery.WithFieldsRead(ctx, tableId, fields)
	done, err := model.ApplyPutBack(wctx, tableId, actor.UserID, model.PutBackChunk{Cells: patches, Links: links, Said: p.said},
		aiColumns(fields), maxValuesBytes, maxLinks, cs, ruled(t, actor))
	if err != nil {
		return nil, putBackErr(err)
	}
	announce(ctx, t, cs, liveAndHooks)
	if done.Links > 0 {
		tellTables(ctx, linked...)
	}
	if cs.Stored() {
		tellLinkedLater(ctx, tableId)
		out.ChangeSet, out.Rows = storedSet(cs), 1
	}
	out.Cells = done.Cells
	return out, nil
}

// pointInTable is whether at is a point of a table made at made: the table
// can be put back to it, or a version named at it (NameVersion). It has
// passed, and the table was made by then.
func pointInTable(at, made time.Time) error {
	switch {
	case at.IsZero() || at.After(time.Now()):
		return errPutBackFuture
	case at.Before(made):
		return errPutBackBeforeTable
	}
	return nil
}

// PutBackTable puts a table's rows back as they were at in.At, for those who
// manage it (canManage; AlsoFor's person too): cells, links and order go back,
// rows made since go to the trash, rows deleted since come back. Columns stay
// as they are. Over maxPutBackRows rows changed since is refused by a bounded
// count before anything more is read; a preview takes the same path and
// writes nothing. It writes maxBatch rows a change set, all one operation,
// so one Undo takes it all back, each batch announced once; running it again
// finishes one cut off, as the earliest change after the time never moves.
func PutBackTable(ctx context.Context, tableId uuid.UUID, in PutBackTableInput, actor Actor) (*PutBackResult, error) {
	ctx = asViewer(ctx, actor)
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	if !manages(ctx, t, actor) {
		return nil, errForbidden
	}
	if err := pointInTable(in.At, t.CreatedAt); err != nil {
		return nil, err
	}
	all, err := changesToPutBack(ctx, tableId, in.At, model.CountSince, model.ChangesSince)
	if err != nil {
		return nil, err
	}
	p := planPutBack(all)
	fields, err := model.ListFields(ctx, tableId)
	if err != nil {
		return nil, storeFailed("failed to load fields")
	}
	patches, skipped, err := putBackCells(ctx, tableId, fields, p.rows, p.cells)
	if err != nil {
		return nil, storeFailed("failed to check the cells")
	}
	links, linked, skippedLinks, err := putBackLinks(ctx, actor, fields, p, model.TablesByIDs)
	if err != nil {
		return nil, err
	}
	if in.Preview {
		return previewPutBack(ctx, tableId, p, patches, links, skipped+skippedLinks)
	}
	chunks := putBackChunks(p, patches, links)
	out := &PutBackResult{Skipped: skipped + skippedLinks}
	op := uuid.New()
	wctx := rowQuery.WithFieldsRead(ctx, tableId, fields)
	changed := map[uuid.UUID]bool{}
	linksDone := 0
	newSet := func() *model.ChangeSet {
		cs := newChangeSet(ctx, tableId, actor, rowLedger.ChangePutBack)
		cs.Operation = op
		return cs
	}
	stored := func(cs *model.ChangeSet, done model.PutBackDone) {
		announce(ctx, t, cs, liveAndHooks)
		if cs.Stored() {
			out.ChangeSet, out.Operation = storedSet(cs), &op
			rowsIn(cs, changed)
		}
		out.Back, out.Removed, out.Cells = out.Back+done.Back, out.Removed+done.Gone, out.Cells+done.Cells
		linksDone += done.Links
	}
	if err := model.ApplyPutBackBatches(wctx, tableId, actor.UserID, chunks, aiColumns(fields), maxValuesBytes, maxLinks, newSet, ruled(t, actor), stored); err != nil {
		return nil, putBackErr(err)
	}
	out.Rows = len(changed)
	if linksDone > 0 {
		tellTables(ctx, linked...)
	}
	if out.Rows > 0 {
		tellLinkedLater(ctx, tableId)
	}
	return out, nil
}

// changesToPutBack is every change to a table since at, for its put back. The
// bounded count comes first (each of rows and changes counted no further than
// one past its cap), and past either cap it is refused before the changes are
// read; the read is bounded by the changes' cap too. The changes' cap is
// checked first: past it the rows counted are those among the first changes
// the plan reached, which can differ by plan, so past both caps the person is
// always told about the changes; at or under it the count holds every change
// since at, and its rows are exact. count and read are the model's
// CountSince and ChangesSince, passed in so a unit can see the order.
func changesToPutBack(
	ctx context.Context,
	tableId uuid.UUID,
	at time.Time,
	count func(ctx context.Context, table uuid.UUID, at time.Time, maxChanges, maxRows int) (changes, rows int, err error),
	read func(ctx context.Context, table uuid.UUID, at time.Time, limit int) ([]model.Change, error),
) ([]model.Change, error) {
	changes, rows, err := count(ctx, tableId, at, maxPutBackChanges, maxPutBackRows)
	switch {
	case err != nil:
		return nil, storeFailed("failed to read the table's history")
	case changes > maxPutBackChanges:
		return nil, errPutBackTooLong
	case rows > maxPutBackRows:
		return nil, errPutBackTooMany
	}
	all, err := read(ctx, tableId, at, maxPutBackChanges+1)
	switch {
	case err != nil:
		return nil, storeFailed("failed to read the table's history")
	case len(all) > maxPutBackChanges:
		return nil, errPutBackTooLong
	}
	return all, nil
}

// putBackChunks splits a put back into batches of maxBatch rows, in the
// plan's order; the links go with the last, once every row is back or gone.
func putBackChunks(p putBackPlan, patches []model.CellsPatch, links []model.FieldLinks) []model.PutBackChunk {
	n := (len(p.rows) + maxBatch - 1) / maxBatch
	if n == 0 {
		n = 1
	}
	chunks := make([]model.PutBackChunk, n)
	at := make(map[uuid.UUID]int, len(p.rows))
	for i, r := range p.rows {
		at[r] = i / maxBatch
	}
	for _, r := range p.back {
		chunks[at[r]].Back = append(chunks[at[r]].Back, r)
	}
	for _, r := range p.gone {
		chunks[at[r]].Gone = append(chunks[at[r]].Gone, r)
	}
	for _, c := range patches {
		chunks[at[c.Row]].Cells = append(chunks[at[c.Row]].Cells, c)
	}
	for r, k := range p.keys {
		c := &chunks[at[r]]
		if c.Keys == nil {
			c.Keys = map[uuid.UUID]string{}
		}
		c.Keys[r] = k
	}
	chunks[n-1].Links, chunks[n-1].Said = links, p.said
	return chunks
}

// previewPutBack counts what a put back would change, against the rows as
// they are now (one read), and writes nothing.
func previewPutBack(ctx context.Context, tableId uuid.UUID, p putBackPlan, patches []model.CellsPatch, links []model.FieldLinks, skipped int) (*PutBackResult, error) {
	out := &PutBackResult{Preview: true, Skipped: skipped}
	if len(p.rows) == 0 {
		return out, nil
	}
	now, err := model.RowsNow(ctx, tableId, p.rows)
	if err != nil {
		return nil, storeFailed("failed to read the rows")
	}
	changed := map[uuid.UUID]bool{}
	for _, r := range p.back {
		if now[r].Deleted {
			out.Back++
			changed[r] = true
		}
	}
	for _, r := range p.gone {
		if row, ok := now[r]; ok && !row.Deleted {
			out.Removed++
			changed[r] = true
		}
	}
	for _, c := range patches {
		var cells map[string]json.RawMessage
		if json.Unmarshal([]byte(c.Cells), &cells) != nil {
			continue
		}
		for f, v := range cells {
			if !sameCell(now[c.Row].Values[f], v) {
				out.Cells++
				changed[c.Row] = true
			}
		}
	}
	for r, k := range p.keys {
		if row, ok := now[r]; ok && row.Key != k {
			changed[r] = true
		}
	}
	for _, fl := range links {
		for _, l := range append(append([]model.Link{}, fl.Add...), fl.Remove...) {
			if s, ok := p.said[model.LinkKey{Field: fl.Field, Link: l}]; ok {
				changed[s.Row] = true
			}
		}
	}
	out.Rows = len(changed)
	return out, nil
}

// sameCell is whether two cells hold the same value (nil and null: none).
func sameCell(a, b json.RawMessage) bool {
	none := func(v json.RawMessage) bool { return len(v) == 0 || string(v) == "null" }
	if none(a) || none(b) {
		return none(a) && none(b)
	}
	var x, y interface{}
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}
