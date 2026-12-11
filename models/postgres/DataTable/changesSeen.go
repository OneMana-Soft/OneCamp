package models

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

// What changed in a table since a person last looked (claude-sheets-02,
// migration 636). Each statement here is one of domain/DataTable
// changesSeen.go.

// ChangesAsked is whose changes-since read of which table, and what it
// counts: the person, the window their seen point never goes back past, the
// kinds of change that are marked and the fields the table has now (by id).
type ChangesAsked struct {
	Table, User uuid.UUID
	Window      time.Duration
	Kinds, Live []string
}

func (a ChangesAsked) args() []any {
	return []any{a.Table, a.User, int(a.Window / time.Second), pq.Array(a.Kinds), pq.Array(a.Live)}
}

// UnseenChange is one change made since a person's seen point: its change
// set's who, how and when, and the change (a cell's before and after as
// stored, a whole row's, or a relation's links).
type UnseenChange struct {
	Set       uuid.UUID
	Actor     uuid.UUID
	ActorKind string
	Kind      string
	At        time.Time
	Seq       int
	Row       uuid.UUID
	Field     string
	Before    json.RawMessage
	After     json.RawMessage
}

// ChangeMark is a cell to mark: its row and field (” for the whole row, or
// '#links:' and a relation field's id), and the latest change to it, by whom
// and how.
type ChangeMark struct {
	Row       uuid.UUID
	Field     string
	Actor     uuid.UUID
	ActorKind string
	At        time.Time
}

// ChangesUnseen is a page of the changes made since a's seen point, newest
// first, at most limit; after (a change set and its seq), when set, is the
// last change of the page before.
func ChangesUnseen(ctx context.Context, a ChangesAsked, limit int, afterSet uuid.UUID, afterSeq int) ([]UnseenChange, error) {
	args := append(a.args(), limit, nullUUID(afterSet), afterSeq)
	return pgexec.Query(ctx, tableDomain.ChangesUnseenSQL, func(r pgexec.Row) (UnseenChange, error) {
		var c UnseenChange
		var actor uuid.NullUUID
		var before, after []byte
		err := r.Scan(&c.Set, &actor, &c.ActorKind, &c.Kind, &c.At, &c.Seq, &c.Row, &c.Field, &before, &after)
		c.Actor = actor.UUID
		if len(before) > 0 {
			c.Before = json.RawMessage(before)
		}
		if len(after) > 0 {
			c.After = json.RawMessage(after)
		}
		return c, err
	}, args...)
}

// ChangesUnseenCount is a's seen point and how many changes ChangesUnseen
// would list, counted no further than max.
func ChangesUnseenCount(ctx context.Context, a ChangesAsked, max int) (time.Time, int, error) {
	type counted struct {
		since time.Time
		n     int
	}
	got, _, err := pgexec.QueryOne(ctx, tableDomain.ChangesUnseenCountSQL, func(r pgexec.Row) (c counted, err error) {
		var since sql.NullTime
		err = r.Scan(&since, &c.n)
		c.since = since.Time
		return c, err
	}, append(a.args(), max)...)
	return got.since, got.n, err
}

// ChangeMarks is the cells to mark among rows: each cell's latest change
// since a's seen point, when a marked kind made it. One statement.
func ChangeMarks(ctx context.Context, a ChangesAsked, rows []uuid.UUID) ([]ChangeMark, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	return pgexec.Query(ctx, tableDomain.ChangeMarksSQL, func(r pgexec.Row) (ChangeMark, error) {
		var m ChangeMark
		var actor uuid.NullUUID
		err := r.Scan(&m.Row, &m.Field, &actor, &m.ActorKind, &m.At)
		m.Actor = actor.UUID
		return m, err
	}, append(a.args(), rows)...)
}

// MarkChangesSeen moves user's seen point on table to the time of change set
// upto, the newest change they were shown, never past now and never back,
// and answers the point as it is; found is false, and nothing moved, when
// upto isn't one of table's change sets.
func MarkChangesSeen(ctx context.Context, table, user, upto uuid.UUID) (seen time.Time, found bool, err error) {
	return pgexec.QueryOne(ctx, tableDomain.ChangesSeenSQL, func(r pgexec.Row) (t time.Time, err error) {
		err = r.Scan(&t)
		return t, err
	}, table, user, upto)
}
