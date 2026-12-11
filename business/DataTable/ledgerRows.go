package business

// The row ledger's writes and reads beyond one row (tables A2, PROGRAM.md
// §4.2 #62): batches of up to maxBatch rows in one change set, moving rows,
// undo and redo, a row's history, and the trash for rows, fields and tables.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	rowQuery "github.com/akashc777/OneCamp/business/RowQuery"
	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	baseModel "github.com/akashc777/OneCamp/models/postgres/Base"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

func init() {
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: rowLedger.SweepTrashPurge, Every: time.Hour, Run: func(ctx context.Context) error {
		return trashPurge(ctx, policyBusiness.Policies.Int(ctx, policyBusiness.TablesTrashRetentionDays), time.Now())
	}})
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: rowLedger.SweepHistoryPurge, Every: time.Hour, Run: func(ctx context.Context) error {
		return historyPurge(ctx, policyBusiness.Policies.Int(ctx, policyBusiness.TablesHistoryRetentionDays), time.Now())
	}})
}

var (
	// errNothingToUndo and errNothingToRedo are an undo or a redo with
	// nothing of the person's on the table left to reverse.
	errNothingToUndo = fmt.Errorf("Nothing to undo")
	errNothingToRedo = fmt.Errorf("Nothing to redo")
	// errNotYours is an undo naming someone else's change.
	errNotYours = fmt.Errorf("You can undo only your own changes")
	// errFieldUndo is an undo of the cells a field's change rewrote.
	errFieldUndo = fmt.Errorf("This came from changing a field: change the field back to undo it")
	// errUndoneAlready is an undo of a change undone already.
	errUndoneAlready = fmt.Errorf("That change was undone already")
	// errVersion is a write naming the version of a row it read, which has
	// been written since.
	errVersion = fmt.Errorf("This row changed since you read it")
)

// IsConflict is an error a controller answers 409: nothing to undo or redo,
// a change undone already, a row changed since it was read, a delete for good
// of a table that isn't in the trash.
func IsConflict(err error) bool {
	var re *RowConflict
	return err == errNothingToUndo || err == errNothingToRedo || err == errUndoneAlready || err == errNotInTrash || errors.As(err, &re)
}

// RowConflict is a write refused because a row changed since the version it
// names: the row as it is now, for the writer to show. A batch's conflict
// also keeps every row the batch refused (Rows), the stale ones among them,
// so a caller told why row by row (the API's details) is told of each.
type RowConflict struct {
	Row  *model.Row
	Rows BatchErrors
}

func (e *RowConflict) Error() string { return errVersion.Error() }

// oneRow is a single row's write refused as that row's: a batch of one that
// stands for one row's write (PATCH /rows/{id} with If-Match) is refused for
// its version (412), never as a batch with details.
func oneRow(err error) error {
	var conflict *RowConflict
	if errors.As(err, &conflict) && len(conflict.Rows) > 0 {
		return &RowConflict{Row: conflict.Row}
	}
	return err
}

// BatchError is one row's part of a refused batch: the create's place in the
// list (Index) or the row (Row), the field, and why.
type BatchError struct {
	Index *int      `json:"index,omitempty"`
	Row   uuid.UUID `json:"row,omitempty"`
	Field string    `json:"field,omitempty"`
	Msg   string    `json:"msg"`
}

// BatchErrors is a batch refused, row by row: nothing of it was written.
type BatchErrors []BatchError

func (e BatchErrors) Error() string {
	if len(e) == 1 {
		return e[0].Msg
	}
	return fmt.Sprintf("%d rows can't be written", len(e))
}

// inputError is a refusal of what the caller sent, in words for them: a batch
// with nothing in it or too much, a row named twice, a place that isn't one.
// The app answers it as any refusal (400, its words); the API says it is the
// caller's to fix (invalid_argument), never the server's.
type inputError struct{ msg string }

func (e *inputError) Error() string { return e.msg }

// badInput is a refusal of what the caller sent (inputError).
func badInput(format string, args ...any) error {
	return &inputError{msg: fmt.Sprintf(format, args...)}
}

// PlaceInput is where rows go: after a row, or before one; with neither,
// after the table's last row.
type PlaceInput struct {
	After  *uuid.UUID `json:"after,omitempty"`
	Before *uuid.UUID `json:"before,omitempty"`
}

func (p *PlaceInput) place() (model.Place, error) {
	var out model.Place
	if p == nil {
		return out, nil
	}
	if p.After != nil && p.Before != nil {
		return out, badInput("Put rows after one row or before one, not both")
	}
	if p.After != nil {
		out.After = *p.After
	}
	if p.Before != nil {
		out.Before = *p.Before
	}
	return out, nil
}

// PatchInput sets the cells it names on one row (a nil clears one). Version,
// when set, is the version the writer read: a row written since is refused
// with the row as it is.
type PatchInput struct {
	Row     uuid.UUID              `json:"row"`
	Values  map[string]interface{} `json:"values"`
	Version int64                  `json:"version,omitempty"`
}

// BatchInput is a batch of writes to a table's rows: rows to make (at a
// place), cells to set, rows to delete, all in one change set. Kind says what
// the writer did, for the history ("paste", "fill", "import", "duplicate");
// left out, it's worked out from what the batch does.
type BatchInput struct {
	Create []RowInput   `json:"create"`
	At     *PlaceInput  `json:"at,omitempty"`
	Patch  []PatchInput `json:"patch"`
	Delete []uuid.UUID  `json:"delete"`
	Kind   string       `json:"kind,omitempty"`
	// Operation joins the batch's change set to the others of a write too
	// big for one, which an undo takes together (an import): set by the
	// server's own writers, never by a request.
	Operation uuid.UUID `json:"-"`
}

// BatchResult is what a batch wrote: its change set (null when it changed
// nothing: storedSet), the rows made and changed (each as the writer reads
// it), and the rows deleted.
type BatchResult struct {
	ChangeSet *uuid.UUID   `json:"change_set"`
	Created   []*model.Row `json:"created"`
	Updated   []*model.Row `json:"updated"`
	Deleted   []uuid.UUID  `json:"deleted"`
}

// batchKind is a batch's change kind: one a writer may name, or what the
// batch does.
func batchKind(in BatchInput) rowLedger.ChangeKind {
	switch rowLedger.ChangeKind(in.Kind) {
	case rowLedger.ChangePaste, rowLedger.ChangeFill, rowLedger.ChangeImport, rowLedger.ChangeEdit,
		rowLedger.ChangeReplace, rowLedger.ChangeTrim, rowLedger.ChangeDedupe, rowLedger.ChangeSplit:
		return rowLedger.ChangeKind(in.Kind)
	}
	switch {
	case len(in.Create) > 0 && len(in.Patch) == 0 && len(in.Delete) == 0:
		return rowLedger.ChangeCreate
	case len(in.Delete) > 0 && len(in.Create) == 0 && len(in.Patch) == 0:
		return rowLedger.ChangeDelete
	}
	return rowLedger.ChangeEdit
}

// Batch writes a batch of a table's rows for actor (who may write its rows):
// at most maxBatch rows in all, each named once, in one transaction and one
// change set, with one live message and one table.rows.changed webhook (in
// place of one a row). Every cell is checked as a single write checks it; a
// bad one refuses the whole batch, with every row's errors (BatchErrors). A
// row changed since the version its patch names refuses it too (RowConflict).
func Batch(ctx context.Context, tableId uuid.UUID, in BatchInput, actor Actor) (*BatchResult, error) {
	ctx = asViewer(ctx, actor)
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	size := len(in.Create) + len(in.Patch) + len(in.Delete)
	if size == 0 {
		return nil, badInput("name the rows to make, change or delete")
	}
	if size > maxBatch {
		return nil, badInput("A batch writes at most %d rows: this one names %d", maxBatch, size)
	}
	at, err := in.At.place()
	if err != nil {
		return nil, err
	}
	named := map[uuid.UUID]bool{}
	for _, p := range in.Patch {
		if named[p.Row] {
			return nil, badInput("A batch names each row once: %s is named twice", p.Row)
		}
		named[p.Row] = true
	}
	for _, id := range in.Delete {
		if named[id] {
			return nil, badInput("A batch names each row once: %s is named twice", id)
		}
		named[id] = true
	}
	fields, err := model.ListFields(ctx, tableId)
	if err != nil {
		return nil, storeFailed("failed to load fields")
	}
	// The cell index reads none again, in this request's ledger write alone
	// (fieldsForWrite): what runs on after it takes ctx. Nor do the edit
	// rules (ruled: a new row's defaults, which field shows a link where).
	wctx := rowQuery.WithFieldsRead(ctx, tableId, fields)
	var problems BatchErrors
	refuse := func(index *int, row uuid.UUID, err error) {
		var ce fieldTypes.CellErrors
		if errors.As(err, &ce) {
			for _, c := range ce {
				problems = append(problems, BatchError{Index: index, Row: row, Field: c.Field, Msg: c.Msg})
			}
			return
		}
		problems = append(problems, BatchError{Index: index, Row: row, Msg: err.Error()})
	}
	var b model.Batch
	b.At, b.Delete = at, in.Delete
	files := filesOf(ctx, tableId)
	var linkedTables []uuid.UUID
	// The new rows' cells linking to tables are read for all of them at once
	// (linkCellsOf), as the patches' are below, not a row at a time.
	created := make([]rowCells, len(in.Create))
	for i, r := range in.Create {
		values := r.Values
		if values == nil {
			values = map[string]interface{}{}
		}
		created[i] = rowCells{row: uuid.New(), values: values}
	}
	linkCellsOf(ctx, actor, fields, created, false)
	for i := range created {
		rc := &created[i]
		if rc.err != nil {
			i := i
			refuse(&i, uuid.Nil, rc.err)
			continue
		}
		cells, err := storedCells(fields, rc.values, fieldTypes.Input{New: true, Complete: completeWrite(actor), Files: files})
		if err != nil {
			i := i
			refuse(&i, uuid.Nil, err)
			continue
		}
		links, tables := rc.links()
		b.Create = append(b.Create, model.NewRow{ID: rc.row, Values: cells})
		b.Links = append(b.Links, links...)
		linkedTables = append(linkedTables, tables...)
	}
	// A patch's links are written apart from its cells, so its row is
	// checked to be this table's here, as patchRowsTx checks a cell's.
	var patched []uuid.UUID
	for _, p := range in.Patch {
		patched = append(patched, p.Row)
	}
	ours, err := model.RowsIn(ctx, tableId, patched)
	if err != nil {
		return nil, errRowsUnavailable
	}
	// The patches' cells linking to tables are read for all their rows at
	// once, each against the links its row has now (linkCellsOf).
	vals := make([]map[string]interface{}, len(in.Patch))
	wrote := make([]int, len(in.Patch))
	linked := make([]rowCells, 0, len(in.Patch))
	for i, p := range in.Patch {
		if vals[i] = p.Values; vals[i] == nil {
			vals[i] = map[string]interface{}{}
		}
		wrote[i] = len(vals[i])
		if live, found := ours[p.Row]; found && live {
			linked = append(linked, rowCells{row: p.Row, values: vals[i]})
		}
	}
	linkCellsOf(ctx, actor, fields, linked, true)
	next := 0
	for i, p := range in.Patch {
		values := vals[i]
		if live, found := ours[p.Row]; !found || !live {
			refuse(nil, p.Row, errRowNotFound)
			continue
		}
		rc := linked[next]
		next++
		if rc.err != nil {
			refuse(nil, p.Row, rc.err)
			continue
		}
		for _, c := range rc.cells {
			b.RowLinks = append(b.RowLinks, c.RowLinks)
			linkedTables = append(linkedTables, c.table)
		}
		if len(values) == 0 && wrote[i] > 0 {
			continue // only its links: no cell to write
		}
		cells, err := storedCells(fields, values, fieldTypes.Input{Files: files})
		switch {
		case err != nil:
			refuse(nil, p.Row, err)
			continue
		case len(values) == 0:
			refuse(nil, p.Row, errNoCells)
			continue
		}
		b.Patch = append(b.Patch, model.CellsPatch{Row: p.Row, Cells: cells, Version: p.Version})
	}
	if len(problems) > 0 {
		return nil, problems
	}
	cs := newChangeSet(ctx, tableId, actor, batchKind(in))
	cs.Operation = in.Operation
	done, err := model.ApplyBatch(wctx, tableId, actor.UserID, b, aiColumns(fields), maxValuesBytes, maxLinks, keys, cs, ruled(t, actor))
	if err != nil {
		return nil, batchErr(err)
	}
	out := &BatchResult{ChangeSet: storedSet(cs), Created: done.Created, Updated: done.Patched, Deleted: in.Delete}
	if out.Deleted == nil {
		out.Deleted = []uuid.UUID{}
	}
	stored := make([]model.Row, 0, len(done.Created)+len(done.Patched))
	for _, r := range append(append([]*model.Row{}, done.Created...), done.Patched...) {
		stored = append(stored, *r)
	}
	withComputed(ctx, fields, append(append([]*model.Row{}, done.Created...), done.Patched...))
	announce(ctx, t, cs, liveAndHooks)
	tellTables(ctx, linkedTables...)
	if done.Linked || len(b.Patch) > 0 {
		tellLinkedLater(ctx, tableId)
	}
	// Continuous AI autofill of every row the batch made or changed (a new
	// row's every cell it was made with, changedIn), as one piece of work, as
	// the batch is one action (autofillRows): its cells are asked of
	// the edit rules together, then asked of the model one after another
	// rather than all at once, into one change set of the writer's that one
	// undo puts back, the rest queued in one write to the outbox.
	later := context.WithoutCancel(ctx)
	helpers.GoSafeNamed("tables.batch.autofill", func() {
		var rows []rowWrite
		for i := range stored {
			if written := changedIn(cs, stored[i].Id); len(written) > 0 {
				rows = append(rows, rowWrite{row: &stored[i], changed: written})
			}
		}
		autofillRows(later, t, fields, rows, cs, actor)
	})
	return out, nil
}

// rowWrite is a row a write changed, and the cells it changed (by field id):
// what a write hands its autofill (autofillRows).
type rowWrite struct {
	row     *model.Row
	changed map[string]bool
}

// tellLinkedLater has the readers of the tables linking with these tables look
// again, off the request.
func tellLinkedLater(ctx context.Context, tables ...uuid.UUID) {
	later := context.WithoutCancel(ctx)
	helpers.GoSafeNamed("tables.linked.tell", func() { tellTablesLinkedWith(later, tables...) })
}

// batchErr is what a refused write says: its rows' errors, a conflict with
// the row as it is (the first stale row's) that keeps every row's error, or
// why. An edit rule's refusal is said as it is (editRules.go).
func batchErr(err error) error {
	var re model.RowErrors
	switch {
	case isLocked(err):
		return err
	case errors.As(err, &re):
		var out BatchErrors
		var current *model.Row
		for _, e := range re {
			switch {
			case errors.Is(e.Err, model.ErrVersion):
				if current == nil {
					current = e.Current
				}
				out = append(out, BatchError{Row: e.Row, Msg: errVersion.Error()})
			case errors.Is(e.Err, model.ErrRowTooLarge):
				out = append(out, BatchError{Row: e.Row, Msg: "row is too large"})
			default:
				out = append(out, BatchError{Row: e.Row, Msg: errRowNotFound.Error()})
			}
		}
		if current != nil {
			return &RowConflict{Row: current, Rows: out}
		}
		return out
	case errors.Is(err, model.ErrTooManyLinks):
		return errTooManyLinks
	case errors.Is(err, model.ErrNoSuchPlace):
		return badInput("That row isn't in this table, so rows can't go next to it")
	case errors.Is(err, sql.ErrNoRows):
		return errNotFound
	}
	return storeFailed("failed to write the rows")
}

// MoveRows moves rows of a table (actor may write its rows) to a place, in
// the order given, in one change set: only their places change. It answers
// the change set it stored (storedSet).
func MoveRows(ctx context.Context, tableId uuid.UUID, rows []uuid.UUID, to PlaceInput, actor Actor) (*uuid.UUID, error) {
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || len(rows) > maxBatch {
		return nil, fmt.Errorf("Move between 1 and %d rows at a time", maxBatch)
	}
	at, err := to.place()
	if err != nil {
		return nil, err
	}
	seen := map[uuid.UUID]bool{}
	for _, id := range rows {
		if seen[id] {
			return nil, fmt.Errorf("A move names each row once: %s is named twice", id)
		}
		seen[id] = true
		if (at.After != uuid.Nil && at.After == id) || (at.Before != uuid.Nil && at.Before == id) {
			return nil, fmt.Errorf("A row can't go next to itself")
		}
	}
	cs := newChangeSet(ctx, tableId, actor, rowLedger.ChangeMove)
	if err := model.MoveRows(ctx, tableId, actor.UserID, rows, at, keys, cs, ruled(t, actor)); err != nil {
		return nil, batchErr(err)
	}
	announce(ctx, t, cs, liveAndHooks)
	return storedSet(cs), nil
}

// UndoResult is what an undo or a redo did: its change set, the change set it
// reversed and what kind that was, and how many changes it reversed and left
// as they were, as they had changed again since.
type UndoResult struct {
	ChangeSet uuid.UUID `json:"change_set"`
	Reversed  uuid.UUID `json:"reversed"`
	Kind      string    `json:"kind"`
	Changes   int       `json:"changes"`
	Skipped   int       `json:"skipped"`
}

// Undo reverses one of actor's own change sets on a table: the one named, or
// the rest of an operation their last undo stopped short of (unfinished),
// else their latest (among their last 100) that isn't undone. Only what still
// holds the change is put back (model.ApplyInverse); what changed again since
// is left, and counted. An undo is itself a change set, which Redo reverses;
// naming an undo is a redo.
func Undo(ctx context.Context, tableId uuid.UUID, changeSet *uuid.UUID, actor Actor) (*UndoResult, error) {
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	var target *model.ChangeSet
	op := uuid.Nil
	if changeSet != nil {
		if target, err = model.GetChangeSet(ctx, tableId, *changeSet); err != nil {
			return nil, storeFailed("failed to read the change")
		}
		if target == nil {
			return nil, errNotFound
		}
		if target.Actor != actor.UserID {
			return nil, errNotYours
		}
	} else {
		if target, op, err = unfinished(ctx, tableId, rowLedger.ChangeUndo, actor); err == nil && target == nil {
			target, err = model.LatestToUndo(ctx, tableId, actor.UserID)
		}
		if err != nil {
			return nil, storeFailed("failed to read your changes")
		}
	}
	if target == nil {
		return nil, errNothingToUndo
	}
	kind := rowLedger.ChangeUndo
	if target.Kind == string(rowLedger.ChangeUndo) {
		kind = rowLedger.ChangeRedo
	}
	if target.Kind == string(rowLedger.ChangeAI) {
		// An AI column's fill still running is stopped first, so no turn
		// writes after its undo (a write into an undone change set is
		// refused all the same: model.ErrUndone).
		if fill, err := model.StopAIFillOf(ctx, tableId, target.ID, actor.UserID); err != nil {
			return nil, storeFailed("failed to stop the fill")
		} else if fill != nil {
			broadcastFill(tableId.String(), fill)
		}
	}
	return reverseWhole(ctx, t, target, kind, op, actor)
}

// Redo reverses actor's latest undo on a table, when they've changed nothing
// on it since: the change it undid comes back where it still can. The rest
// of an operation their last redo stopped short of comes first (unfinished).
func Redo(ctx context.Context, tableId uuid.UUID, actor Actor) (*UndoResult, error) {
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	target, op, err := unfinished(ctx, tableId, rowLedger.ChangeRedo, actor)
	if err == nil && target == nil {
		target, err = model.LatestToRedo(ctx, tableId, actor.UserID)
	}
	if err != nil {
		return nil, storeFailed("failed to read your changes")
	}
	if target == nil {
		return nil, errNothingToRedo
	}
	return reverseWhole(ctx, t, target, rowLedger.ChangeRedo, op, actor)
}

// unfinished is what actor's last reversal of kind on a table stopped short
// of: when their newest change set is a reversal of kind in an operation, and
// the operation of the change set it reversed has sets of theirs left, the
// newest of those, with the reversal's operation for the rest to join. The
// rest can be past what LatestToUndo and LatestToRedo look at, since the
// reversals and the change sets they reversed fill those 100 two to one. nil
// when the last reversal was whole.
func unfinished(ctx context.Context, tableId uuid.UUID, kind rowLedger.ChangeKind, actor Actor) (*model.ChangeSet, uuid.UUID, error) {
	last, err := model.LatestOf(ctx, tableId, actor.UserID)
	if err != nil || last == nil || last.Kind != string(kind) || last.Operation == uuid.Nil {
		return nil, uuid.Nil, err
	}
	reversed, err := model.GetChangeSet(ctx, tableId, last.Undoes)
	if err != nil || reversed == nil || reversed.Operation == uuid.Nil {
		return nil, uuid.Nil, err
	}
	left, err := model.OperationSets(ctx, tableId, actor.UserID, reversed.Operation)
	if err != nil || len(left) == 0 {
		return nil, uuid.Nil, err
	}
	return left[0], last.Operation, nil
}

// reverseWhole undoes target as a change set of kind (undo or redo), with
// the rest of its operation when it has one: each of actor's change sets of
// the operation not undone yet, newest first, their reversals joining
// operation op (a new one for uuid.Nil), so the next redo or undo takes them
// together. Each reversal commits on its own, so one that fails, or a
// request cut off, leaves the rest, which the next reversal of the same kind
// finishes (unfinished).
func reverseWhole(ctx context.Context, t *model.DataTable, target *model.ChangeSet, kind rowLedger.ChangeKind, op uuid.UUID, actor Actor) (*UndoResult, error) {
	if target.Operation == uuid.Nil {
		return reverse(ctx, t, target, kind, uuid.Nil, actor)
	}
	sets, err := model.OperationSets(ctx, t.Id, actor.UserID, target.Operation)
	if err != nil {
		return nil, storeFailed("failed to read your changes")
	}
	if len(sets) == 0 {
		return nil, errUndoneAlready
	}
	if op == uuid.Nil {
		op = uuid.New()
	}
	var out *UndoResult
	for _, set := range sets {
		r, err := reverse(ctx, t, set, kind, op, actor)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = r
			continue
		}
		out.ChangeSet, out.Changes, out.Skipped = r.ChangeSet, out.Changes+r.Changes, out.Skipped+r.Skipped
	}
	out.Reversed = target.ID
	return out, nil
}

// reverse undoes target as a change set of kind (undo or redo), in
// operation op (uuid.Nil for none). A field's change that rewrote cells is
// refused (errFieldUndo), and so is a column's change an undo can't put back
// alone (columnUndoProblem). Putting a column back takes the right its change
// took, as actor holds it now: changing the table's columns (canManage).
func reverse(ctx context.Context, t *model.DataTable, target *model.ChangeSet, kind rowLedger.ChangeKind, op uuid.UUID, actor Actor) (*UndoResult, error) {
	if target.Kind == string(rowLedger.ChangeField) && target.Rows > 0 {
		return nil, errFieldUndo
	}
	if target.Rows == 0 { // columns alone, or an undo that put nothing back
		whole, err := model.GetChangeSet(ctx, t.Id, target.ID)
		switch {
		case err != nil:
			return nil, storeFailed("failed to read the change")
		case whole == nil:
			return nil, errNotFound
		}
		if cols := columnsIn(whole.Changes); len(cols) > 0 {
			if !canManage(t, actor) {
				return nil, errForbidden
			}
			if err := columnUndoProblem(cols); err != nil {
				return nil, err
			}
		}
	}
	cs := newChangeSet(ctx, t.Id, actor, kind)
	cs.Operation = op
	done, err := model.ApplyInverse(ctx, t.Id, actor.UserID, target.ID, maxLinks, cs, ruled(t, actor))
	switch {
	case errors.Is(err, model.ErrUndone):
		return nil, errUndoneAlready
	case errors.Is(err, model.ErrTooManyLinks):
		return nil, errTooManyLinks
	case errors.Is(err, sql.ErrNoRows):
		return nil, errNotFound
	case isLocked(err):
		return nil, err
	case err != nil:
		return nil, storeFailed("failed to undo that")
	}
	announce(ctx, t, cs, liveAndHooks)
	if cols := columnsIn(cs.Changes); len(cols) > 0 {
		columnsPutBack(ctx, t.Id, cols)
	}
	tellLinkedLater(ctx, t.Id)
	return &UndoResult{ChangeSet: cs.ID, Reversed: target.ID, Kind: target.Kind, Changes: done.Reversed, Skipped: done.Skipped}, nil
}

// The refusals of an undo of a column linking two tables: its other half
// lives in the other table, and putting this one back alone would leave
// that one pointing at nothing, so it's changed from its menu or the trash.
var (
	errLinkedColumnMade    = fmt.Errorf("This column links two tables: delete it from its menu to undo it")
	errLinkedColumnDeleted = fmt.Errorf("This column links two tables: bring it back from the table's trash")
	errLinkedColumnChanged = fmt.Errorf("This column links two tables: change it back from its menu")
)

// columnUndoProblem is why an undo can't put columns' changes (FieldColumn)
// back: one of a column linking two tables, before or after; nil when it
// can. Pure.
func columnUndoProblem(cols []model.Change) error {
	for _, c := range cols {
		was, now := c.Columns()
		if !linksTables(was) && !linksTables(now) {
			continue
		}
		switch {
		case was == nil || was.Deleted:
			return errLinkedColumnMade
		case now == nil || now.Deleted:
			return errLinkedColumnDeleted
		}
		return errLinkedColumnChanged
	}
	return nil
}

// linksTables is whether a column's state is a relation linking to a
// table (linkOf). Pure.
func linksTables(s *model.ColumnState) bool {
	if s == nil {
		return false
	}
	_, ok := linkOf(&model.Field{Type: s.Type, Config: string(s.Config)})
	return ok
}

// columnsPutBack is what follows columns an undo or a redo put back: the
// table's open views read it again (tellFieldsChanged), and a column whose
// entries the change left needing it has them made again or its places
// moved (reindexColumns), as restoreField and a field's update have.
func columnsPutBack(ctx context.Context, table uuid.UUID, cols []model.Change) {
	tellFieldsChanged(table)
	reindexColumns(ctx, table, cols, "columnsPutBack")
}

// reindexColumns brings the cell index to columns' changes, by what Row
// Query's EntriesAfter says each leaves its entries needing: the columns
// whose entries are made again in one walk of the table's rows (IndexField),
// a choice whose options only moved by its places alone (IndexOptions), and
// nothing for the rest. A failure marks the table's cell index stale. by
// names the caller in the log.
func reindexColumns(ctx context.Context, table uuid.UUID, changes []model.Change, by string) {
	var walk, places []uuid.UUID
	for _, c := range changes {
		switch rowQuery.EntriesAfter(c.Columns()) {
		case rowQuery.MakeEntries:
			walk = append(walk, c.Row)
		case rowQuery.PlaceOptions:
			places = append(places, c.Row)
		}
	}
	failed := func(what string, ids []uuid.UUID, err error) {
		helpers.LogErrorWithContext(ctx, "business/DataTable %s %s %v: %v", by, what, ids, err)
		_ = model.MarkCellIndexStale(ctx, table)
	}
	if len(walk) > 0 {
		if err := rowQuery.IndexField(ctx, table, walk...); err != nil {
			failed("index", walk, err)
		}
	}
	if len(places) > 0 {
		if err := rowQuery.IndexOptions(ctx, table, places...); err != nil {
			failed("options of", places, err)
		}
	}
}

// HistoryChange is one change a change set made to a row: a cell's value
// before and after (as stored: options by label, links to items as {id,
// type}, never an item's title), or the row made, deleted, brought back or
// moved (Event).
type HistoryChange struct {
	Field  string          `json:"field,omitempty"`
	Event  string          `json:"event,omitempty"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

// HistoryItem is one change set in a row's history: who, how, when, and what
// it changed in the row.
type HistoryItem struct {
	ChangeSet uuid.UUID       `json:"change_set"`
	Kind      string          `json:"kind"`
	ActorKind string          `json:"actor_kind"`
	ActorID   *uuid.UUID      `json:"actor_id,omitempty"`
	ActorName string          `json:"actor_name,omitempty"`
	At        time.Time       `json:"at"`
	Undone    bool            `json:"undone,omitempty"`
	Changes   []HistoryChange `json:"changes"`
}

// History is a page of a row's history, newest first.
type History struct {
	Items []HistoryItem `json:"items"`
	More  bool          `json:"more"`
}

// historyPage is how many change sets a page of a row's history holds.
const historyPage = 50

// historyReads is how many pages of change sets a read of a row's history
// goes through for one that shows something: a page whose every change was
// to fields in the trash shows nothing.
const historyReads = 20

// RowHistory is a row's history, newest first, a page at a time (before: the
// last change set of the page before), for someone who may read the table.
// Moves and links are named by event; a link's other rows by id. A field in
// the trash is read by nothing until it's brought back: its changes, to its
// cells or its links, which wait with it (D14), are left out, and so is a
// change set that changed nothing else in the row.
func RowHistory(ctx context.Context, tableId, rowId uuid.UUID, before *uuid.UUID, actor Actor) (*History, error) {
	if _, err := loadViewable(ctx, tableId, actor); err != nil {
		return nil, err
	}
	fields, err := model.ListFields(ctx, tableId)
	if err != nil {
		return nil, storeFailed("failed to load fields")
	}
	live := make(map[string]bool, len(fields))
	for _, f := range fields {
		live[f.Id.String()] = true
	}
	var from uuid.UUID
	if before != nil {
		from = *before
	}
	var entries []model.HistoryEntry
	more := false
	for i := 0; i < historyReads && len(entries) == 0; i++ {
		page, pageMore, err := model.RowHistory(ctx, tableId, rowId, from, historyPage)
		if err != nil {
			return nil, storeFailed("failed to read the row's history")
		}
		more = pageMore
		for _, e := range page {
			if e.Changes = liveChanges(e.Changes, live); len(e.Changes) > 0 {
				entries = append(entries, e)
			}
		}
		if !more || len(page) == 0 {
			break
		}
		from = page[len(page)-1].Set.ID
	}
	var people []uuid.UUID
	for _, e := range entries {
		people = append(people, e.Set.Actor)
	}
	names, _ := model.PeopleNames(ctx, people)
	out := &History{Items: make([]HistoryItem, 0, len(entries)), More: more}
	for _, e := range entries {
		item := HistoryItem{ChangeSet: e.Set.ID, Kind: e.Set.Kind, ActorKind: e.Set.ActorKind, At: e.Set.At,
			Undone: e.Set.UndoneBy != uuid.Nil, Changes: make([]HistoryChange, 0, len(e.Changes))}
		if e.Set.Actor != uuid.Nil {
			a := e.Set.Actor
			item.ActorID, item.ActorName = &a, names[a]
		}
		for _, c := range e.Changes {
			item.Changes = append(item.Changes, historyChange(c))
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// liveChanges is changes without those to fields not in live: a cell's or a
// relation's links. A whole row's and a move stay. Pure.
func liveChanges(changes []model.Change, live map[string]bool) []model.Change {
	out := changes[:0:0]
	for _, c := range changes {
		f := strings.TrimPrefix(c.Field, model.LinksPrefix)
		if f == model.WholeRow || f == model.FieldPosition || live[f] {
			out = append(out, c)
		}
	}
	return out
}

// historyChange is a change as a row's history shows it. Pure.
func historyChange(c model.Change) HistoryChange {
	switch {
	case c.Field == model.WholeRow:
		return HistoryChange{Event: c.RowEvent()}
	case c.Field == model.FieldPosition:
		return HistoryChange{Event: "moved"}
	case len(c.Field) > len(model.LinksPrefix) && c.Field[:len(model.LinksPrefix)] == model.LinksPrefix:
		var lc struct {
			Add    []struct{ From, To uuid.UUID } `json:"add"`
			Remove []struct{ From, To uuid.UUID } `json:"remove"`
		}
		_ = json.Unmarshal(c.After, &lc)
		return HistoryChange{Field: c.Field[len(model.LinksPrefix):], Event: "links",
			After: asRaw(map[string]int{"linked": len(lc.Add), "unlinked": len(lc.Remove)})}
	}
	return HistoryChange{Field: c.Field, Before: c.Before, After: c.After}
}

func asRaw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// TrashRow is a row in its table's trash: its cells as it was deleted, who
// deleted it, and when.
type TrashRow struct {
	ID            uuid.UUID       `json:"id"`
	Values        json.RawMessage `json:"values"`
	RowNo         int64           `json:"row_no,omitempty"`
	DeletedAt     time.Time       `json:"deleted_at"`
	DeletedBy     *uuid.UUID      `json:"deleted_by,omitempty"`
	DeletedByName string          `json:"deleted_by_name,omitempty"`
}

// TrashField is a field in its table's trash.
type TrashField struct {
	Field         *model.Field `json:"field"`
	DeletedBy     *uuid.UUID   `json:"deleted_by,omitempty"`
	DeletedByName string       `json:"deleted_by_name,omitempty"`
}

// Trash is a table's trash: its deleted rows, newest first, a page at a
// time; and its deleted fields, for someone who can change it.
type Trash struct {
	Rows   []TrashRow   `json:"rows"`
	More   bool         `json:"more"`
	Fields []TrashField `json:"fields"`
	// Views are its deleted views that actor may change: their own, and
	// shared ones when they manage it (viewToChange's rule).
	Views []*model.View `json:"views"`
}

// trashPage is how many rows a page of a table's trash holds.
const trashPage = 100

// TableTrash is a table's trash for actor, who may read it: its deleted rows
// (anyone who may write its rows may bring one back), and its deleted fields
// when actor can change the table.
func TableTrash(ctx context.Context, tableId uuid.UUID, before *uuid.UUID, actor Actor) (*Trash, error) {
	t, err := loadViewable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	var from uuid.UUID
	if before != nil {
		from = *before
	}
	rows, more, err := model.TrashedRows(ctx, tableId, from, trashPage)
	if err != nil {
		return nil, errRowsUnavailable
	}
	// A deleted row shows the cells of the fields that are live, as every read
	// does (keepCells): a field in the trash keeps its cells for its restore,
	// and nothing reads them meanwhile.
	liveFields, err := model.ListFields(ctx, tableId)
	if err != nil {
		return nil, storeFailed("failed to load fields")
	}
	live := make(map[string]bool, len(liveFields))
	for _, f := range liveFields {
		live[f.Id.String()] = true
	}
	out := &Trash{Rows: make([]TrashRow, 0, len(rows)), More: more, Fields: []TrashField{}}
	var people []uuid.UUID
	for _, r := range rows {
		if r.DeletedBy != nil {
			people = append(people, *r.DeletedBy)
		}
	}
	var fields []model.TrashedField
	if canManage(t, actor) {
		if fields, err = model.TrashedFields(ctx, tableId, trashPage); err != nil {
			return nil, storeFailed("failed to read the trash")
		}
		for _, f := range fields {
			if f.DeletedBy != nil {
				people = append(people, *f.DeletedBy)
			}
		}
	}
	views, err := model.TrashedViews(ctx, tableId, actor.UserID, trashPage)
	if err != nil {
		return nil, storeFailed("failed to read the trash")
	}
	out.Views = make([]*model.View, 0, len(views))
	for _, v := range views {
		if v.Owner != nil || canManage(t, actor) {
			out.Views = append(out.Views, v)
		}
	}
	names, _ := model.PeopleNames(ctx, people)
	for _, r := range rows {
		item := TrashRow{ID: r.ID, Values: json.RawMessage(keepCells(r.Values, live)), RowNo: r.RowNo, DeletedAt: r.DeletedAt, DeletedBy: r.DeletedBy}
		if r.DeletedBy != nil {
			item.DeletedByName = names[*r.DeletedBy]
		}
		out.Rows = append(out.Rows, item)
	}
	for _, f := range fields {
		item := TrashField{Field: f.Field, DeletedBy: f.DeletedBy}
		if f.DeletedBy != nil {
			item.DeletedByName = names[*f.DeletedBy]
		}
		out.Fields = append(out.Fields, item)
	}
	return out, nil
}

// RestoreInput names what to bring back from a table's trash.
type RestoreInput struct {
	Rows   []uuid.UUID `json:"rows"`
	Fields []uuid.UUID `json:"fields"`
	Views  []uuid.UUID `json:"views"`
}

// RestoreResult is what a restore brought back.
type RestoreResult struct {
	ChangeSet uuid.UUID   `json:"change_set,omitempty"`
	Rows      []uuid.UUID `json:"rows"`
	Fields    []uuid.UUID `json:"fields"`
	Views     []uuid.UUID `json:"views"`
}

// RestoreFromTrash brings rows back from a table's trash (actor may write its
// rows), with their cells, places and the links their delete took whose other
// row is live, in one change set; and fields (actor can change the table),
// with their cells and links, which never left.
func RestoreFromTrash(ctx context.Context, tableId uuid.UUID, in RestoreInput, actor Actor) (*RestoreResult, error) {
	if len(in.Views) > maxBatch {
		return nil, badInput("Bring back at most %d views at a time", maxBatch)
	}
	// Views alone are the view rule's (restoreViews): whoever opens the table
	// brings back their own. Rows and fields need a writer, as before.
	if len(in.Rows) == 0 && len(in.Fields) == 0 {
		return restoreViews(ctx, tableId, in.Views, actor)
	}
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	if len(in.Rows) > maxBatch {
		return nil, badInput("Bring back at most %d rows at a time", maxBatch)
	}
	if len(in.Fields) > 0 && !canManage(t, actor) {
		return nil, errForbidden
	}
	out := &RestoreResult{Rows: []uuid.UUID{}, Fields: []uuid.UUID{}, Views: []uuid.UUID{}}
	for _, id := range in.Fields {
		if err := restoreField(ctx, t, id, actor); err != nil {
			return nil, err
		}
		out.Fields = append(out.Fields, id)
	}
	if len(in.Fields) > 0 {
		tellFieldsChanged(tableId)
	}
	if err := restoreViewsOf(ctx, t, in.Views, actor); err != nil {
		return nil, err
	}
	out.Views = append(out.Views, in.Views...)
	if len(in.Rows) > 0 {
		cs := newChangeSet(ctx, tableId, actor, rowLedger.ChangeRestore)
		if err := model.RestoreRows(ctx, tableId, actor.UserID, in.Rows, maxLinks, cs, ruled(t, actor)); err != nil {
			return nil, batchErr(err)
		}
		out.ChangeSet, out.Rows = cs.ID, in.Rows
		announce(ctx, t, cs, liveAndHooks)
		tellLinkedLater(ctx, tableId)
	}
	return out, nil
}

// restoreViews brings views alone back from a table's trash, for whoever
// opens the table, by restoreViewsOf's rule.
func restoreViews(ctx context.Context, tableId uuid.UUID, ids []uuid.UUID, actor Actor) (*RestoreResult, error) {
	if len(ids) == 0 {
		return nil, badInput("name the rows, fields or views to bring back")
	}
	t, err := loadViewable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	if err := restoreViewsOf(ctx, t, ids, actor); err != nil {
		return nil, err
	}
	return &RestoreResult{Rows: []uuid.UUID{}, Fields: []uuid.UUID{}, Views: append([]uuid.UUID{}, ids...)}, nil
}

// restoreViewsOf brings views back from table t's trash by the rule their
// delete had (changeable): one of actor's own, or a shared one when they
// manage the table. Another person's own view is never theirs to see, so it
// isn't found. The views are read at once and checked whole, then brought
// back in one write, so none comes back unless each may.
func restoreViewsOf(ctx context.Context, t *model.DataTable, ids []uuid.UUID, actor Actor) error {
	if len(ids) == 0 {
		return nil
	}
	trashed, err := model.TrashedViewsByIDs(ctx, t.Id, ids)
	if err != nil {
		return errViewsUnavailable
	}
	byID := make(map[uuid.UUID]*model.View, len(trashed))
	for _, v := range trashed {
		byID[v.Id] = v
	}
	for _, id := range ids {
		if _, err := changeable(t, byID[id], actor); err != nil {
			return err
		}
	}
	switch n, err := model.RestoreViews(ctx, t.Id, ids); {
	case err != nil:
		return errViewsUnavailable
	case n < int64(len(byID)):
		return errViewNotFound // another call brought one back first
	}
	return nil
}

// restoreField brings a field of t back from the trash, in one transaction:
// with the field showing its links from the other table when it's a relation
// field that has one, or, for the field showing another's links, only while
// that one is there, which shows its links again.
func restoreField(ctx context.Context, t *model.DataTable, id uuid.UUID, actor Actor) error {
	f, err := model.GetTrashedField(ctx, t.Id, id)
	if err != nil {
		return storeFailed("failed to read the trash")
	}
	if f == nil {
		return fmt.Errorf("That field isn't in this table's trash")
	}
	both := []*model.Field{f}
	l, _ := linkOf(f)
	if l.inverseOf == "" {
		if other, err := uuid.Parse(l.inverse); err == nil {
			if g, err := model.GetTrashedField(ctx, l.table, other); err == nil && g != nil {
				both = append(both, g)
			}
		}
	}
	// The column brought back is a change set of its own (the row ledger),
	// so an undo pressed next sends it back to the trash (V-455).
	cs := newChangeSet(ctx, t.Id, actor, rowLedger.ChangeRestore)
	if err := columnWrite(ctx, t, actor, []uuid.UUID{f.Id}, cs, "failed to bring the field back", func(ctx context.Context) error {
		if l.inverseOf == "" {
			if err := model.RestoreFields(ctx, both...); err != nil {
				return storeFailed("failed to bring the field back")
			}
			return nil
		}
		owner, ok := l.linkField()
		var err error
		if ok {
			err = model.RestoreShowingField(ctx, f, owner, l.table)
		}
		switch {
		case !ok || errors.Is(err, model.ErrRelationGone):
			return fmt.Errorf("Bring back the field %q shows links of first", f.Name)
		case err != nil:
			return storeFailed("failed to bring the field back")
		}
		return nil
	}); err != nil {
		return err
	}
	pgexec.AfterCommit(ctx, func(ctx context.Context) { announce(ctx, t, cs, hooksOnly) })
	// Rows made while it was in the trash have no entry of it yet.
	for _, g := range both {
		if err := rowQuery.IndexField(ctx, g.TableId, g.Id); err != nil {
			helpers.LogErrorWithContext(ctx, "business/DataTable restoreField index %s: %v", g.Id, err)
			_ = model.MarkCellIndexStale(ctx, g.TableId)
		}
	}
	for _, g := range both[1:] {
		tellFieldsChanged(g.TableId)
	}
	if l.inverseOf != "" {
		// The relation there says where its links show again.
		tellFieldsChanged(l.table)
	}
	return nil
}

// TrashTable is a deleted table, as the tables' trash lists it.
type TrashTable struct {
	Table         *model.DataTable `json:"table"`
	DeletedBy     *uuid.UUID       `json:"deleted_by,omitempty"`
	DeletedByName string           `json:"deleted_by_name,omitempty"`
}

// TablesTrash is the deleted tables actor may bring back: their own, or every
// one for an admin, newest first.
func TablesTrash(ctx context.Context, actor Actor) ([]TrashTable, error) {
	tables, by, err := model.DeletedTables(ctx, actor.UserID, actor.IsAdmin, trashPage)
	if err != nil {
		return nil, storeFailed("failed to read the trash")
	}
	var people []uuid.UUID
	for _, id := range by {
		people = append(people, id)
	}
	names, _ := model.PeopleNames(ctx, people)
	out := make([]TrashTable, 0, len(tables))
	for _, t := range tables {
		item := TrashTable{Table: t}
		if who, ok := by[t.Id]; ok {
			w := who
			item.DeletedBy, item.DeletedByName = &w, names[who]
		}
		out = append(out, item)
	}
	return out, nil
}

// errBaseDeleted is a table in the trash whose base was deleted since: it
// comes back only into a base its restorer picks (409, code base_deleted),
// never into another one unasked (the Tables base would show it to the
// workspace). Its answers say BaseDeletedWords.
var errBaseDeleted = errors.New("tables: the table's base was deleted")

// BaseDeletedWords is what a restore refused for errBaseDeleted tells the
// person, in the app's 409 (the ledger's writeErr) and the API's 400
// (apiErr) alike: the answer's words, never the error's.
const BaseDeletedWords = "Its base was deleted. Pick a base to restore it into."

// IsBaseDeleted is errBaseDeleted.
func IsBaseDeleted(err error) bool { return errors.Is(err, errBaseDeleted) }

// RestoreTable brings a deleted table back into its base, for its creator or
// an admin: errBaseDeleted when that base was deleted (RestoreTableInto).
func RestoreTable(ctx context.Context, id uuid.UUID, actor Actor) (*model.DataTable, error) {
	return RestoreTableInto(ctx, id, uuid.Nil, actor)
}

// RestoreTableInto is RestoreTable into base into when one is named
// (uuid.Nil: its own): a base the restorer may add to (BaseToAdd's rule),
// held while the table comes back, so a delete of it waits and then counts
// the table.
func RestoreTableInto(ctx context.Context, id, into uuid.UUID, actor Actor) (*model.DataTable, error) {
	t, err := model.GetDeletedTable(ctx, id)
	if err != nil {
		return nil, storeFailed("failed to read the trash")
	}
	if t == nil {
		return nil, errNotFound
	}
	if !canManage(t, actor) {
		return nil, errForbidden
	}
	base := t.BaseID
	if into != uuid.Nil {
		base, err = BaseToAdd(ctx, into, actor)
	} else {
		err = roomIn(ctx, base)
	}
	if err != nil {
		return nil, err
	}
	done, err := model.RestoreTableInto(ctx, id, base)
	if err != nil {
		return nil, storeFailed("failed to restore the table")
	}
	if !done {
		b, err := baseModel.Get(ctx, base)
		switch {
		case err != nil:
			return nil, storeFailed("failed to load the base")
		case b == nil && into == uuid.Nil:
			return nil, errBaseDeleted
		case b == nil:
			return nil, errBaseGone
		}
		return nil, errNotFound
	}
	if t, err = model.GetTableByID(ctx, id); err != nil || t == nil {
		return nil, storeFailed("failed to read the table")
	}
	pgexec.AfterCommit(ctx, func(ctx context.Context) { tellLinkedLater(ctx, id) })
	// Its entry and its rows' come back to search.
	TableSearchChanged(ctx, id)
	return t, nil
}
