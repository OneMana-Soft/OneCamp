//go:build integration

package business_test

// A view's ladder (ladder.go, airtable-16) is read only while it is fresh:
// rows added, removed or moved above a jump's place after the ladder was
// made shift every rung below them, so the jump after them reads its place
// from the top (the one query's) and lands where the view's rows now are,
// with no row wrong or twice; the ladder made again then serves the next
// jump, exactly. And a jump with a fresh ladder reads a rung of rows and its
// own, at any depth.
//
// A counted first window makes the ladder only when no fresh one is stored:
// with no write between, a second makes none (CODE-REVIEWER-875 item 2). And
// the table's own order (no sort) keeps a trashed row's place, where a
// sort's puts it after every row with a value: rows trashed above the place
// there move every rung below them, so a ladder that counted trashed rows
// would land the jump late (875 item 4).
//
// Run: integ_rel.sh <worktree> <log> '^TestAJumpNeverReadsAStaleLadder$' with PKGS='./business/RowQuery/'

import (
	"fmt"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	rowQuery "github.com/akashc777/OneCamp/business/RowQuery"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestAJumpNeverReadsAStaleLadder(t *testing.T) {
	b := newBudgetTable(t)
	integration.SetupRedis(t)
	ctx := b.ctx
	who := accessBusiness.Subject{UserUUID: b.me.String()}
	owner := dataTable.Actor{UserID: b.me}
	l := listReader{t: t, ctx: ctx, who: who}
	scope := query.Scope{Kind: query.ScopeTable, ID: b.tb.Id.String()}
	spec := query.Spec{Scope: scope, Sorts: []query.Sort{{Field: "field:" + b.amount.Id.String(), Desc: true}}}
	const at = 12345

	// jump reads the window at the place in spec's order, says which path it
	// went on by and how many index entries it read.
	jump := func(name string, spec query.Spec, want []string) (kind string, entries int64) {
		t.Helper()
		before := readsNow(ctx, t)
		res, err := query.Queries.Run(rowQuery.WithCount(ctx), who, spec, query.Page{Size: windowSize, At: at})
		if err != nil {
			t.Fatalf("%s: the window at %d: %v", name, at, err)
		}
		entries = readsNow(ctx, t).indexTuples - before.indexTuples
		l.same(fmt.Sprintf("%s: the window at %d", name, at), res.IDs, want[at:at+windowSize])
		read := at + len(res.IDs)
		on := l.window(spec, res.Next)
		l.same(fmt.Sprintf("%s: on from the window at %d", name, at), on.IDs, want[read:read+windowSize])
		return cursorKindOf(t, res.Next), entries
	}

	// The counted first window makes the view's ladder, once; the same
	// count again, with no write between, finds it stored and makes none.
	made, restore := rowQuery.CountLadderBuilds()
	defer restore()
	first, err := query.Queries.Run(rowQuery.WithCount(ctx), who, spec, query.Page{Size: windowSize})
	if err != nil || first.Total < at+2*windowSize || cursorKindOf(t, first.Next) != "walk" {
		t.Fatalf("the first window: %v, %d rows in all, going on as %q; want a walk over more than %d", err, first.Total, cursorKindOf(t, first.Next), at+2*windowSize)
	}
	rowQuery.WaitForLadders()
	if n := made(); n != 1 {
		t.Fatalf("the counted first window made the ladder %d times; want once", n)
	}
	if again, err := query.Queries.Run(rowQuery.WithCount(ctx), who, spec, query.Page{Size: windowSize}); err != nil || again.Total != first.Total {
		t.Fatalf("the first window again: %v, %d rows in all; want %d", err, again.Total, first.Total)
	}
	rowQuery.WaitForLadders()
	if n := made(); n != 1 {
		t.Fatalf("the first window counted again, with no write between, made the ladder again (%d made in all); want none, a fresh one is stored", n)
	}
	all := l.oneQuery(spec, "")
	if kind, entries := jump("fresh", spec, all); kind != "walk" || entries > jumpBudget {
		t.Fatalf("fresh: the jump went on as %q after %d index entries; want a walk from a rung within %d", kind, entries, jumpBudget)
	}

	// Above the place: seven rows that sort first, three of the first rows
	// gone, and one moved from the top to the bottom.
	top := all[0]
	for i := 0; i < 7; i++ {
		if _, err := dataTable.CreateRow(ctx, b.tb.Id, dataTable.RowInput{Values: map[string]interface{}{b.amount.Id.String(): float64(1e9 + i)}}, owner); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range all[100:103] {
		if _, err := dataTable.DeleteRow(ctx, b.tb.Id, uuid.MustParse(id), owner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dataTable.PatchRow(ctx, b.tb.Id, uuid.MustParse(top), map[string]interface{}{b.amount.Id.String(): float64(-1e9)}, owner); err != nil {
		t.Fatal(err)
	}
	now := l.oneQuery(spec, "")
	if len(now) != len(all)+4 || now[len(now)-1] != top {
		t.Fatalf("after the writes: %d rows, the last %s; want %d, the last %s", len(now), now[len(now)-1], len(all)+4, top)
	}
	shifted := 0
	for i := at; i < at+windowSize; i++ {
		if now[i] != all[i] {
			shifted++
		}
	}
	if shifted == 0 {
		t.Fatalf("the writes above the place left its window as it was: the test proves nothing")
	}

	// The stale ladder is never read: the jump is the one query's, exactly
	// where the rows now are, and it makes the ladder again.
	if kind, _ := jump("stale", spec, now); kind != "sql" {
		t.Fatalf("stale: the jump went on as %q; want the one query's (sql), its ladder unread", kind)
	}
	rowQuery.WaitForLadders()
	if kind, entries := jump("made again", spec, now); kind != "walk" || entries > jumpBudget {
		t.Fatalf("made again: the jump went on as %q after %d index entries; want a walk from a rung within %d", kind, entries, jumpBudget)
	}

	// The table's own order: its ladder made, then five rows trashed above
	// the place. They keep their place in that order, so the place's rows
	// move up five; the ladder made again must leave them out, or every rung
	// past them, and the jump, lands five rows late.
	own := query.Spec{Scope: scope}
	if _, err := query.Queries.Run(rowQuery.WithCount(ctx), who, own, query.Page{Size: windowSize}); err != nil {
		t.Fatalf("the own order's first window: %v", err)
	}
	rowQuery.WaitForLadders()
	ownAll := l.oneQuery(own, "")
	if kind, entries := jump("own order, fresh", own, ownAll); kind != "walk" || entries > jumpBudget {
		t.Fatalf("own order, fresh: the jump went on as %q after %d index entries; want a walk from a rung within %d", kind, entries, jumpBudget)
	}
	for _, id := range ownAll[200:205] {
		if _, err := dataTable.DeleteRow(ctx, b.tb.Id, uuid.MustParse(id), owner); err != nil {
			t.Fatal(err)
		}
	}
	ownNow := l.oneQuery(own, "")
	if len(ownNow) != len(ownAll)-5 || ownNow[at] != ownAll[at+5] {
		t.Fatalf("after trashing five rows above the place: %d rows, the place's row %s; want %d, %s", len(ownNow), ownNow[at], len(ownAll)-5, ownAll[at+5])
	}
	if kind, _ := jump("own order, stale", own, ownNow); kind != "sql" {
		t.Fatalf("own order, stale: the jump went on as %q; want the one query's (sql), its ladder unread", kind)
	}
	rowQuery.WaitForLadders()
	if kind, entries := jump("own order, made again", own, ownNow); kind != "walk" || entries > jumpBudget {
		t.Fatalf("own order, made again: the jump went on as %q after %d index entries; want a walk from a rung within %d", kind, entries, jumpBudget)
	}
	if n := made(); n < 4 {
		t.Fatalf("%d ladders made in all; want at least 4 (the sort's twice, the own order's twice)", n)
	}
}
