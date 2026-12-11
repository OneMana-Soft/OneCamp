package business

// What changed in a table since you last looked (claude-sheets-02): the cells
// OneCamp's AI, an agent or an automation changed (rowLedger.MarkedKinds) are
// marked on the grid until the person has seen them, and "Changes since you
// looked" lists them, newest first, with who, how, and each value before and
// after. Read from the row ledger as it stands (models/postgres/DataTable
// changesSeen.go, the statements domain/DataTable changesSeen.go): nothing is
// copied when a change is written.
//
// WHO. Whoever may open the table reads both (loadViewable: a private table's
// creator and the admins; a workspace table's members), and only the changes
// to fields it has now: a field in the trash shows nothing, as a row's
// history leaves it out. Each person has their own seen point, which only
// they move, on a table they may open, and never back.

import (
	"context"
	"strings"
	"time"

	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

const (
	// changesWindow is the furthest back a seen point goes: a person who has
	// never looked, or not for longer, sees what changed in this window.
	changesWindow = 14 * 24 * time.Hour
	// changesPage is how many changes a page of the list holds.
	changesPage = 50
	// changesCounted is the most changes the list counts; past it, it says
	// "over" (CountOver).
	changesCounted = 1000
	// marksRows is the most rows one read of marks asks about: the rows a
	// page shows.
	marksRows = 500
)

var errMarksTooMany = badInput("Ask about %d rows or fewer at once", marksRows)

// errSeenNoChange is a seen point asked for without the change it goes up
// to, or with a change the table hasn't: a point is moved to the newest
// change the person was shown, never to the moment they clicked.
var errSeenNoChange = badInput("Say the newest change you've seen in this table")

// UnseenItem is one change made since the reader last looked: its change
// set's who, how and when, its row, and the change as a row's history says it
// (a cell's value before and after, or the row made, deleted or brought back,
// or its links).
type UnseenItem struct {
	ChangeSet uuid.UUID     `json:"change_set"`
	Seq       int           `json:"seq"`
	Kind      string        `json:"kind"`
	ActorKind string        `json:"actor_kind"`
	ActorID   *uuid.UUID    `json:"actor_id,omitempty"`
	ActorName string        `json:"actor_name,omitempty"`
	At        time.Time     `json:"at"`
	Row       uuid.UUID     `json:"row_id"`
	Change    HistoryChange `json:"change"`
}

// Unseen is a page of what changed since the reader last looked. The first
// page also says since when, and how many changes there are in all (at most
// changesCounted, CountOver past it).
type Unseen struct {
	Since     *time.Time   `json:"since,omitempty"`
	Count     *int         `json:"count,omitempty"`
	CountOver bool         `json:"count_over,omitempty"`
	Items     []UnseenItem `json:"items"`
	More      bool         `json:"more"`
}

// UnseenAfter is where a page of the list starts: after this change.
type UnseenAfter struct {
	ChangeSet uuid.UUID
	Seq       int
}

// ChangeMark is a cell the grid marks: its row and field (none: the whole
// row, made or brought back), and who changed it last, how and when.
type ChangeMark struct {
	Row       uuid.UUID  `json:"row_id"`
	Field     string     `json:"field,omitempty"`
	ActorKind string     `json:"actor_kind"`
	ActorID   *uuid.UUID `json:"actor_id,omitempty"`
	ActorName string     `json:"actor_name,omitempty"`
	At        time.Time  `json:"at"`
}

// changesAsked is actor's read of what changed in table: refused unless they
// may open it, and over the fields it has now.
func changesAsked(ctx context.Context, tableId uuid.UUID, actor Actor) (model.ChangesAsked, error) {
	if actor.UserID == uuid.Nil {
		return model.ChangesAsked{}, errForbidden
	}
	if _, err := loadViewable(ctx, tableId, actor); err != nil {
		return model.ChangesAsked{}, err
	}
	fields, err := model.ListFields(ctx, tableId)
	if err != nil {
		return model.ChangesAsked{}, storeFailed("failed to load fields")
	}
	live := make([]string, 0, len(fields))
	for _, f := range fields {
		live = append(live, f.Id.String())
	}
	kinds := make([]string, len(rowLedger.MarkedKinds))
	for i, k := range rowLedger.MarkedKinds {
		kinds[i] = string(k)
	}
	return model.ChangesAsked{Table: tableId, User: actor.UserID, Window: changesWindow, Kinds: kinds, Live: live}, nil
}

// ChangesUnseen is a page of what OneCamp's AI, agents and automations
// changed in a table since actor last looked, newest first (after: the last
// change of the page before).
func ChangesUnseen(ctx context.Context, tableId uuid.UUID, after *UnseenAfter, actor Actor) (*Unseen, error) {
	asked, err := changesAsked(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	out := &Unseen{Items: []UnseenItem{}}
	var afterSet uuid.UUID
	afterSeq := 0
	if after == nil {
		if err := countUnseen(ctx, asked, out); err != nil {
			return nil, err
		}
	} else {
		afterSet, afterSeq = after.ChangeSet, after.Seq
	}
	page, err := model.ChangesUnseen(ctx, asked, changesPage+1, afterSet, afterSeq)
	if err != nil {
		return nil, storeFailed("failed to read what changed")
	}
	if out.More = len(page) > changesPage; out.More {
		page = page[:changesPage]
	}
	people := make([]uuid.UUID, 0, len(page))
	for _, c := range page {
		people = append(people, c.Actor)
	}
	names, _ := model.PeopleNames(ctx, people)
	for _, c := range page {
		item := UnseenItem{ChangeSet: c.Set, Seq: c.Seq, Kind: c.Kind, ActorKind: c.ActorKind, At: c.At, Row: c.Row,
			Change: historyChange(model.Change{Row: c.Row, Field: c.Field, Before: c.Before, After: c.After})}
		item.ActorID, item.ActorName = who(c.Actor, names)
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// ChangesUnseenCount is the first page's seen point and count without its
// changes (Items empty): what the header's count needs on each open of the
// table, without the list's read of a page with its values and names.
func ChangesUnseenCount(ctx context.Context, tableId uuid.UUID, actor Actor) (*Unseen, error) {
	asked, err := changesAsked(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	out := &Unseen{Items: []UnseenItem{}}
	if err := countUnseen(ctx, asked, out); err != nil {
		return nil, err
	}
	return out, nil
}

// countUnseen sets out's seen point and how many changes there are since it
// (at most changesCounted, CountOver past it).
func countUnseen(ctx context.Context, asked model.ChangesAsked, out *Unseen) error {
	since, n, err := model.ChangesUnseenCount(ctx, asked, changesCounted+1)
	if err != nil {
		return storeFailed("failed to count what changed")
	}
	out.Since, out.CountOver = &since, n > changesCounted
	n = min(n, changesCounted)
	out.Count = &n
	return nil
}

// ChangeMarks is the cells among rows (the rows a page shows, at most
// marksRows) that OneCamp's AI, an agent or an automation changed since actor
// last looked, and a person hasn't changed since: one read for them all. A
// relation's links mark its field's cell.
func ChangeMarks(ctx context.Context, tableId uuid.UUID, rows []uuid.UUID, actor Actor) ([]ChangeMark, error) {
	if len(rows) > marksRows {
		return nil, errMarksTooMany
	}
	asked, err := changesAsked(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	got, err := model.ChangeMarks(ctx, asked, rows)
	if err != nil {
		return nil, storeFailed("failed to read what changed")
	}
	return marksOf(ctx, got), nil
}

// marksOf is the marks as the grid reads them: a relation's links named by
// its field, the latest of a cell's two marks (its links and its value) kept,
// and who made each.
func marksOf(ctx context.Context, got []model.ChangeMark) []ChangeMark {
	type cell struct {
		row   uuid.UUID
		field string
	}
	at := make(map[cell]int, len(got))
	out := make([]ChangeMark, 0, len(got))
	people := make([]uuid.UUID, 0, len(got))
	for _, m := range got {
		k := cell{m.Row, strings.TrimPrefix(m.Field, model.LinksPrefix)}
		mark := ChangeMark{Row: m.Row, Field: k.field, ActorKind: m.ActorKind, At: m.At}
		if m.Actor != uuid.Nil {
			a := m.Actor
			mark.ActorID = &a
			people = append(people, a)
		}
		if i, ok := at[k]; ok {
			if m.At.After(out[i].At) {
				out[i] = mark
			}
			continue
		}
		at[k] = len(out)
		out = append(out, mark)
	}
	names, _ := model.PeopleNames(ctx, people)
	for i := range out {
		if out[i].ActorID != nil {
			out[i].ActorName = names[*out[i].ActorID]
		}
	}
	return out
}

// who is a change's actor as the list names them: none for a change no
// person is behind.
func who(actor uuid.UUID, names map[uuid.UUID]string) (*uuid.UUID, string) {
	if actor == uuid.Nil {
		return nil, ""
	}
	a := actor
	return &a, names[a]
}

// MarkChangesSeen moves actor's seen point on a table they may open to the
// time of change set upto: the newest change the list they read showed them
// (MAIN R2, 6 Dec), never the moment they clicked, so a change made after
// they read it stays marked. Never past now, never back. upto must be one of
// the table's change sets (errSeenNoChange: nothing moves). It answers the
// point as it is.
func MarkChangesSeen(ctx context.Context, tableId, upto uuid.UUID, actor Actor) (time.Time, error) {
	if actor.UserID == uuid.Nil {
		return time.Time{}, errForbidden
	}
	if _, err := loadViewable(ctx, tableId, actor); err != nil {
		return time.Time{}, err
	}
	if upto == uuid.Nil {
		return time.Time{}, errSeenNoChange
	}
	seen, found, err := model.MarkChangesSeen(ctx, tableId, actor.UserID, upto)
	if err != nil {
		return time.Time{}, storeFailed("failed to save what you've seen")
	}
	if !found {
		return time.Time{}, errSeenNoChange
	}
	return seen, nil
}
