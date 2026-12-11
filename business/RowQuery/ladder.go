package business

// Jumps at any depth (airtable-16, V-520). A reader who drags the scrollbar
// far down asks for the window at a place (a jump, page.At). It was the one
// query from the top with an OFFSET: Postgres read the whole order to get
// there (100,104 index entries and 180 ms in the middle of a 100,000-row
// sort, 7 Dec). A view an index walks now keeps a ladder: the id of every
// ladderEvery-th row of its order, listed once by one read of the order's
// keys and kept in Redis beside the view's lists (TableRowLadder), keyed the
// same way (its view, then the table's token, its fields and the reader's
// day). A jump walks from the rung before its place, a walk cursor at that
// row (walkCursorAt), and skips at most ladderEvery-1 rows: at most
// ladderEvery + a window of rows read at any depth. A jump under ladderEvery
// walks from the top the same way and needs no ladder.
//
// Fresh only: a committed write to the table's rows replaces its token (the
// row ledger's "tables.row_lists" observer, ListsStale), a field changes the
// fields' stamp, and a ladder made under either is never read again. The
// token is read before the ladder's read, so a ladder is never older than
// what its key says. A jump with no fresh ladder is the one query from the
// top, as before, and the ladder is made again in the background for the
// next one. So a jump never shows a wrong or a doubled row: it lands at the
// place the count says, or reads its way there.
//
// The ladder is made in the background after a counted first window of at
// least ladderMin rows, so the reader's first jump finds it, and after a
// jump that found none. One at a time a view, without workers, within
// LadderBudget. Without Redis there are no ladders and every far jump is the
// one query's.

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/models/redis/registry"
	"github.com/akashc777/OneCamp/models/redis/store"
	"github.com/google/uuid"
)

// ladderEvery is how many rows apart a ladder's rungs are: the most a jump
// reads before its window.
const ladderEvery = 500

// ladderMin is the fewest rows a view needs for its first window to make a
// ladder: a view shorter than two rungs jumps from the top within budget.
const ladderMin = 2 * ladderEvery

// LadderBudget bounds the one read that makes a ladder.
var LadderBudget = 2 * time.Second

// laddersMaking holds the views whose ladder is being made, so a view's
// readers make it once; ladderBuilds waits for them (tests).
var (
	laddersMaking sync.Map
	ladderBuilds  sync.WaitGroup
)

// rung is what a view's ladder says of a jump's place.
type rung int

const (
	noLadder rung = iota // no fresh ladder: the one query's from the top
	rungAt               // walk after the rung row, or from the top
	pastEnd              // past the view's last row: no rows
)

// rungBefore is where a jump to at starts walking: after the rung row
// before at (row), skipping skip rows, or from the top (row uuid.Nil) when
// at is under ladderEvery. A fresh ladder too short to reach at says the
// place is past the view's last row: its last rung is the row at
// len*ladderEvery-1, so the view holds fewer than (len+1)*ladderEvery rows.
func (l listing) rungBefore(ctx context.Context, at int) (row uuid.UUID, skip int, r rung) {
	if at < ladderEvery {
		return uuid.Nil, at, rungAt
	}
	if !store.IsAvailable() {
		return uuid.Nil, 0, noLadder
	}
	args := []string{l.view(), l.fresh(ctx)}
	i := at/ladderEvery - 1
	b, err := store.GetRange(ctx, registry.TableRowLadder, args, int64(i*idSize), int64((i+1)*idSize-1))
	if ids := listedIDs(b); err == nil && len(ids) == 1 {
		return ids[0], at % ladderEvery, rungAt
	}
	if err == nil && b == "" {
		if first, err := store.GetRange(ctx, registry.TableRowLadder, args, 0, idSize-1); err == nil && len(first) == idSize {
			return uuid.Nil, 0, pastEnd
		}
	}
	return uuid.Nil, 0, noLadder
}

// makeLadderSoon makes the view's ladder in the background, unless a fresh
// one is stored or it is being made already. The reader's request may end
// first: the read runs on a context of its own, with the request's values.
//
// A fresh ladder is stored under what it was listed under, so finding its
// first rung (as rungBefore reads it) is finding it whole: with no write
// between, making it again lists exactly what is stored. The web counts a
// view's first window when it opens, when its tab is shown again and on
// every re-sum, and each counted window of a long view calls this; making it
// each time read the view's whole order, which costs what a far jump did
// before ladders (CODE-REVIEWER-875).
func (l listing) makeLadderSoon(ctx context.Context) {
	if !store.IsAvailable() {
		return
	}
	view, fresh := l.view(), l.fresh(ctx)
	if first, err := store.GetRange(ctx, registry.TableRowLadder, []string{view, fresh}, 0, idSize-1); err == nil && len(first) == idSize {
		return
	}
	key := view + ":" + fresh
	if _, making := laddersMaking.LoadOrStore(key, true); making {
		return
	}
	ladderBuilds.Add(1)
	bg := context.WithoutCancel(ctx)
	helpers.GoSafeNamed("RowQuery.ladder", func() {
		defer ladderBuilds.Done()
		defer laddersMaking.Delete(key)
		if err := makeLadderOf(l, bg); err != nil {
			helpers.LogWarnWithContext(bg, "business/RowQuery: table %s: a view's ladder wasn't made, so its far jumps read from the top: %v", l.table, err)
		}
	})
}

// makeLadderOf is makeLadder, which a test may count (export_test.go).
var makeLadderOf = listing.makeLadder

// makeLadder lists the id of every ladderEvery-th row of the view's order
// and keeps them under what they were listed under.
func (l listing) makeLadder(ctx context.Context) error {
	view, fresh := l.view(), l.fresh(ctx)
	a := l.a.copied()
	keys, err := sortKeysOf(specOrder(l.spec), l.cols, l.who, a)
	if err != nil {
		return err
	}
	ids, err := model.QueryRowLadder(ctx, l.table, strings.Join(a.joins, " "), l.where, orderBy(keys), a.vals, ladderEvery, LadderBudget)
	if err != nil || len(ids) == 0 {
		return err
	}
	b := make([]byte, len(ids)*idSize)
	for i, id := range ids {
		copy(b[i*idSize:], id[:])
	}
	return store.SetString(ctx, registry.TableRowLadder, []string{view, fresh}, string(b))
}
