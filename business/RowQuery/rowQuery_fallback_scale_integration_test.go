//go:build integration

package business_test

// A walk past its budget at 100,000 rows (V-1249): what each window of a
// listing sends Postgres and reads, for a sort that walks within its budget,
// one whose first walk runs out of time, and a filter whose walks always do.
// Each listing is read twice, the first time after the fill and again.
//
// Run: integ_rel.sh <worktree> <log> '^(TestAFallbackWindowsAt100k)$' with PKGS='./business/RowQuery/'

import (
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	query "github.com/akashc777/OneCamp/business/QuerySpec"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
)

// statements counts the statements the test's own goroutine, and the
// goroutines it starts, send on the connection newBudgetTableOf traces: a
// loop or a goroutine an earlier test left never lands in it (ownwork.go).
// A test that traces its table sets a new one; until then it is a counter
// nothing traces, so a window on an untraced table counts none (readWindows).
var statements = new(integration.OwnStatements)

func TestAFallbackWindowsAt100k(t *testing.T) {
	statements = integration.NewOwnStatements()
	b := newBudgetTableOf(t, 100000, statements)
	integration.SetupRedis(t)
	f := func(m *model.Field) string { return "field:" + m.Id.String() }
	who := accessBusiness.Subject{UserUUID: b.me.String()}
	byAmount := query.Spec{Sorts: []query.Sort{{Field: f(b.amount), Desc: true}}}
	blocked := query.Spec{
		Filter: &query.Filter{Field: f(b.status), Operator: query.OperatorIs, Values: []query.Value{{Text: "Blocked"}}},
		Sorts:  byAmount.Sorts,
	}
	cases := []struct {
		name    string
		spec    query.Spec
		budgets []time.Duration
		redis   bool
		// rewalks is how many windows walk again after a time-out.
		rewalks int
	}{
		{"(1) walks within budget", byAmount, []time.Duration{walkAtLeisure}, true, 0},
		{"(2) first walk times out", byAmount, []time.Duration{timesOut, walkAtLeisure}, true, 3},
		{"(2) first walk times out, no Redis", byAmount, []time.Duration{timesOut, walkAtLeisure}, false, 3},
		{"(3) walks always time out", blocked, []time.Duration{timesOut}, true, 1},
	}
	t.Logf("%-38s %-5s %-3s %-6s %-6s %6s %8s %5s %8s %7s", "case", "pass", "win", "given", "hands", "stmts", "entries", "seqsc", "tuples", "ms")
	for _, c := range cases {
		for _, pass := range []string{"first", "again"} {
			ws := func() []windowRead {
				if !c.redis {
					was := redisInit.RedisClient
					redisInit.RedisClient = nil
					defer func() { redisInit.RedisClient = was }()
				}
				return readWindows(t, b, who, c.spec, 4, c.budgets, true)
			}()
			rewalks := 0
			for i, w := range ws {
				t.Logf("%-38s %-5s %-3d %-6s %-6s %6d %8d %5d %8d %7.1f", c.name, pass, i+1, w.in, cursorKindOf(t, w.next), w.stmts, w.reads.indexTuples, w.reads.seqScans, w.reads.seqTuples, float64(w.took.Microseconds())/1000)
				if i > 0 && w.in == "walk" && c.budgets[0] == timesOut {
					rewalks++
					if c.budgets[min(i, len(c.budgets)-1)] != timesOut && (w.reads.indexTuples > windowEntries || w.reads.seqScans != 0) {
						t.Errorf("%s, %s: window %d walked again, reading %d index entries and the table through %d times", c.name, pass, i+1, w.reads.indexTuples, w.reads.seqScans)
					}
				}
			}
			if rewalks != c.rewalks {
				t.Errorf("%s, %s: %d windows walked again after a time-out, want %d", c.name, pass, rewalks, c.rewalks)
			}
		}
	}
}
