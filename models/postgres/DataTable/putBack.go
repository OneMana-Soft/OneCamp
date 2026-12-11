package models

// Putting rows back from the row ledger (business/DataTable putBack.go): the
// reads of what changed after a point, and a batch's writes, each a fixed
// number of statements however many rows the batch holds (the query text is
// tableDomain's).

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func scanChange(r pgexec.Row) (Change, error) {
	var c Change
	var before, after []byte
	err := r.Scan(&c.Row, &c.Field, &before, &after)
	c.Before, c.After = rawOrNil(before), rawOrNil(after)
	return c, err
}

func rawOrNil(b []byte) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	return json.RawMessage(b)
}

// CountSince counts what changed in table's rows after at, bounded: the
// changes up to maxChanges+1, and the rows among them up to maxRows+1.
func CountSince(ctx context.Context, table uuid.UUID, at time.Time, maxChanges, maxRows int) (changes, rows int, err error) {
	type counts struct{ changes, rows int }
	got, _, err := pgexec.QueryOne(ctx, tableDomain.PutBackCountSQL, func(r pgexec.Row) (c counts, err error) {
		err = r.Scan(&c.changes, &c.rows)
		return c, err
	}, table, at, maxChanges+1, maxRows+1)
	return got.changes, got.rows, err
}

// ChangesSince is every change to table's rows after at, earliest first, at
// most limit.
func ChangesSince(ctx context.Context, table uuid.UUID, at time.Time, limit int) ([]Change, error) {
	return pgexec.Query(ctx, tableDomain.PutBackChangesSQL, scanChange, table, at, limit)
}

// RowChangesSince is row's changes from change set set on: set's own (none
// when set isn't in the row's history), then every later one, earliest
// first, at most limit in all.
func RowChangesSince(ctx context.Context, table, row, set uuid.UUID, limit int) (own, after []Change, err error) {
	type flagged struct {
		own bool
		c   Change
	}
	got, err := pgexec.Query(ctx, tableDomain.PutBackRowChangesSQL, func(r pgexec.Row) (f flagged, err error) {
		var before, after []byte
		err = r.Scan(&f.own, &f.c.Field, &before, &after)
		f.c.Row, f.c.Before, f.c.After = row, rawOrNil(before), rawOrNil(after)
		return f, err
	}, table, row, set, limit)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range got {
		if f.own {
			own = append(own, f.c)
		} else {
			after = append(after, f.c)
		}
	}
	return own, after, nil
}

// RowNow is a row as a put back's preview compares with it.
type RowNow struct {
	Values  map[string]json.RawMessage
	Deleted bool
	Key     string
}

// RowsNow is table's rows ids as they are now, in one read.
func RowsNow(ctx context.Context, table uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]RowNow, error) {
	type one struct {
		id  uuid.UUID
		row RowNow
	}
	got, err := pgexec.Query(ctx, tableDomain.PutBackRowsNowSQL, func(r pgexec.Row) (o one, err error) {
		var values []byte
		if err = r.Scan(&o.id, &values, &o.row.Deleted, &o.row.Key); err == nil {
			_ = json.Unmarshal(values, &o.row.Values)
		}
		return o, err
	}, table, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]RowNow, len(got))
	for _, o := range got {
		out[o.id] = o.row
	}
	return out, nil
}

// LinkChangesOf is each "#links:" change's links made and taken away, through
// the field that holds them, by the change's place in changes; any other
// change has no entry. Read once for a whole history, before it's walked.
// Pure.
func LinkChangesOf(changes []Change) map[int]FieldLinks {
	out := map[int]FieldLinks{}
	for i, c := range changes {
		var lc linkChange
		if len(c.Field) <= len(LinksPrefix) || c.Field[:len(LinksPrefix)] != LinksPrefix || json.Unmarshal(c.After, &lc) != nil {
			continue
		}
		fl := FieldLinks{Field: lc.Field}
		for _, l := range lc.Add {
			fl.Add = append(fl.Add, Link{From: l.From, To: l.To})
		}
		for _, l := range lc.Remove {
			fl.Remove = append(fl.Remove, Link{From: l.From, To: l.To})
		}
		out[i] = fl
	}
	return out
}

// LinkKey is one link: its field and its two rows.
type LinkKey struct {
	Field uuid.UUID
	Link
}

// LinkSaid is the row and the "#links:" field whose history says a link's
// change.
type LinkSaid struct {
	Row   uuid.UUID
	Field string
}

// PutBackChunk is one batch of a put back: rows to bring back from the trash
// and to send there, each row's cells to set (a JSON object; null for no
// cell), rows' places, and the links to take away and to make again, each
// said in the history of the row and field Said names.
type PutBackChunk struct {
	Back, Gone []uuid.UUID
	Cells      []CellsPatch
	Keys       map[uuid.UUID]string
	Links      []FieldLinks
	Said       map[LinkKey]LinkSaid
}

// PutBackDone is what a batch of a put back changed.
type PutBackDone struct {
	Back, Gone, Cells, Moved, Links int
}

// ApplyPutBackBatches writes a put back's batches one after another, each
// through ApplyPutBack in its own transaction and its own change set (from
// newSet), and hands each to stored once it has committed, with what it did.
// A batch is up to maxBatch rows and a fixed number of statements, so this
// goes round once a batch (20 at most at the put back's 20,000-change cap),
// never once a row: the store sizes a big write's transactions, as ledgerTx
// sizes their timeouts. A batch that fails stops it; those before it stay
// written (and were handed over), and one Undo of their operation takes them
// back.
func ApplyPutBackBatches(ctx context.Context, table, by uuid.UUID, chunks []PutBackChunk, aiFields []string, maxBytes, maxPerRow int, newSet func() *ChangeSet, committing Committing, stored func(*ChangeSet, PutBackDone)) error {
	for _, chunk := range chunks {
		cs := newSet()
		done, err := ApplyPutBack(ctx, table, by, chunk, aiFields, maxBytes, maxPerRow, cs, committing)
		if err != nil {
			return err
		}
		stored(cs, done)
	}
	return nil
}

// ApplyPutBack writes one batch of a put back in one transaction and one
// change set (cs): rows back from the trash with the links their delete took,
// then rows to the trash (soft), then cells, places and links, each step one
// statement for the batch (links, one or two a field). Only what differs from
// now is written, so running it again writes nothing more.
func ApplyPutBack(ctx context.Context, table, by uuid.UUID, chunk PutBackChunk, aiFields []string, maxBytes, maxPerRow int, cs *ChangeSet, committing Committing) (PutBackDone, error) {
	var done PutBackDone
	rows := len(chunk.Back) + len(chunk.Gone) + len(chunk.Cells) + len(chunk.Keys) + len(chunk.Links)
	err := ledgerTx(ctx, rows, cs, committing, func(ctx context.Context, tx *sql.Tx) error {
		if len(chunk.Back) > 0 {
			links, err := lastLinks(ctx, tx, chunk.Back)
			if err != nil {
				return err
			}
			back, err := restoreRows(ctx, tx, table, by, chunk.Back, nil, links, maxPerRow, cs)
			if err != nil {
				return err
			}
			done.Back = len(back)
		}
		if len(chunk.Gone) > 0 {
			gone, err := deleteRowsAt(ctx, tx, table, by, chunk.Gone, nil, 0, cs)
			if err != nil {
				return err
			}
			done.Gone = len(gone)
		}
		var err error
		if done.Cells, err = putBackCells(ctx, tx, table, by, chunk.Cells, aiFields, maxBytes, cs); err != nil {
			return err
		}
		if done.Moved, err = putBackKeys(ctx, tx, table, by, chunk.Keys, cs); err != nil {
			return err
		}
		done.Links, err = putBackLinks(ctx, tx, chunk.Links, chunk.Said, maxPerRow, cs)
		return err
	})
	return done, err
}

// putBackCells sets each patch's cells in its row, in one statement, adding
// the cells it changed to cs, and says how many.
func putBackCells(ctx context.Context, tx *sql.Tx, table, by uuid.UUID, patches []CellsPatch, aiFields []string, maxBytes int, cs *ChangeSet) (int, error) {
	if len(patches) == 0 {
		return 0, nil
	}
	ids := make([]uuid.UUID, len(patches))
	cells := make([]string, len(patches))
	for i, p := range patches {
		ids[i], cells[i] = p.Row, emptyIfBlank(p.Cells)
	}
	got, err := pgexec.Query(pgexec.WithTx(ctx, tx), tableDomain.PutBackCellsSQL, scanWasNow, table, ids, pq.Array(cells), nullUUID(by), pq.Array(aiFields), AIKeptKey, maxBytes)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, w := range got {
		changed := cellChanges(w.id, w.was, w.now)
		n += len(changed)
		cs.Changes = append(cs.Changes, changed...)
	}
	return n, nil
}

// wasNow is a row a put back's write changed: what it held and holds now.
type wasNow struct {
	id       uuid.UUID
	was, now string
}

// scanWasNow reads a put back write's (id, was, now) row.
func scanWasNow(r pgexec.Row) (w wasNow, err error) {
	err = r.Scan(&w.id, &w.was, &w.now)
	return w, err
}

// putBackKeys gives rows their places, in one statement, adding a
// FieldPosition change for each it moved to cs, and says how many.
func putBackKeys(ctx context.Context, tx *sql.Tx, table, by uuid.UUID, keys map[uuid.UUID]string, cs *ChangeSet) (int, error) {
	if len(keys) == 0 {
		return 0, nil
	}
	ids := make([]uuid.UUID, 0, len(keys))
	to := make([]string, 0, len(keys))
	for id, k := range keys {
		ids, to = append(ids, id), append(to, k)
	}
	got, err := pgexec.Query(pgexec.WithTx(ctx, tx), tableDomain.PutBackKeysSQL, scanWasNow, table, ids, pq.Array(to), nullUUID(by))
	if err != nil {
		return 0, err
	}
	for _, w := range got {
		var before json.RawMessage
		if w.was != "" {
			before = asJSON(w.was)
		}
		cs.Changes = append(cs.Changes, Change{Row: w.id, Field: FieldPosition, Before: before, After: asJSON(w.now)})
	}
	return len(got), nil
}

// putBackLinks takes away the links each field's change removes and makes
// those it adds where both rows are live: the rows locked once, one delete a
// field, and changeLinksMade's statements. Each link changed is said, in cs,
// in the history of the row and field said names (its From row and field
// when it names none), and it says how many links it changed.
func putBackLinks(ctx context.Context, tx *sql.Tx, links []FieldLinks, said map[LinkKey]LinkSaid, maxPerRow int, cs *ChangeSet) (int, error) {
	if len(links) == 0 {
		return 0, nil
	}
	live, err := lockLinked(ctx, tx, links)
	if err != nil {
		return 0, err
	}
	var gone []storedLink
	adds := make([]FieldLinks, 0, len(links))
	for _, fl := range links {
		g, err := removeLinks(ctx, tx, fl)
		if err != nil {
			return 0, err
		}
		gone = append(gone, g...)
		if len(fl.Add) > 0 {
			adds = append(adds, FieldLinks{Field: fl.Field, Add: fl.Add})
		}
	}
	made, err := changeLinksMade(ctx, tx, adds, live, maxPerRow)
	if err != nil {
		return 0, err
	}
	byRow := map[LinkSaid]*linkChange{}
	var order []LinkSaid
	note := func(l storedLink) *linkChange {
		at, ok := said[LinkKey{Field: l.Field, Link: Link{From: l.From, To: l.To}}]
		if !ok {
			at = LinkSaid{Row: l.From, Field: LinksPrefix + l.Field.String()}
		}
		lc := byRow[at]
		if lc == nil {
			lc = &linkChange{Field: l.Field}
			byRow[at] = lc
			order = append(order, at)
		}
		return lc
	}
	for _, l := range gone {
		lc := note(l)
		lc.Remove = append(lc.Remove, l)
	}
	for _, l := range made {
		lc := note(l)
		lc.Add = append(lc.Add, l)
	}
	for _, at := range order {
		cs.Changes = append(cs.Changes, Change{Row: at.Row, Field: at.Field, After: asJSON(*byRow[at])})
	}
	return len(gone) + len(made), nil
}
