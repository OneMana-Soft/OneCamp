//go:build integration
// +build integration

package integration_test

// Per-query budgets for the graph's hot reads, measured on a workspace built
// at a known size (tests/integration/dgfixture).
//
// HOW A PACKAGE ADDS A QUERY (DG4, DG5, DG7, DG9, DG10 and on):
//
//  1. Add a runner to budgetRunners (dgraph_budget_queries_test.go) that
//     calls the real domain or business function on the fixture and returns
//     how many things it read. If the fixture lacks the shape the read needs,
//     add it to dgfixture (and its unit tests) rather than seeding here.
//  2. Add one line to dgraphBudgets below: its name, tier, p95 budget,
//     round trips and why. Measure first (DGRAPH_BUDGET_MEASURE=1 prints
//     every read's p50, p95 and trips and asserts nothing), then set the
//     budget with headroom: about three times the quiet p95, never less
//     than budgetFloor. Measuring runs every runner, so a read with no
//     line yet (or a tier with none, as scale has today) is measured too.
//  3. A read over a sensible target but not yet fixed gets that target in
//     Target and today's ceiling in P95: it is reported KNOWN-OVER and fails
//     only past its ceiling. Fixing it lowers P95 toward Target (the
//     ratchet); once under, drop Target.
//  4. Trips is exact: the Dgraph round trips one call makes. An N+1 fix
//     shows here first, and a read that must stay one query for 10 items and
//     for 500 gets a line for each (see doc.access.10 and doc.access.500).
//
// WHY BUDGETS DON'T FLAKE ON A SHARED MACHINE OR A SMALL ONE. Every read is
// measured by measureWall (wallbudget_test.go): it warms up, then runs
// budgetRuns times interleaved with the reference read (the big board's
// tasks, raw DQL), and its p95 is held to its budget times the reference's
// p95 over boardTasksQuiet, never less than 1x nor more than wallMaxScale; a
// read over is measured once more and fails only if over again. Round trips
// are counted, not timed, so their assertion is exact; what a read keeps is
// counted by its runner (items). Budgets have honest headroom (step 2
// above). A budget can still catch a read several times slower than today;
// it cannot catch 20%, and isn't meant to.
//
// Run: integ_rel.sh <wt> <log> '^TestDgraphQueryBudgets$'
// The scale tier: DGRAPH_FIXTURE_TIER=scale (most of an hour to build).

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dgraph-io/dgo/v230"
	"github.com/dgraph-io/dgo/v230/protos/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/akashc777/OneCamp/tests/integration/dgfixture"
)

// dgraphBudget is one line of the table.
type dgraphBudget struct {
	Query  string        // its runner in budgetRunners
	Tier   string        // the fixture tier it is measured on
	P95    time.Duration // fails above this, times the reference read's scale (measureWall)
	Target time.Duration // a sensible target it is over today (KNOWN-OVER); 0 when it isn't
	Trips  int           // Dgraph round trips one call makes, exactly
	Why    string
}

// dgraphBudgets is the table: one line a query a tier. Budgets and targets
// were set in the old calibration's ms, 18-19 Oct 2026, on the laptop: a
// read's p95 divided by how much slower than a reference lookup the machine
// was when it ran. Each budget is about three times the worst calibrated p95
// of two measured runs (loads 27 to 57), never under budgetFloor; the
// calibrated p95s are in the comment after each line, and the raw numbers in
// that commit. They now apply as written at boardTasksQuiet and scale by
// measureWall's reference read.
var dgraphBudgets = []dgraphBudget{
	{"profile.viewer", "small", 75 * time.Millisecond, 0, 1, "§1.5 1: every request on a Redis miss; channels, projects, teams, DMs with participants, 3 task counts"}, // 23
	{"user.byuuid", "small", budgetFloor, 0, 1, "GetDgraphUserInfoByUUID: no cache, 92 call sites; measured 15/20 ms p50/p95 at a load of 88, one trip, so no cache (DG4)"},
	{"profile.superposter", "small", budgetFloor, 0, 1, "the same read for 20k posts: user_posts has no block, so none are read (the runner fails if that changes)"},           // 9
	{"channel.latest", "small", 200 * time.Millisecond, 0, 1, "§1.5 2: #general's newest page, ordered over its ~14k posts"},                                                   // 43, then 94 at a load of 52
	{"channel.older", "small", 250 * time.Millisecond, 0, 1, "§1.5 2: a page from the middle of #general's history"},                                                           // 55, then 115 at a load of 52
	{"dm.latest", "small", 110 * time.Millisecond, 0, 1, "§1.5 3: the viewer's busiest DM (3,000 messages)"},                                                                   // 37
	{"group.latest", "small", budgetFloor, 0, 1, "§1.5 3: a group of the viewer's"},                                                                                            // 15
	{"sidebar.channels", "small", 300 * time.Millisecond, 0, 1, "§1.5 4: the viewer's 23 channels, each with its newest post (F3 roots it at the viewer)"},                     // 99
	{"dm.list", "small", 1200 * time.Millisecond, 100 * time.Millisecond, 1, "§1.5 5: all 83 DMs and groups with their newest message, unpaginated, @cascade; DG4 3 pages it"}, // 252, then 557 in a burst
	{"dm.list.page", "small", 250 * time.Millisecond, 0, 1, "DG4: the DM list's first page, 50 of the viewer's DMs and groups newest first by dm_last_chat_at"},
	{"inbox", "small", 100 * time.Millisecond, 0, 1, "§1.5 6: mentions, comments and reactions, 30 of each"},                                                                                                                                               // 34
	{"docs.top.workspace", "small", 500 * time.Millisecond, 100 * time.Millisecond, 2, "§1.5 7: the workspace's top level, then every row's level in one ResolveAll (DG4: was 3 trips)"},                                                                   // 165
	{"docs.top.private", "small", 300 * time.Millisecond, 0, 2, "§1.5 7: the viewer's private pages, with access (DG4: was 3 trips)"},                                                                                                                      // 96
	{"docs.top.space", "small", 150 * time.Millisecond, 0, 2, "§1.5 7: a project space's top level, with access (DG4: was 3 trips)"},                                                                                                                       // 48
	{"docs.children", "small", 300 * time.Millisecond, 0, 3, "§1.5 7: the wide page's 300 children: the parent's level, the level, its decisions (DG4: was 4 trips)"},                                                                                      // 95
	{"docs.folder", "small", 150 * time.Millisecond, 0, 3, "docs F1: a folder of 150 (pages, files, links, a folder) opened in place: its level from the folder down its children edge, never the kind index"},                                             // 49
	{"board.kanban", "small", 850 * time.Millisecond, 150 * time.Millisecond, 2, "§1.5 8: a 1,500-card board at the old default page (1,000 a column part): places, then cards; the web asks for board.kanban.first instead once it pages columns (DG4b)"}, // 277
	{"board.kanban.first", "small", 350 * time.Millisecond, 0, 2, "DG4b: the same board with the web's first page of 60 an open column part, every count kept; measured beside board.kanban in one run: p50 205 vs 431 ms, p95 270 vs 659 ms"},             // 116 quiet
	{"board.column", "small", 350 * time.Millisecond, 0, 4, "DG4b: a column's first page, then its next, two calls of places plus cards each"},                                                                                                             // 113 quiet
	{"doc.access.10", "small", budgetFloor, 0, 1, "§1.6: access for 10 docs is one query"},                                                                                                                                                                 // 17
	{"doc.access.500", "small", 300 * time.Millisecond, 0, 1, "§1.6: and for 500, still one"},                                                                                                                                                              // 94
	{"doc.backlinks", "small", 100 * time.Millisecond, 0, 1, "the doc with 2,000 backlinks: its panel's newest 50"},                                                                                                                                        // 33
	{"deps.downstream", "small", 75 * time.Millisecond, 0, 1, "moving the head of a 40-task chain (128 tasks downstream)"},                                                                                                                                 // 25
	// The work graph (DG5): one graph read, then each kind's reader once (ReadMany), however many nodes; trips count the kinds read.
	{"graph.doc.1", "small", 150 * time.Millisecond, 0, 6, "the backlinked doc, one step: 2,000 mentioners capped at 20, 40 sharing posts, its people"},                        // 47, 49
	{"graph.doc.2", "small", 200 * time.Millisecond, 0, 9, "the same, two steps: through docs, tasks and posts to their channels and projects"},                                // 55 (176 and 36 trips before channels were one read)
	{"graph.person.2", "small", 250 * time.Millisecond, 0, 10, "the super poster, two steps: a scan of 20k posts for the ones sharing a doc, their docs and tasks"},            // 72 (185 and 42 trips before)
	{"graph.channel.2", "small", 230 * time.Millisecond, 0, 8, "#general, two steps: ~14k posts, found by the scan of posts sharing a doc, never by walking them"},             // 54, 76
	{"graph.project.2", "small", 170 * time.Millisecond, 0, 9, "the 1,500-card board's project, two steps: its tasks capped at 20, then 4 an edge, and what links them (DG6)"}, // 47, 56; DG6 28 (9 trips: the messages and comments linking its tasks are two more kinds read)
	// The work graph's references (DG6): the outbox sink's read, the sink on a source in step (that read and no write), the reconciler's pages.
	{"refs.source", "small", 50 * time.Millisecond, 0, 1, "a post's body and its refers_to, by uuid"},                                                                                    // 1.7
	{"refs.reconcile.one", "small", 50 * time.Millisecond, 0, 1, "the sink on a post already in step: one read, no write"},                                                               // 1.6
	{"refs.page.message", "small", 60 * time.Millisecond, 0, 1, "the reconciler's page of 500 posts, bodies and edges"},                                                                  // 18
	{"refs.page.doc", "small", 50 * time.Millisecond, 0, 1, "the reconciler's page of 50 docs, bodies and edges"},                                                                        // 3
	{"refs.page.task", "small", 50 * time.Millisecond, 0, 1, "the reconciler's page of 500 tasks, descriptions and edges (DG15a)"},                                                       // 9
	{"graph.path.near", "small", 250 * time.Millisecond, 0, 7, "the backlinked doc to #general: one shortest block, three paths, depth 4, 25 an edge"},                                   // 75, 83
	{"graph.path.far", "small", 1400 * time.Millisecond, 0, 7, "the backlinked doc to the board's project: the search's worst case, every capped edge to depth 4"},                       // 456, 284; RELEASE-LINE ONLY until beta takes it after the tags: 7, not 6 (21 Oct: beta 7aa3a43e0 measured 7, 7, 7 and the line 6, 6, 6 and 7 with the same code; the kinds reached follow the fixture's uid order, dgraph_budget_trips_test.go)
	{"graph.expand.12", "small", 210 * time.Millisecond, 0, 9, "Ask AI's graph context: one hop from 12 hits (the 2,000-mention doc and the chain head among them), every node decided"}, // 57 p50, 69 p95 (load 19); Ask AI waits 800
	// Who knows (DG9), after its seeds: the count is one DQL read; the whole answer decides each kind once (ReadMany), counts, then names the people.
	{"whoknows.count.200", "small", 75 * time.Millisecond, 0, 1, "200 items (80 docs, 80 tasks, 40 posts): five @groupby counts, the who block and the evidence, one read"}, // 21, 18
	{"whoknows.rank.200", "small", 400 * time.Millisecond, 0, 7, "the same, as the viewer: each kind decided once (5), the count (1), the people's names (1)"},              // 51, 128
}

const (
	// budgetFloor is the least budget a line may have: a few ms of Go and
	// gRPC are noise at any load.
	budgetFloor = 50 * time.Millisecond
	// boardTasksQuiet is the reference read's (the big board's tasks)
	// quiet p95, below which the budgets apply as written. Measured on the
	// SR650 in one run (5 Dec 2026): 31 to 38 ms at loads 35 to 39 (median
	// 35, one window 50). Chosen: 25 ms, about that median times 25/37
	// (24: the step down to load 25 the removed load rule made; the budgets
	// were set at loads 27 to 57). The same rule set veryLargeRefQuiet and
	// inboxRefQuiet. With it the SR650's limits stayed near the old
	// calibration's (new over old, median 0.84; CODE-REVIEWER-822).
	boardTasksQuiet = 25 * time.Millisecond
	// boardTasksLeast is how many of the board's tasks the reference must
	// read.
	boardTasksLeast = 1000
)

// roundTrips counts the Dgraph calls made through the project's client: n
// all of them, path those on the path of the call that opened the window
// (integration.OnPath), what it made before it returned.
type roundTrips struct{ n, path atomic.Int64 }

func (c *roundTrips) intercept(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	c.n.Add(1)
	if integration.OnPath(ctx) {
		c.path.Add(1)
	}
	return invoker(ctx, method, req, reply, cc, opts...)
}

// countingClient points the project's graph client at the test's Dgraph
// through a connection that counts every call the test's own work makes,
// until t ends.
func countingClient(t *testing.T, endpoint string) *roundTrips {
	t.Helper()
	c := &roundTrips{}
	throughInterceptor(t, endpoint, c.intercept)
	return c
}

// throughInterceptor points the project's graph client at the test's Dgraph
// through a connection that runs in for every call the test's own work makes
// (integration.OwnGraphCalls, the window opening now), until t ends. Every
// other goroutine's calls go straight on, so no caller can count them.
func throughInterceptor(t *testing.T, endpoint string, in grpc.UnaryClientInterceptor) {
	t.Helper()
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(integration.OwnGraphCalls(in)),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(256<<20)))
	if err != nil {
		t.Fatalf("a counting graph client: %v", err)
	}
	live := dgraphInit.DgraphClient
	dgraphInit.DgraphClient = dgo.NewDgraphClient(api.NewDgraphClient(conn))
	t.Cleanup(func() {
		dgraphInit.DgraphClient = live
		_ = conn.Close()
	})
}

// lineRead is a line's read on the fixture, for measureWall.
func lineRead(b dgraphBudget, f *dgfixture.Fixture, run budgetRunner) wallRead {
	return wallRead{Name: b.Query, Budget: b.P95, Target: b.Target,
		Run: func(ctx context.Context) (int, error) { return run(ctx, f) }}
}

// linesFor is the tier's lines; measuring only, every runner, those with no
// line for the tier under the floor budget, so a new tier (scale) or a new
// read is measured before its line is written.
func linesFor(tier string, measureOnly bool) []dgraphBudget {
	var out []dgraphBudget
	have := map[string]bool{}
	for _, b := range dgraphBudgets {
		if b.Tier == tier {
			out = append(out, b)
			have[b.Query] = true
		}
	}
	if !measureOnly {
		return out
	}
	var rest []string
	for name := range budgetRunners {
		if !have[name] {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	for _, name := range rest {
		out = append(out, dgraphBudget{Query: name, Tier: tier, P95: budgetFloor, Trips: 1, Why: "measured only"})
	}
	return out
}

// TestDgraphBudgetTableIsWhole: every line has a runner and a reason, a
// budget no less than the floor and a known tier, and every runner a line.
func TestDgraphBudgetTableIsWhole(t *testing.T) {
	seen := map[string]bool{}
	for _, b := range dgraphBudgets {
		key := b.Query + "/" + b.Tier
		switch {
		case seen[key]:
			t.Errorf("%s has two lines", key)
		case budgetRunners[b.Query] == nil:
			t.Errorf("%s has no runner in budgetRunners", b.Query)
		case b.Tier != dgfixture.Small.Name && b.Tier != dgfixture.Scale.Name:
			t.Errorf("%s: no tier %q", b.Query, b.Tier)
		case b.P95 < budgetFloor:
			t.Errorf("%s: a %v budget is under the %v floor", b.Query, b.P95, budgetFloor)
		case b.Target != 0 && b.Target >= b.P95:
			t.Errorf("%s: a known-over target (%v) must be under its ceiling (%v)", b.Query, b.Target, b.P95)
		case b.Trips < 1 || strings.TrimSpace(b.Why) == "":
			t.Errorf("%s: say its round trips and why", b.Query)
		}
		seen[key] = true
	}
	for name := range budgetRunners {
		found := false
		for _, b := range dgraphBudgets {
			found = found || b.Query == name
		}
		if !found {
			t.Errorf("runner %s has no line in dgraphBudgets", name)
		}
	}
}

// TestDgraphQueryBudgets builds the fixture tier DGRAPH_FIXTURE_TIER names
// (small by default) and holds every read of that tier to its line.
func TestDgraphQueryBudgets(t *testing.T) {
	tier, err := dgfixture.TierFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	measureOnly := os.Getenv("DGRAPH_BUDGET_MEASURE") == "1"
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	start := time.Now()
	f, err := dgfixture.Write(ctx, tier, dgfixture.DefaultSeed, dgraphInit.DgraphClient, env.PG)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture %s: %d N-Quads in %d batches, built in %v; %v", tier.Name, f.Quads, f.Batches, time.Since(start).Round(time.Millisecond), f.Counts)

	trips := countingClient(t, dg.Endpoint)
	ref := projectTasksRef(f.BoardProject, boardTasksLeast, boardTasksQuiet)
	var results []wallResult
	for _, b := range linesFor(tier.Name, measureOnly) {
		t.Run(b.Query, func(t *testing.T) {
			r := measureWall(ctx, t, tier.Name, lineRead(b, f, budgetRunners[b.Query]), ref, trips, measureOnly)
			results = append(results, r)
			if measureOnly {
				return
			}
			if bad, want := tripsOff(b.Query, r.Trips, b.Trips); bad {
				t.Errorf("%s makes %d Dgraph round trips a call, its line says %s", b.Query, r.Trips, want)
			}
			if r.Over() {
				t.Errorf("%s: p95 %.2f ms over its %.2f ms budget (%v scaled x%.2f by the reference read) twice", b.Query, r.P95ms, r.BudgetMS, b.P95, r.Scale)
			}
		})
	}
	// The budgets still catch a real slowdown: profile.viewer run ten times a
	// call, as code ten times slower would take, is over its budget.
	t.Run("a ten times slower read is caught", func(t *testing.T) {
		if measureOnly || tier.Name != dgfixture.Small.Name {
			t.Skip("measuring only, or not the small tier")
		}
		var line dgraphBudget
		for _, b := range dgraphBudgets {
			if b.Query == "profile.viewer" && b.Tier == tier.Name {
				line = b
			}
		}
		one := budgetRunners["profile.viewer"]
		slow := func(ctx context.Context, f *dgfixture.Fixture) (n int, err error) {
			for i := 0; i < 10 && err == nil; i++ {
				n, err = one(ctx, f)
			}
			return n, err
		}
		line.Query = "profile.viewer x10"
		r := measureWall(ctx, t, tier.Name, lineRead(line, f, slow), ref, trips, false)
		if !r.Over() {
			t.Errorf("ten profile reads a call (p95 %.2f ms) are within the %.2f ms budget (x%.2f): it would miss a read ten times slower", r.P95ms, r.BudgetMS, r.Scale)
		}
	})
	if out := os.Getenv("DGRAPH_BUDGET_OUT"); out != "" {
		raw, _ := json.MarshalIndent(map[string]any{"tier": tier.Name, "quads": f.Quads, "counts": f.Counts, "results": results}, "", "  ")
		if err := os.WriteFile(out, raw, 0o644); err != nil {
			t.Errorf("writing %s: %v", out, err)
		}
	}
}

// DG10's lines, kept apart from the table above so packages adding lines
// there (DG4b re-aligned it) merge clean. Measured 19 Oct 2026 (calibrated
// p95, loads 24 to 31): deps.critical 50.7 and 52.9 ms over 243 tasks;
// deps.move 39.2 ms (one task) and 15.5 ms (a task and two pushed along).
// deps.forecast (linear-20), measured 29 Oct 2026: 57.8 ms over the project's
// 369 tasks (calibration 0.74 ms, load 38), with deps.critical at 33.2 ms on
// the same run. Each budget is about three times the worst.
func init() {
	dgraphBudgets = append(dgraphBudgets,
		dgraphBudget{"deps.critical", "small", 160 * time.Millisecond, 0, 1, "DG10: the chain's project's critical path: one @recurse read up and down, Work Access, the planner"},
		dgraphBudget{"deps.forecast", "small", 180 * time.Millisecond, 0, 2, "linear-20: the chain's project's forecast: the plan read, then the graph's counts of every task it has (ReadPlanTotals), Work Access, the planner"},
		dgraphBudget{"deps.move", "small", 120 * time.Millisecond, 0, 2, "DG10: moving the chain's head and its chain at once: the downstream read, then one guarded upsert"},
	)
}
