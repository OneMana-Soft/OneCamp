//go:build integration
// +build integration

package integration_test

// Wall-time budgets: the one place a test under tests/integration holds a
// read to a time (wallbudget_guard_test.go fails any other).
//
// WHAT A BUDGET IS FOR. Where a budget guards WORK (an extra query, N+1 round
// trips, rows read that should have been cut), the test counts that work and
// asserts the count: counts don't depend on the machine. The time is left to
// guard SPEED: the same work done slower (a lost index, a worse plan, a read
// that got several times heavier). A budget can catch a read several times
// slower than today; it can't catch 20%, and isn't meant to.
//
// WHY A REFERENCE READ, IN THE SAME WINDOW. The budgets were set on the
// laptop (32 threads): the Dgraph table on 18-19 Oct 2026 at loads 27 to 57,
// the forecast's on 29 Oct. The reference reads' quiet p95s were measured on
// the SR650 (28 cores, 56 threads) on 5 Dec. GitHub's private runner has 2
// vCPUs, and Go, Postgres and Dgraph share them. Two scales missed that
// (5 Dec 2026, GHA-B9): the load average, which is absolute (2.2 on two
// saturated CPUs reads as idle), and a quiet median of a 1 ms lookup, which
// runs alone and so never meets the contention a 260 to 900 ms read meets
// when Dgraph spreads its work over the CPUs there are. Both printed x1.00
// while the reads ran 10 to 20% over on every private run.
//
// So each read is timed beside a reference read: raw DQL over the test's own
// data (no code under test, so no change to that code moves it), of the same
// kind of work as the reads it judges. The two run interleaved, one of each
// in turn, in one window, and the budget is scaled by the reference's p95
// over its quiet p95 (the reference machine's), p95 against p95: whatever
// slows the read in that window (fewer CPUs, a burst, a slower disk) slows
// the reference too. The scale is never under 1 (a faster machine keeps the
// budget as written) nor over wallMaxScale. A read over its scaled budget is
// measured once more, reference and all, and fails only if over again. So
// is a window whose reference had a burst of its own (its p95 over
// wallBurstRatio times its p50): a few slow runs of the reference alone say
// nothing of the machine, and would stretch the budget up to the cap.
//
// The load average is read only to log it, and as a read's optional "not
// judged above" cutoff; it never scales a budget.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/initializers/dgraphInit"
)

const (
	budgetWarmups = 3
	budgetRuns    = 20
	// wallMaxScale bounds how far a slow or busy machine stretches a budget.
	wallMaxScale = 8.0
	// wallBurstRatio: a window whose reference p95 is over 3 times the
	// reference's own p50 had a burst in the reference alone, and is
	// measured once more (status wallRefBurst), as an OVER is. A burst in
	// the second window after an OVER in the first is OVER (only the first
	// could judge the read); a burst in both windows stands as the status,
	// not a failure (the next run judges the read). On the SR650
	// one window in about 140 had docs.top.workspace's reference at 226.95
	// ms against its usual ~33, the read at its usual speed (148 ms): x8.00,
	// so a read 27 times slower would have passed (CODE-REVIEWER-822, 5 Dec
	// 2026). A busier machine lifts the reference's p50 with its tail: its
	// p95 was 1.09 to 2.37 times its p50 on the SR650 at loads 20 to 54 (94
	// windows), and 1.05 to 2.73 on one core of it (2 threads, GOMAXPROCS=2,
	// 47 windows; board.column's the highest), 5 Dec 2026. A burst is only
	// measured again, never failed for itself, so a runner near 3 pays
	// time, not a red run.
	wallBurstRatio = 3.0
	wallRefBurst   = "REFERENCE BURST"
)

// wallRef is a reference read: Read does the same work every call, and
// Quiet is its p95 on the reference machine, under which budgets apply as
// written.
type wallRef struct {
	Name  string
	Quiet time.Duration
	Read  func(ctx context.Context) error
}

// wallRead is one read held to a budget.
type wallRead struct {
	Name   string
	Budget time.Duration // the p95 it may take at the reference's quiet speed
	Target time.Duration // a sensible target it is over today (KNOWN-OVER); 0 when it isn't
	// NotJudgedAbove, when set, is the load over which the time isn't judged.
	NotJudgedAbove float64
	Run            func(ctx context.Context) (items int, err error)
}

// wallWindow is what one window measured: the reference's p50 and p95, its
// quiet p95, and the load (logged; never a scale).
type wallWindow struct {
	RefP50, RefP95, Quiet time.Duration
	Load                  float64
}

// wallVerdict is the judging rule's answer.
type wallVerdict struct {
	Scale         float64
	Limit, Target time.Duration
	Status        string // OK, KNOWN-OVER ..., OVER, REFERENCE BURST, NOT JUDGED
}

// again says the window is measured once more: the read was over, or the
// reference had a burst of its own.
func (v wallVerdict) again() bool { return v.Status == "OVER" || v.Status == wallRefBurst }

// judgeWall is the judging rule: the read's p95 against its budget times
// the reference's slowdown in the same window, unless the reference had a
// burst of its own in it (wallBurstRatio).
func judgeWall(p95 time.Duration, r wallRead, w wallWindow) wallVerdict {
	scale := min(max(float64(w.RefP95)/float64(w.Quiet), 1), wallMaxScale)
	v := wallVerdict{Scale: scale, Limit: time.Duration(float64(r.Budget) * scale), Status: "OK"}
	if r.Target != 0 {
		v.Target = time.Duration(float64(r.Target) * scale)
	}
	switch {
	case r.NotJudgedAbove > 0 && w.Load > r.NotJudgedAbove:
		v.Status = "NOT JUDGED"
	case p95 > v.Limit:
		v.Status = "OVER"
	case float64(w.RefP95) > wallBurstRatio*float64(w.RefP50):
		v.Status = wallRefBurst
	case v.Target != 0 && p95 > v.Target:
		v.Status = fmt.Sprintf("KNOWN-OVER %.1fx target", float64(p95)/float64(v.Target))
	}
	return v
}

// wallResult is one read's measurement, as the log line and
// DGRAPH_BUDGET_OUT show it.
type wallResult struct {
	Query    string  `json:"query"`
	Tier     string  `json:"tier,omitempty"`
	P50ms    float64 `json:"p50_ms"`
	P95ms    float64 `json:"p95_ms"`
	BudgetMS float64 `json:"budget_ms"`
	Scale    float64 `json:"scale"`
	TargetMS float64 `json:"target_ms,omitempty"`
	Trips    int     `json:"trips"`
	Items    int     `json:"items"`
	Status   string  `json:"status"`
	Load1    string  `json:"load1"`
	RefMS    float64 `json:"reference_p95_ms"`
	RefP50ms float64 `json:"reference_p50_ms"`
	Attempts int     `json:"attempts"`
}

// Over says the read was over its scaled budget twice.
func (r wallResult) Over() bool { return r.Status == "OVER" }

// measureWall measures r beside ref, judges it, measures once more if it
// was over or the reference had a burst, and logs one line. trips (may be nil) counts the round trips of
// one call of r, made apart from the timed runs; measureOnly judges nothing.
func measureWall(ctx context.Context, t *testing.T, tier string, r wallRead, ref wallRef, trips *roundTrips, measureOnly bool) wallResult {
	t.Helper()
	var res, first wallResult
	for attempt := 1; ; attempt++ {
		for i := 0; i < budgetWarmups; i++ {
			wallRun(t, ref, r)
		}
		var before int64
		if trips != nil {
			before = trips.n.Load()
		}
		items, err := r.Run(ctx)
		if err != nil {
			t.Fatalf("%s: %v", r.Name, err)
		}
		perCall := 0
		if trips != nil {
			perCall = int(trips.n.Load() - before)
		}
		times, refs := make([]time.Duration, budgetRuns), make([]time.Duration, budgetRuns)
		for i := range times {
			// One of each in turn, the order swapped each time, so neither
			// always runs on the other's warm caches.
			if i%2 == 0 {
				refs[i] = timeRef(ctx, t, ref)
				times[i] = timeRead(ctx, t, r)
			} else {
				times[i] = timeRead(ctx, t, r)
				refs[i] = timeRef(ctx, t, ref)
			}
		}
		sort.Slice(times, func(a, b int) bool { return times[a] < times[b] })
		sort.Slice(refs, func(a, b int) bool { return refs[a] < refs[b] })
		loadText := load1()
		load, _ := strconv.ParseFloat(loadText, 64)
		p95, refP50, refP95 := percentile(times, 0.95), percentile(refs, 0.5), percentile(refs, 0.95)
		v := judgeWall(p95, r, wallWindow{RefP50: refP50, RefP95: refP95, Quiet: ref.Quiet, Load: load})
		if measureOnly && v.again() {
			v.Status = "MEASURED"
		}
		res = wallResult{Query: r.Name, Tier: tier, P50ms: ms(percentile(times, 0.5)), P95ms: ms(p95), BudgetMS: ms(v.Limit),
			Scale: math.Round(v.Scale*100) / 100, TargetMS: ms(v.Target), Trips: perCall, Items: items, Status: v.Status,
			Load1: loadText, RefMS: ms(refP95), RefP50ms: ms(refP50), Attempts: attempt}
		round := func(d time.Duration) time.Duration { return d.Round(10 * time.Microsecond) }
		if attempt == 2 && v.Status == wallRefBurst && first.Over() {
			// The burst stretched this window's limit, so it can't judge
			// the read; the first window, the only one that could, said
			// OVER. That stands, with the first window's numbers.
			t.Logf("%s: the reference %s burst in the second window (p95 %v against its p50 %v), so the first window's OVER stands", r.Name, ref.Name, round(refP95), round(refP50))
			res = first
			res.Attempts = 2
			break
		}
		if !v.again() || attempt == 2 {
			break
		}
		first = res
		if v.Status == wallRefBurst {
			t.Logf("%s: the reference %s ran p95 %v against its p50 %v, over %gx: a burst in the reference alone, so x%.2f says nothing of the machine (load %s); measuring once more", r.Name, ref.Name, round(refP95), round(refP50), wallBurstRatio, v.Scale, loadText)
		} else {
			t.Logf("%s: p95 %v over %v (x%.2f by the reference %s at p95 %v, load %s); measuring once more", r.Name, round(p95), round(v.Limit), v.Scale, ref.Name, round(refP95), loadText)
		}
	}
	t.Logf("budget %-20s %s p50=%7.2fms p95=%7.2fms budget=%7.2fms (x%.2f) trips=%d items=%d ref=%.2fms refp50=%.2fms load=%s %s",
		res.Query, res.Tier, res.P50ms, res.P95ms, res.BudgetMS, res.Scale, res.Trips, res.Items, res.RefMS, res.RefP50ms, res.Load1, res.Status)
	return res
}

func wallRun(t *testing.T, ref wallRef, r wallRead) {
	t.Helper()
	ctx := context.Background()
	timeRef(ctx, t, ref)
	timeRead(ctx, t, r)
}

func timeRead(ctx context.Context, t *testing.T, r wallRead) time.Duration {
	t.Helper()
	start := time.Now()
	if _, err := r.Run(ctx); err != nil {
		t.Fatalf("%s: %v", r.Name, err)
	}
	return time.Since(start)
}

func timeRef(ctx context.Context, t *testing.T, ref wallRef) time.Duration {
	t.Helper()
	start := time.Now()
	if err := ref.Read(ctx); err != nil {
		t.Fatalf("the reference read (%s): %v", ref.Name, err)
	}
	return time.Since(start)
}

// projectTasksRef is the reference read for reads over projects and their
// tasks: every task of the project, with its name, status and dates.
func projectTasksRef(project string, least int, quiet time.Duration) wallRef {
	return dqlRef(fmt.Sprintf("a project's %d+ tasks", least), least, quiet,
		`query r($p: string) { r(func: eq(project_uuid, $p)) { project_tasks { uid task_name task_status task_start_date task_due_date } } }`,
		map[string]string{"$p": project})
}

// dqlRef is a reference read of raw DQL, its answer decoded. It fails when
// the answer holds fewer than least nodes, so data that went missing can't
// make the reference cheap.
func dqlRef(name string, least int, quiet time.Duration, q string, vars map[string]string) wallRef {
	return wallRef{Name: name, Quiet: quiet, Read: func(ctx context.Context) error {
		txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
		defer func() { _ = txn.Discard(ctx) }()
		resp, err := txn.QueryWithVars(ctx, q, vars)
		if err != nil {
			return err
		}
		var out any
		if err := json.Unmarshal(resp.Json, &out); err != nil {
			return err
		}
		if n := countNodes(out); n < least {
			return fmt.Errorf("%d nodes read, want %d or more", n, least)
		}
		return nil
	}}
}

// countNodes counts the objects with a uid in a decoded answer.
func countNodes(v any) int {
	n := 0
	switch x := v.(type) {
	case map[string]any:
		if _, ok := x["uid"]; ok {
			n++
		}
		for _, e := range x {
			n += countNodes(e)
		}
	case []any:
		for _, e := range x {
			n += countNodes(e)
		}
	}
	return n
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

func ms(d time.Duration) float64 { return math.Round(float64(d)/1e4) / 100 }

// load1 is the one-minute load average, for the log and NotJudgedAbove.
func load1() string {
	b, _ := os.ReadFile("/proc/loadavg")
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return "?"
	}
	return f[0]
}
