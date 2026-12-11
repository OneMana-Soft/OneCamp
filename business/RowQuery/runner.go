package business

// The "table" scope's runner (tables A3): a spec of a table's rows answered
// on the server, for the reader, in windows of their view's order. Filters
// and sorts on stored cells and the row's own columns run as SQL (compile.go)
// over every row, with keyset cursors; a spec that reads a formula or a
// rollup, which nothing stores until A4, is answered by the evaluator over
// the rows one read can work out, and says so past them.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	computedStore "github.com/akashc777/OneCamp/business/ComputedStore"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/models/redis/store"
	"github.com/google/uuid"
)

// CountCap is the most rows a total counts: past it, a total says "100,000+".
const CountCap = 100000

// NotCounted is a window's Total when it isn't counted: a window after the
// first, and a first window that didn't ask (WithCount). Counting a set reads
// all of it, so a reader asks for it beside its first window, not in it: the
// window answers in the time an index range takes (perf-mobile's 20 ms at
// 100,000 rows) and the count in its own (tables A3, T5).
const NotCounted = -1

type countKey struct{}

// WithCount has a first window count its set (Total).
func WithCount(ctx context.Context) context.Context {
	return context.WithValue(ctx, countKey{}, true)
}

func counting(ctx context.Context) bool {
	b, _ := ctx.Value(countKey{}).(bool)
	return b
}

type summariesKey struct{}

// WithSummaries has a first window read its spec's summaries without
// counting its set: a formula's column totals (business/DataTable), which
// read the sums and a lookup's first row, never how many rows there are. A
// counted first window (WithCount) reads them too.
func WithSummaries(ctx context.Context) context.Context {
	return context.WithValue(ctx, summariesKey{}, true)
}

func summarizing(ctx context.Context) bool {
	b, _ := ctx.Value(summariesKey{}).(bool)
	return b || counting(ctx)
}

type heldKey struct{}

// Held is what Run read of a table that its caller would read again for the
// same window: the table's live fields, in order (business/DataTable
// QueryRows works the window's rows out with them). Read says Run read them.
type Held struct {
	Read   bool
	Fields []*model.Field
}

// WithHeld has Run keep what it read in the Held it gives.
func WithHeld(ctx context.Context) (context.Context, *Held) {
	h := &Held{}
	return context.WithValue(ctx, heldKey{}, h), h
}

func hold(ctx context.Context, fields []*model.Field) {
	if h, _ := ctx.Value(heldKey{}).(*Held); h != nil {
		h.Read, h.Fields = true, fields
	}
}

// MaxComputedScan is the most rows a spec reading a formula or a rollup is
// answered over, until A4 stores their values.
const MaxComputedScan = 10000

// ErrTooManyToWorkOut is a spec reading formulas over more rows than one
// read works out.
// Its words cover each use (a filter, a sort, a group or a summary), as
// a reader sees them (airtable-03).
var ErrTooManyToWorkOut = errors.New("row query: this table has too many rows to work out a formula or a rollup over all of them yet")

// StillWorkingOut is a spec reading a formula or a rollup the Computed Store
// keeps, over more rows than one read works out, while the store is still
// filling it (a new field, or one whose settings changed): not a refusal but
// how far the fill has got, so the reader's view says so and asks again
// (airtable-03b). It is ErrTooManyToWorkOut to anything that only knows that.
type StillWorkingOut struct {
	Field       string
	Done, Total int64
}

func (e *StillWorkingOut) Error() string {
	if e.Total <= 0 {
		return fmt.Sprintf("row query: %s is being worked out over every row: starting", e.Field)
	}
	return fmt.Sprintf("row query: %s is being worked out over %s rows: %d%% done", e.Field, thousands(e.Total), e.Done*100/e.Total)
}

// Is makes a fill still running ErrTooManyToWorkOut to errors.Is.
func (e *StillWorkingOut) Is(target error) bool { return target == ErrTooManyToWorkOut }

// stillWorkingOut is how far the store has got filling the first of fields
// it keeps but hasn't filled as their settings are now, the least far along
// (a fill sets their progress together), or nil when none waits for a fill:
// then a read past what one read works out is refused (airtable-03b). A
// field waiting for its fill wakes the sweep that fills it, once for each of
// the field's changes, so its reader waits for the fill and not for the
// sweep's next tick, up to a minute on (V-114 (b)).
func stillWorkingOut(ctx context.Context, fields []*model.Field) *StillWorkingOut {
	ids := make([]uuid.UUID, 0, len(fields))
	byID := make(map[uuid.UUID]*model.Field, len(fields))
	for _, f := range fields {
		ids, byID[f.Id] = append(ids, f.Id), f
	}
	states, err := model.ComputedStates(ctx, ids)
	if err != nil {
		return nil
	}
	var out *StillWorkingOut
	var changes []string
	for _, id := range ids {
		s, ok := states[id]
		if !ok || s.FilledGen == s.Gen {
			continue
		}
		changes = append(changes, fmt.Sprintf("%s@%d", id, s.Gen))
		w := &StillWorkingOut{Field: byID[id].Name, Done: s.FillDone, Total: s.FillTotal}
		if out == nil || w.Total <= 0 || (out.Total > 0 && w.Done*out.Total < out.Done*w.Total) {
			out = w
		}
	}
	if len(changes) > 0 {
		sweepBusiness.Jobs.Wake(computedStore.SweepRecompute, changes...)
	}
	return out
}

// thousands is n with its thousands marked: 100000 is "100,000".
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// ErrNotFound is a table the reader can't see, or that isn't there: the same
// to them.
var ErrNotFound = errors.New("row query: that table isn't there")

// ErrBadCursor is a cursor from another query, or written by hand.
var ErrBadCursor = errors.New("row query: that page marker isn't this query's")

type zoneKey struct{}

// WithZone has a query read dates and "today" in the reader's zone.
func WithZone(ctx context.Context, loc *time.Location) context.Context {
	return context.WithValue(ctx, zoneKey{}, loc)
}

func zoneOf(ctx context.Context) *time.Location {
	if loc, ok := ctx.Value(zoneKey{}).(*time.Location); ok && loc != nil {
		return loc
	}
	return time.UTC
}

// Worked is a page of a table's rows with their formulas and rollups worked
// out for the reader, as business/DataTable reads them, and what each gives.
type Worked func(ctx context.Context, who tableAccess.Who, table uuid.UUID, fields []*model.Field, max int) (rows []*model.Row, more bool, kinds map[string]string, err error)

// WorkedOut is business/DataTable's, registered at init: RowQuery can't
// import it (DataTable imports RowQuery).
var WorkedOut Worked

// Runner answers specs whose scope is a table.
type Runner struct{}

func init() {
	query.Queries.Register(query.ScopeTable, Runner{})
}

// whoOf is the asker as tables' rules see them.
func whoOf(s accessBusiness.Subject) tableAccess.Who {
	user, _ := uuid.Parse(s.UserUUID)
	agent, _ := uuid.Parse(s.AgentUUID)
	return tableAccess.Who{User: user, Admin: s.Admin, Agent: agent}
}

// Run answers one window of a spec.
func (Runner) Run(ctx context.Context, who accessBusiness.Subject, spec query.Spec, page query.Page) (query.Result, error) {
	if err := spec.Validate(); err != nil {
		return query.Result{}, err
	}
	table, err := uuid.Parse(spec.Scope.ID)
	if err != nil {
		return query.Result{}, ErrNotFound
	}
	d, err := tableAccess.Tables.Resolve(ctx, whoOf(who), table)
	if err != nil || !d.View {
		return query.Result{}, ErrNotFound
	}
	// The table's fields, its index's state and whether a row waits for its
	// place key, in one round trip; the fields are held for the caller,
	// which works out the window's rows with them (WithHeld).
	st, err := model.ReadQueryState(ctx, table)
	if err != nil {
		return query.Result{}, err
	}
	fields := st.Fields
	hold(ctx, fields)
	cols := columns(fields)
	tw := whoOf(who)
	asked := asker{user: tw.User, admin: tw.Admin, agent: tw.Agent, now: time.Now(), zone: zoneOf(ctx)}
	size := page.Size
	if size <= 0 || size > query.MaxPage {
		size = 100
	}
	// A jump goes no further than a count does: past it, a reader knows no place.
	if page.At > CountCap {
		return query.Result{}, fmt.Errorf("%w: a page starts at most %d rows in", query.ErrBadSpec, CountCap)
	}
	// The index answers a table it is whole for, as far as its entries' version
	// holds what the spec reads; a formula or a rollup, a table still being
	// indexed, or a sort on a text or a choice before its entries hold their
	// keys, the evaluator, over what one read works out.
	// A formula or a rollup the Computed Store keeps answers along the index
	// too, but only a reader its gate serves (keptCols): every other reader
	// is answered by their own read, worked out as them.
	whole, version := st.Whole, st.Version
	served := cols
	if read := computedRead(spec, cols); whole && len(read) > 0 {
		if kept := keptCols(ctx, tw, table, read, cols); kept != nil {
			served = kept
		}
	}
	if !whole || readsComputed(spec, served) || (version < sortKeysSince && sortsByKey(spec, served)) {
		return runWorked(ctx, table, fields, cols, spec, page.After, page.At, size, asked)
	}
	return runSQL(ctx, table, fields, served, spec, page.After, page.At, size, asked, st.Unkeyed)
}

// sortsByKey is whether a spec sorts or groups by a text or a choice: by the
// entries' s, their natural sort key.
func sortsByKey(spec query.Spec, cols map[string]*column) bool {
	for _, s := range specOrder(spec) {
		if c := cols[s.Field]; c != nil && c.col == colNone && (c.family == famText || c.family == famChoice) {
			return true
		}
	}
	return false
}

// Answers is what Row Query answers for a table from its cell index, as the
// table's bundle tells a reader (tables T5c): Indexed, filters and sorts at
// any depth of its rows; SortsText, a sort on a text or a choice too, in the
// natural key's order (sortKey.go). A reader asks the server for windows of
// a view only what it answers, and keeps the rest in the browser.
type Answers struct {
	Indexed   bool `json:"indexed"`
	SortsText bool `json:"sorts_text"`
}

// AnswersFor is what Row Query answers for table now.
func AnswersFor(ctx context.Context, table uuid.UUID) (Answers, error) {
	whole, version, err := model.CellIndexState(ctx, table)
	return Answers{Indexed: whole, SortsText: whole && version >= sortKeysSince}, err
}

// readsComputed is whether a spec filters, sorts, groups or sums up by a
// formula or a rollup the index doesn't answer.
func readsComputed(spec query.Spec, cols map[string]*column) bool {
	return len(computedRead(spec, cols)) > 0
}

// searchSQL is a list's own search: every word in some cell, ignoring case.
// data_table_row_text (migration 639) is a row's cells as one lower-case
// text, a cell a line: a word has no whitespace, so it is in that text
// exactly when it is in some cell, and the find's trigram index (migration
// 641) answers it (a word of three letters or more; shorter ones read the
// rows, as every word did before it).
func searchSQL(search string, a *sqlArgs) string {
	var parts []string
	for _, w := range strings.Fields(strings.ToLower(search)) {
		parts = append(parts, tableDomain.RowFindSQL+a.add(likeAnywhere(w))+`::text`)
	}
	if len(parts) == 0 {
		return "TRUE"
	}
	return strings.Join(parts, " AND ")
}

// indexedFind is whether a find has a word the trigram index answers: one
// of three letters or more (pg_trgm reads a pattern's trigrams).
func indexedFind(search string) bool {
	for _, w := range strings.Fields(search) {
		if utf8.RuneCountInString(w) >= 3 {
			return true
		}
	}
	return false
}

// likeAnywhere is a LIKE pattern that matches w anywhere in a text, w's own
// %, _ and \ taken as themselves.
func likeAnywhere(w string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(w) + "%"
}

// cursorOf writes a window's last row's keys as an opaque marker.
func cursorOf(kind string, keys []interface{}) query.Cursor { return writeCursor(kind, keys, 0) }

// writeCursor is cursorOf with outs (a walk's alone, walkCursorOf).
func writeCursor(kind string, keys []interface{}, outs int) query.Cursor {
	vals := make([]interface{}, len(keys))
	for i, k := range keys {
		if t, ok := k.(time.Time); ok {
			vals[i] = t.UTC().Format(time.RFC3339Nano)
		} else {
			vals[i] = k
		}
	}
	b, _ := json.Marshal(cursor{K: kind, V: vals, O: outs})
	return query.Cursor(base64.RawURLEncoding.EncodeToString(b))
}

// cursor is a window's marker as written: the plan that made it (k), its
// last row's keys (v) and, on a walk's alone, the windows of its listing
// before it whose walk ran out of WalkBudget (o, 1 to maxOuts; none is
// written as no "o", so a cursor is written as it was before V-1249).
type cursor struct {
	K string        `json:"k"`
	V []interface{} `json:"v"`
	O int           `json:"o,omitempty"`
}

// decodeCursor is a marker's cursor, as far as it reads.
func decodeCursor(c query.Cursor) (cursor, error) {
	var m cursor
	b, err := base64.RawURLEncoding.DecodeString(string(c))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return m, err
}

// maxOuts is the most windows of a listing whose walk may run out of
// WalkBudget before it stays on the one query (V-1249): a window walks at
// most once, a walk out of time hands the next window a walk again, a walk
// within budget hands on the count it was given, and the listing's second
// (a filter few rows meet, runner.go's fallback, or a machine busy on and
// off) leaves it on the one query. So a listing wastes at most two walks,
// each within WalkBudget, and with Redis reads the sort's whole index at
// most twice (the first time-out's one query, the second's list).
const maxOuts = 1

// walkCursorOf is a walk's cursor at keys after outs windows of its listing
// whose walk ran out of time.
func walkCursorOf(keys []interface{}, outs int) query.Cursor { return writeCursor("walk", keys, outs) }

// cursorOuts is how many windows of its listing before it a walk's cursor
// says ran out of time (readCursor has read it).
func cursorOuts(c query.Cursor) int {
	m, _ := decodeCursor(c)
	return m.O
}

// WalkBudget is how long a window's walks may take before the window is the
// one query's (runSQL). A seam for tests.
var WalkBudget = 150 * time.Millisecond

// NarrowSet is the most rows a filter may keep for its view to be read as
// its set and sorted rather than walked along the sort's index (runSQL). A
// walk reads about window/kept of the table per window, the set reads what
// it keeps, so the two cost the same near the square root of the window
// times the table. Measured at 100,000 rows and windows of 100
// (rowQuery_scale_integration_test.go's crossover, 4 Nov, the set's count
// included): a filter keeping 2,000 read as its set took 8,008 index
// entries and 14 ms where its walk took 15,223 and 21 ms; at 3,000 the
// set's plan read 115,008 (20 ms) and the walk 10,087 (15 ms). So 2,000,
// the most the set was measured to win.
var NarrowSet = 2000

// summarize reads a first window's summaries and groups
// (model.SummarizeRowsWhere). A seam for tests.
var summarize = model.SummarizeRowsWhere

// SummaryBudget is how long a first window's summaries and groups may take;
// past it the window and its count stand without them. Zero is no budget. A
// seam for tests.
var SummaryBudget = 2 * time.Second

// cursorKind is the kind a cursor names ("walk", "sql"); "" for none it reads.
func cursorKind(c query.Cursor) string {
	m, _ := decodeCursor(c)
	return m.K
}

func readCursor(c query.Cursor, kind string, n int) ([]interface{}, error) {
	m, err := decodeCursor(c)
	if err != nil || m.K != kind || (n >= 0 && len(m.V) != n) || m.O < 0 || m.O > maxOuts || (m.O != 0 && m.K != "walk") {
		return nil, ErrBadCursor
	}
	return m.V, nil
}

// runSQL answers a window in SQL: after a cursor, or at a place (at, a
// jump), which reads the one query from there and never counts.
func runSQL(ctx context.Context, table uuid.UUID, fields []*model.Field, cols map[string]*column, spec query.Spec, after query.Cursor, at int, size int, who asker, unkeyed bool) (query.Result, error) {
	a := &sqlArgs{base: 1}
	where, err := whereOf(spec.Filter, cols, who, a)
	if err != nil {
		return query.Result{}, err
	}
	where = "(" + where + ") AND (" + searchSQL(spec.Search, a) + ")"
	countArgs := append([]interface{}{}, a.vals...)
	if err := checkGroups(spec.Groups, cols, nil); err != nil {
		return query.Result{}, err
	}
	// The windows leave out the rows of the groups the reader collapsed; the
	// count and the groups' counts never do.
	shown := where
	if hide := collapsedSQL(spec.Groups, cols, who, a); hide != "" {
		shown += " AND " + hide
	}
	// The view as its ladder lists it (ladder.go): the rows shown, with
	// their own args, before a walk or a sort adds any.
	view := listing{table: table, fields: fields, cols: cols, spec: spec, where: shown, a: a.copied(), who: who, unkeyed: unkeyed}
	walks, unknown, err := walksOf(specOrder(spec), spec.Filter, cols)
	if err != nil {
		return query.Result{}, err
	}
	if unknown != nil {
		// A label no option has sorts after them all, by itself: the one
		// query sorts a choice that has any.
		some, err := model.FieldHasPlaceAbove(ctx, unknown.field.Id, float64(len(unknown.options)))
		if err != nil {
			return query.Result{}, err
		}
		if some {
			walks = nil
		}
	}
	// A find the rows' trigram index answers is read as its set (the one
	// query, through the index), never walked: a walk would work out each
	// row's text on its way to the few that hold its words.
	if indexedFind(spec.Search) {
		walks = nil
	}
	// The set's summaries and its groups, for a first window that counts,
	// beside it as the count is (a reader asks for them in a request of its
	// own, so its rows never wait on them): over every row the spec keeps,
	// never a capped count of them, within SummaryBudget.
	var sums query.Summaries
	var groups []query.GroupCount
	var summed chan error
	first := after == "" && at == 0
	if first && summarizing(ctx) && (len(spec.Summaries) > 0 || len(spec.Groups) > 0) {
		if err := checkSummaries(spec.Summaries, cols, nil); err != nil {
			return query.Result{}, err
		}
		sa := &sqlArgs{base: a.base, vals: append([]interface{}{}, countArgs...)}
		read := aggregateSQL(spec, cols, who, sa)
		summed = make(chan error, 1)
		helpers.GoSafeNamed("RowQuery.summaries", func() {
			defer helpers.RecoverToErr("RowQuery.summaries", summed)
			err := summarize(ctx, table, strings.Join(sa.joins, " "), read.selects, where, read.grouped, sa.vals, SummaryBudget, read.scan)
			if err == nil {
				sums, groups, err = read.result()
			}
			summed <- err
		})
	}
	// Counted for a first window that asks, beside it: a reader keeps it, and
	// a count of every window would read the whole set again each time.
	total := NotCounted
	var counted chan error
	if first && counting(ctx) {
		counted = make(chan error, 1)
		helpers.GoSafeNamed("RowQuery.count", func() {
			// A panic is the count's error, so the window never waits for a
			// count that isn't coming.
			defer helpers.RecoverToErr("RowQuery.count", counted)
			n, err := model.CountRowsWhere(ctx, table, where, countArgs, CountCap)
			total = n
			counted <- err
		})
	}
	var ids []uuid.UUID
	var next query.Cursor
	var rewalk []walk // the walks the next window takes again after this one's ran out of time
	outs := 0
	// A jump (a place, no cursor) whose view a walk answers is read like a
	// first window: its filter, if it keeps few rows, is read as its set.
	jumping := at > 0 && after == ""
	if k := cursorKind(after); k == "sql" || k == "list" {
		walks = nil
	}
	// A filter that keeps few rows is read as its set and sorted (the one
	// query), never walked: a walk along the sort's index reads about
	// size/kept of the table to find a window's rows, the set reads only what
	// it keeps. A first window whose walk would probe the filter (a condition
	// off the walked field) counts first, as far as NarrowSet and no further,
	// along one of the filter's fields' index alone (keepsFew); a walk the
	// filter bounds itself reads only its rows already. The count is never
	// shown, it only picks the read, and both come after Run settled the
	// reader's access to the table. A listing goes on as its cursor says.
	if walks != nil && !unkeyed && (first || jumping) && NarrowSet > 0 && spec.Filter != nil && !walkedOnly(spec.Filter, walks) {
		few, err := keepsFew(ctx, spec.Filter, cols, who, NarrowSet)
		if err != nil {
			return query.Result{}, err
		}
		if few {
			walks = nil
		}
	}
	// A jump walks from the rung of the view's ladder before its place,
	// skipping the rows up to it (ladder.go). With no fresh rung (or one a
	// walk no longer holds) it is the one query's from the top, as before,
	// and a missing ladder is made for the next jump.
	skip, place := 0, at
	if jumping && walks != nil && !unkeyed {
		walksBefore := walks
		walks = nil
		row, s, r := view.rungBefore(ctx, at)
		switch {
		case r == noLadder:
			view.makeLadderSoon(ctx)
		case r == pastEnd:
			return query.Result{IDs: []string{}, Total: total}, nil
		case row == uuid.Nil:
			walks, skip, at = walksBefore, s, 0
		default:
			c, cerr := walkCursorAt(ctx, table, walksBefore, row, 0)
			if cerr != nil {
				return query.Result{}, cerr
			}
			if c != "" {
				walks, after, skip, at = walksBefore, c, s, 0
			}
		}
	} else if at > 0 {
		walks = nil
	}
	if walks != nil && !unkeyed {
		// A window walks under a budget: a filter few rows meet makes a walk
		// read most of its index for them, where the one query sorts the few.
		// Past the budget the listing is the one query's, from the walk's
		// last row on (the two orders are one: the evaluator's).
		var found []walked
		walkArgs := append([]interface{}{}, a.vals...)
		found, err = runWalks(ctx, table, walks, shown, a, spec.Filter, who, after, size+skip, WalkBudget)
		if errors.Is(err, model.ErrWalkTooLong) && jumping {
			// A jump's walk out of time is the one query's from the top.
			a.vals = walkArgs
			walks, after, at, skip = nil, "", place, 0
			found, err = nil, nil
		} else if errors.Is(err, model.ErrWalkTooLong) {
			a.vals = walkArgs
			// One walk out of time (a busy machine, a cold cache) has this
			// window the one query's and the next walk again from its last
			// row (V-1249); the listing's second stays on the one query.
			if outs = cursorOuts(after); outs < maxOuts {
				rewalk = walks
			}
			walks = nil
			found, err = nil, nil
			if after != "" {
				if after, err = oneQueryCursorAt(ctx, table, cols, spec, shown, a, after, who); err != nil {
					return query.Result{}, err
				}
			}
		}
		found = found[min(skip, len(found)):]
		for i, f := range found {
			if i == size {
				last := found[size-1]
				next = walkCursorOf(append([]interface{}{last.walk}, last.keys...), cursorOuts(after))
				break
			}
			ids = append(ids, f.id)
		}
	}
	if walks == nil || unkeyed {
		if after != "" && store.IsAvailable() && rewalk == nil {
			ids, next, err = runListed(ctx, listing{table: table, fields: fields, cols: cols, spec: spec, where: shown, a: a, who: who, unkeyed: unkeyed}, after, size)
		} else if after, err = oneQueryAfter(after); err == nil {
			ids, next, err = runOneQuery(ctx, table, cols, spec, shown, a, after, at, size, who, unkeyed)
		}
		if err == nil && rewalk != nil && next != "" && len(ids) > 0 {
			var c query.Cursor
			if c, err = walkCursorAt(ctx, table, rewalk, ids[len(ids)-1], outs+1); c != "" {
				next = c
			}
		}
	}
	if counted != nil {
		if cerr := <-counted; err == nil {
			err = cerr
		}
		// A view long enough to jump in has its ladder made now, so the
		// reader's first jump finds it.
		if err == nil && total >= ladderMin && walks != nil && !unkeyed {
			view.makeLadderSoon(ctx)
		}
	}
	if summed != nil {
		// A read that fails, or runs past its budget, leaves the summaries and
		// the groups out, never the window, its order or its count: the bar
		// keeps what it shows. More groups than the counts answer is refused.
		if serr := <-summed; errors.Is(serr, ErrCantQuery) {
			if err == nil {
				err = serr
			}
		} else if serr != nil {
			helpers.LogWarnWithContext(ctx, "RowQuery: table %s: summaries and groups left out: %v", table, serr)
			sums, groups = nil, nil
		}
	}
	if err != nil {
		return query.Result{}, err
	}
	res := query.Result{IDs: make([]string, 0, len(ids)), Total: total, Next: next, Summaries: sums, Groups: groups}
	for _, id := range ids {
		res.IDs = append(res.IDs, id.String())
	}
	return res, nil
}

// oneQueryCursorAt is a walk's cursor as the one query's: the one query's
// keys of the row the walk stopped after (a walk's keys end with its id),
// where a's args hold. The client wrote that id: a row the reader's where
// leaves out is a row that isn't there (oneQueryCursorAfter).
func oneQueryCursorAt(ctx context.Context, table uuid.UUID, cols map[string]*column, spec query.Spec, where string, a *sqlArgs, walkCursor query.Cursor, who asker) (query.Cursor, error) {
	at, err := readCursor(walkCursor, "walk", -1)
	if err != nil || len(at) == 0 {
		return "", ErrBadCursor
	}
	s, _ := at[len(at)-1].(string)
	row, err := uuid.Parse(s)
	if err != nil {
		return "", ErrBadCursor
	}
	c, found, err := oneQueryCursorAfter(ctx, table, cols, spec, where, a, []uuid.UUID{row}, who)
	if err == nil && !found {
		err = ErrBadCursor
	}
	return c, err
}

// oneQueryCursorAfter is the one query's cursor after the last of rows in
// the spec's order: its keys there. found is false when every one is gone.
// The rows are read under where (wa its args, left as they are), the one
// query's own for this reader: a row it leaves out (the filter's, @me's,
// the search's, a collapsed group's) is gone, as a row that never was, so
// where it sorts never shapes a page.
func oneQueryCursorAfter(ctx context.Context, table uuid.UUID, cols map[string]*column, spec query.Spec, where string, wa *sqlArgs, rows []uuid.UUID, who asker) (query.Cursor, bool, error) {
	a := wa.copied()
	keys, err := sortKeysOf(specOrder(spec), cols, who, a)
	if err != nil {
		return "", false, err
	}
	exprs := make([]string, len(keys))
	for i, k := range keys {
		exprs[i] = k.expr
	}
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.String()
	}
	at := "r.id = ANY(" + a.add(ids) + "::uuid[]) AND (" + where + ")"
	found, err := model.QueryRowWindow(ctx, table, strings.Join(a.joins, " "), at, exprs, orderByLast(keys), a.vals, 0, 1)
	if err != nil || len(found) == 0 {
		return "", false, err
	}
	return cursorOf("sql", found[0].Keys), true, nil
}

// oneQuery is compile.go's one query: every sort in SQL, up to limit of the
// rows that meet where, after the one query's cursor ("" from the first) and
// skip rows in (a jump's place), with each row's keys when keyed.
func oneQuery(ctx context.Context, table uuid.UUID, cols map[string]*column, spec query.Spec, where string, a *sqlArgs, after query.Cursor, skip, limit int, who asker, unkeyed, keyed bool) ([]model.KeyedRow, error) {
	keys, err := sortKeysOf(specOrder(spec), cols, who, a)
	if err != nil {
		return nil, err
	}
	if after != "" {
		at, err := readCursor(after, "sql", len(keys))
		if err != nil {
			return nil, err
		}
		where += " AND (" + afterSQL(keys, at, a, unkeyed) + ")"
	}
	var exprs []string
	if keyed {
		exprs = make([]string, len(keys))
		for i, k := range keys {
			exprs[i] = k.expr
		}
	}
	return model.QueryRowWindow(ctx, table, strings.Join(a.joins, " "), where, exprs, orderBy(keys), a.vals, skip, limit)
}

// runOneQuery is a window as the one query, skip rows in (a jump's place).
func runOneQuery(ctx context.Context, table uuid.UUID, cols map[string]*column, spec query.Spec, where string, a *sqlArgs, after query.Cursor, skip, size int, who asker, unkeyed bool) ([]uuid.UUID, query.Cursor, error) {
	found, err := oneQuery(ctx, table, cols, spec, where, a, after, skip, size+1, who, unkeyed, true)
	if err != nil {
		return nil, "", err
	}
	var ids []uuid.UUID
	var next query.Cursor
	for i, f := range found {
		if i == size {
			next = cursorOf("sql", found[size-1].Keys)
			break
		}
		ids = append(ids, f.ID)
	}
	return ids, next, nil
}

// evalRowOf is a stored row as the evaluator reads it.
func evalRowOf(r *model.Row) *evalRow {
	er := rowOf(r)
	_ = json.Unmarshal([]byte(r.Values), &er.values)
	if er.values == nil {
		er.values = map[string]interface{}{}
	}
	return er
}

// rowOf is what the evaluator reads of a row itself, without its cells: its
// place, its number, when it was made and changed, and by whom.
func rowOf(r *model.Row) *evalRow {
	er := &evalRow{id: r.Id, positionKey: r.PositionKey, rowNo: r.RowNo, created: r.CreatedAt, updated: r.UpdatedAt}
	if r.CreatedBy != nil {
		er.createdBy = *r.CreatedBy
	}
	if r.UpdatedBy != nil {
		er.updatedBy = *r.UpdatedBy
	}
	return er
}

// kindsOf is what each formula and rollup gives ("number", "date",
// "checkbox" or text, by id) as the families they compare as.
func kindsOf(results map[string]string) computedKinds {
	kinds := make(computedKinds, len(results))
	for id, res := range results {
		kinds[id] = kindOfResult(res)
	}
	return kinds
}

// kindOfResult is the family a formula's or a rollup's result compares as.
func kindOfResult(result string) family {
	switch result {
	case "number":
		return famNumber
	case "date":
		return famDate
	case "checkbox":
		return famCheckbox
	}
	return famText
}

// searchMatches is searchSQL in Go: every word in some cell's text.
func searchMatches(search string, r *evalRow) bool {
	for _, w := range strings.Fields(strings.ToLower(search)) {
		found := false
		for _, v := range r.values {
			if t, ok := textOf(v); ok && strings.Contains(strings.ToLower(t), w) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// runWorked answers a window over what one read works out: after a cursor,
// or at a place (at, a jump), which never counts.
func runWorked(ctx context.Context, table uuid.UUID, fields []*model.Field, cols map[string]*column, spec query.Spec, after query.Cursor, at int, size int, who asker) (query.Result, error) {
	if WorkedOut == nil {
		return query.Result{}, cantQuery("formulas can't be read here")
	}
	// A view asks again every few seconds while a fill runs (airtable-03b),
	// so a fill under way over more rows than one read works out says how far
	// before any work, never after working out 10,000 rows to find more
	// (CR-95 M1). A fill not yet counted is found past the limit as before.
	if w := stillWorkingOut(ctx, fields); w != nil && w.Total > MaxComputedScan {
		return query.Result{}, w
	}
	rows, more, results, err := WorkedOut(ctx, tableAccess.Who{User: who.user, Admin: who.admin, Agent: who.agent}, table, fields, MaxComputedScan)
	if err != nil {
		return query.Result{}, err
	}
	if more {
		if w := stillWorkingOut(ctx, fields); w != nil {
			return query.Result{}, w
		}
		return query.Result{}, ErrTooManyToWorkOut
	}
	read := make([]*evalRow, len(rows))
	for i, r := range rows {
		read[i] = evalRowOf(r)
	}
	first := after == "" && at == 0
	// The summaries as runSQL reads them: a counted first window's, or a
	// first window's that asks for them alone (WithSummaries: a formula's
	// column totals, whose columns often read a formula, so they come here).
	ev, err := evaluate(spec, cols, kindsOf(results), read, who, first && summarizing(ctx))
	if err != nil {
		return query.Result{}, err
	}
	from := at
	if after != "" {
		at, err := readCursor(after, "worked", 1)
		if err != nil {
			return query.Result{}, err
		}
		n, _ := at[0].(float64)
		from = int(n)
	}
	res := query.Result{IDs: []string{}, Total: len(ev.kept), Summaries: ev.summaries, Groups: ev.groups}
	if !first {
		res.Total = NotCounted
	}
	for i := from; i < len(ev.shown) && i < from+size; i++ {
		res.IDs = append(res.IDs, ev.shown[i].id.String())
	}
	if from+size < len(ev.shown) {
		res.Next = cursorOf("worked", []interface{}{float64(from + size)})
	}
	return res, nil
}

// evaluated is a spec answered by the evaluator over the rows read: those
// it keeps, in its order; those its windows show (none of a collapsed
// group's); and, when asked, the set's summaries and its groups.
type evaluated struct {
	kept, shown []*evalRow
	summaries   query.Summaries
	groups      []query.GroupCount
}

// evaluate answers spec over rows by the evaluator, the summaries and the
// groups too when aggregate asks (a first window that counts, or that asks
// for its summaries: summarizing).
func evaluate(spec query.Spec, cols map[string]*column, kinds computedKinds, rows []*evalRow, who asker, aggregate bool) (evaluated, error) {
	var ev evaluated
	if err := checkGroups(spec.Groups, cols, kinds); err != nil {
		return ev, err
	}
	for _, r := range rows {
		ok, err := matches(spec.Filter, r, cols, kinds, who)
		if err != nil {
			return ev, err
		}
		if ok && searchMatches(spec.Search, r) {
			ev.kept = append(ev.kept, r)
		}
	}
	if err := sortRows(ev.kept, specOrder(spec), cols, kinds, who); err != nil {
		return ev, err
	}
	ev.shown = ev.kept
	var paths [][]string // each kept row's keys, when the spec groups
	if len(spec.Groups) > 0 {
		collapsed := collapsedOf(spec.Groups, cols, kinds)
		paths, ev.shown = make([][]string, len(ev.kept)), nil
		for i, r := range ev.kept {
			paths[i] = pathOf(spec.Groups, cols, kinds, r, who.zone)
			if !hidden(paths[i], collapsed) {
				ev.shown = append(ev.shown, r)
			}
		}
	}
	if !aggregate {
		return ev, nil
	}
	if err := checkSummaries(spec.Summaries, cols, kinds); err != nil {
		return ev, err
	}
	var err error
	if len(spec.Summaries) > 0 {
		if ev.summaries, err = foldSummaries(spec.Summaries, cols, kinds, ev.kept); err != nil {
			return ev, err
		}
	}
	if len(spec.Groups) > 0 {
		ev.groups, err = foldGroups(spec.Summaries, cols, kinds, ev.kept, paths)
	}
	return ev, err
}
