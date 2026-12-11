package business

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

func raw(s string) json.RawMessage {
	if s == "" {
		return nil
	}
	return json.RawMessage(s)
}

func TestPlanPutBack_EarliestBeforeWins(t *testing.T) {
	r := uuid.New()
	p := planPutBack([]model.Change{
		{Row: r, Field: "f1", Before: raw(`"a"`), After: raw(`"b"`)},
		{Row: r, Field: "f1", Before: raw(`"b"`), After: raw(`"c"`)},
		{Row: r, Field: "f2", Before: nil, After: raw(`3`)},
	})
	if got := string(p.cells[r]["f1"]); got != `"a"` {
		t.Errorf("f1 at the point is %s, want the earliest change's before \"a\"", got)
	}
	if v, ok := p.cells[r]["f2"]; !ok || v != nil {
		t.Errorf("f2 had no cell at the point: want a nil value named, got %s (named %v)", v, ok)
	}
}

func TestPlanPutBack_MadeAfterGoToTrash(t *testing.T) {
	r := uuid.New()
	p := planPutBack([]model.Change{
		{Row: r, Field: model.WholeRow, After: raw(`{"values":{"f1":"x"},"version":1}`)},
		{Row: r, Field: "f1", Before: raw(`"x"`), After: raw(`"y"`)},
	})
	if !slices.Contains(p.gone, r) {
		t.Errorf("a row made since the point isn't going to the trash: gone %v", p.gone)
	}
	if _, has := p.cells[r]; has {
		t.Errorf("a row going to the trash has cells to write: %v", p.cells[r])
	}
}

func TestPlanPutBack_DeletedAfterComeBack(t *testing.T) {
	r := uuid.New()
	p := planPutBack([]model.Change{
		{Row: r, Field: "f1", Before: raw(`"a"`), After: raw(`"b"`)},
		{Row: r, Field: model.WholeRow, Before: raw(`{"values":{"f1":"b"},"version":3}`), After: raw(`{"deleted":true,"version":4}`)},
	})
	if !slices.Contains(p.back, r) || slices.Contains(p.gone, r) {
		t.Errorf("a row live at the point and deleted since doesn't come back: back %v gone %v", p.back, p.gone)
	}
	if got := string(p.cells[r]["f1"]); got != `"a"` {
		t.Errorf("the row comes back with f1 %s, want its value at the point \"a\"", got)
	}
}

func TestPlanPutBack_BroughtBackAfterGoesAgain(t *testing.T) {
	r := uuid.New()
	p := planPutBack([]model.Change{
		{Row: r, Field: model.WholeRow, Before: raw(`{"deleted":true,"version":2}`), After: raw(`{"values":{},"version":3}`)},
	})
	if !slices.Contains(p.gone, r) {
		t.Errorf("a row in the trash at the point and brought back since isn't going back: gone %v", p.gone)
	}
}

func TestPlanPutBack_PositionsAtTime(t *testing.T) {
	r := uuid.New()
	p := planPutBack([]model.Change{
		{Row: r, Field: model.FieldPosition, Before: raw(`"a0"`), After: raw(`"b0"`)},
		{Row: r, Field: model.FieldPosition, Before: raw(`"b0"`), After: raw(`"c0"`)},
	})
	if p.keys[r] != "a0" {
		t.Errorf("the row's place at the point is %q, want a0", p.keys[r])
	}
}

func TestPlanPutBack_LinksEarliestEventDecides(t *testing.T) {
	r, b, c := uuid.New(), uuid.New(), uuid.New()
	f := uuid.New()
	link := func(add, remove []uuid.UUID) json.RawMessage {
		type sl struct{ Field, From, To uuid.UUID }
		lc := map[string]any{"link_field": f}
		var a, rm []sl
		for _, to := range add {
			a = append(a, sl{f, r, to})
		}
		for _, to := range remove {
			rm = append(rm, sl{f, r, to})
		}
		lc["add"], lc["remove"] = a, rm
		out, _ := json.Marshal(lc)
		return out
	}
	shown := model.LinksPrefix + f.String()
	p := planPutBack([]model.Change{
		{Row: r, Field: shown, After: link([]uuid.UUID{b}, nil)},
		{Row: r, Field: shown, After: link(nil, []uuid.UUID{b})},
		{Row: r, Field: shown, After: link(nil, []uuid.UUID{c})},
	})
	fl := p.links[f]
	if fl == nil {
		t.Fatalf("no links to put back for the field")
	}
	if !slices.Contains(fl.Remove, model.Link{From: r, To: b}) {
		t.Errorf("r-b, first made after the point, isn't taken away: %v", fl.Remove)
	}
	if !slices.Contains(fl.Add, model.Link{From: r, To: c}) {
		t.Errorf("r-c, first taken away after the point, isn't made again: %v", fl.Add)
	}
}

func TestPlanPutBack_ColumnsLeftAsTheyAre(t *testing.T) {
	r := uuid.New()
	p := planPutBack([]model.Change{{Row: r, Field: model.FieldColumn, Before: raw(`{}`), After: raw(`{}`)}})
	if len(p.cells)+len(p.back)+len(p.gone)+len(p.keys)+len(p.links) != 0 {
		t.Errorf("a column's change planned a write: %+v", p)
	}
}

// TestRestoreOps_ScopeTablesWrite: both put backs are writes a token needs
// tables:write for, taken back by putting back again.
func TestRestoreOps_ScopeTablesWrite(t *testing.T) {
	byName := map[string]v1api.Op{}
	for _, op := range APIOps() {
		byName[op.Name] = op
	}
	for _, c := range []struct{ name, path string }{
		{"tables.row.restore", "/tables/{id}/rows/{row}/restore"},
		{"tables.rows.restore_to", "/tables/{id}/rows/restore-to"},
	} {
		op, ok := byName[c.name]
		if !ok {
			t.Errorf("%s isn't published", c.name)
			continue
		}
		if op.Method != http.MethodPost || op.Path != c.path || op.Scope != apiTokenBusiness.ScopeTablesWrite || op.Behaviour.ReadOnly || op.Reach == nil {
			t.Errorf("%s is %s %s (%s, read-only %v), want POST %s (tables:write)", c.name, op.Method, op.Path, op.Scope, op.Behaviour.ReadOnly, c.path)
		}
		if !op.Behaviour.Recoverable || !slices.Contains(op.UndoneBy, "tables.row.restore") {
			t.Errorf("%s isn't said to be taken back by a put back: %+v %v", c.name, op.Behaviour, op.UndoneBy)
		}
	}
}

// putBackReads stands in for the model's CountSince and ChangesSince: a table
// with changes and rows changed since the time, each counted no further than
// one past its bound, as the bounded count does. readN, when set, is what the
// read finds (changes that landed between the count and the read).
type putBackReads struct {
	changes, rows, readN int
	maxChanges, maxRows  int
	limit                int
	calls                []string
}

func (r *putBackReads) count(_ context.Context, _ uuid.UUID, _ time.Time, maxChanges, maxRows int) (int, int, error) {
	r.calls = append(r.calls, "count")
	r.maxChanges, r.maxRows = maxChanges, maxRows
	return min(r.changes, maxChanges+1), min(r.rows, maxRows+1), nil
}

func (r *putBackReads) read(_ context.Context, _ uuid.UUID, _ time.Time, limit int) ([]model.Change, error) {
	r.calls = append(r.calls, "read")
	r.limit = limit
	n := r.changes
	if r.readN > 0 {
		n = r.readN
	}
	return make([]model.Change, min(n, limit)), nil
}

// The caps of a table's put back (MAIN 08:4x 20 Nov, held 11:4x 21 Nov):
// 20,000 changes since the time (past them the count and the read run over
// 300 ms on Postgres 12, even through migration 616's index) and 10,000 rows. The bounded count answers first: past either cap the put
// back is refused, and its changes are never read.
func TestChangesToPutBack_CountRefusesBeforeTheRead(t *testing.T) {
	for _, c := range []struct {
		name          string
		changes, rows int
		want          error
	}{
		{"20,001 changes", 20001, 50, errPutBackTooLong},
		{"200,000 changes", 200000, 50, errPutBackTooLong},
		{"10,001 rows", 15000, 10001, errPutBackTooMany},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &putBackReads{changes: c.changes, rows: c.rows}
			_, err := changesToPutBack(context.Background(), uuid.New(), time.Now(), r.count, r.read)
			if !errors.Is(err, c.want) {
				t.Fatalf("err %v, want %v", err, c.want)
			}
			if !slices.Equal(r.calls, []string{"count"}) {
				t.Errorf("calls %v, want the count alone: a refused put back never reads its changes", r.calls)
			}
		})
	}
}

// Past both caps the changes' refusal is the one a person sees, whatever the
// plan. The count's changes are then one past their cap under any plan, but
// its rows are those among the first 20,001 changes the plan reached, so a
// rows check first could answer either way. At or under the changes' cap the
// count holds every change since, and its rows are exact.
func TestChangesToPutBack_PastBothCapsTheChangesRefusalWins(t *testing.T) {
	for _, c := range []struct {
		name          string
		changes, rows int
	}{
		{"20,001 changes over 10,001 rows", 20001, 10001},
		{"200,000 changes over 50,000 rows", 200000, 50000},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &putBackReads{changes: c.changes, rows: c.rows}
			_, err := changesToPutBack(context.Background(), uuid.New(), time.Now(), r.count, r.read)
			if !errors.Is(err, errPutBackTooLong) {
				t.Fatalf("err %v, want %v: past both caps the changes refuse it", err, errPutBackTooLong)
			}
			if !slices.Equal(r.calls, []string{"count"}) {
				t.Errorf("calls %v, want the count alone: a refused put back never reads its changes", r.calls)
			}
		})
	}
}

// At the cap the changes are read, bounded by the cap too.
func TestChangesToPutBack_ReadsUpToTheCap(t *testing.T) {
	r := &putBackReads{changes: 20000, rows: 10000}
	all, err := changesToPutBack(context.Background(), uuid.New(), time.Now(), r.count, r.read)
	if err != nil || len(all) != 20000 {
		t.Fatalf("got %d changes, %v; want all 20,000", len(all), err)
	}
	if !slices.Equal(r.calls, []string{"count", "read"}) {
		t.Errorf("calls %v, want the count, then the read", r.calls)
	}
	if r.maxChanges != 20000 || r.maxRows != 10000 || r.limit != 20001 {
		t.Errorf("count bounded at %d changes and %d rows, read at %d; want 20000, 10000 and 20001", r.maxChanges, r.maxRows, r.limit)
	}
}

// Changes that land between the count and the read are caught by the read's
// own bound: still refused, and nothing is planned.
func TestChangesToPutBack_ReadPastTheCapRefuses(t *testing.T) {
	r := &putBackReads{changes: 20000, rows: 10, readN: 20500}
	if all, err := changesToPutBack(context.Background(), uuid.New(), time.Now(), r.count, r.read); !errors.Is(err, errPutBackTooLong) || all != nil {
		t.Fatalf("got %d changes, %v; want it refused", len(all), err)
	}
}

// A refusal past a cap names the limit and what to do instead.
func TestPutBackRefusals_NameTheLimitAndWhatToDo(t *testing.T) {
	for _, c := range []struct {
		err   error
		limit string
	}{
		{errPutBackTooLong, "20,000 changes"},
		{errPutBackTooMany, "10,000 rows"},
	} {
		if msg := c.err.Error(); !strings.Contains(msg, c.limit) || !strings.Contains(msg, "pick a later time") {
			t.Errorf("%q: want it to name %q and say to pick a later time", msg, c.limit)
		}
	}
}

// A put back whose linked tables can't be read is the store's failure (5xx),
// never the person's limit: before CR-576 FIX-2 the lookup's error was
// dropped, every link counted as skipped, and the cells, rows and order were
// still written with a 200. Both callers return putBackLinks' error before
// their first write (the change set, ApplyPutBack, ApplyPutBackBatches, the
// preview's read), so it hands back nothing to write.
func TestPutBackLinks_AFailedTableLookupIsTheStoresFailure(t *testing.T) {
	r, b, c := uuid.New(), uuid.New(), uuid.New()
	f, other := uuid.New(), uuid.New()
	link := func(add, remove []uuid.UUID) json.RawMessage {
		type sl struct{ Field, From, To uuid.UUID }
		lc := map[string]any{"link_field": f}
		var a, rm []sl
		for _, to := range add {
			a = append(a, sl{f, r, to})
		}
		for _, to := range remove {
			rm = append(rm, sl{f, r, to})
		}
		lc["add"], lc["remove"] = a, rm
		out, _ := json.Marshal(lc)
		return out
	}
	shown := model.LinksPrefix + f.String()
	p := planPutBack([]model.Change{
		{Row: r, Field: shown, After: link([]uuid.UUID{b}, nil)},
		{Row: r, Field: shown, After: link(nil, []uuid.UUID{c})},
	})
	if len(p.links) == 0 {
		t.Fatalf("the plan holds no links to put back")
	}
	fields := []*model.Field{{Id: f, Type: model.FieldRelation, Config: `{"relation_target":"table","table_id":"` + other.String() + `"}`}}
	var asked [][]uuid.UUID
	failing := func(_ context.Context, ids []uuid.UUID) ([]*model.DataTable, error) {
		asked = append(asked, ids)
		return nil, errors.New("connection refused")
	}
	links, linked, skipped, err := putBackLinks(context.Background(), Actor{UserID: uuid.New()}, fields, p, failing)
	if len(asked) != 1 || !slices.Equal(asked[0], []uuid.UUID{other}) {
		t.Fatalf("lookups %v, want one for the linked table %v", asked, other)
	}
	if !IsStoreFailed(err) {
		t.Fatalf("err %v, want the store's failure (5xx): a failed lookup isn't the person's limit", err)
	}
	if links != nil || linked != nil || skipped != 0 {
		t.Errorf("links %v, linked %v, skipped %d: want nothing handed back to write or count", links, linked, skipped)
	}
}
