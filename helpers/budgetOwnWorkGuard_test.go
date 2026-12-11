package helpers

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A budget test counts and times only its own work (BH1 C15: V-1502, V-1503,
// the store-tap flake). Counters other sessions or late flushes also move,
// and clocks that start before the binary's one-time setup, are read through
// tests/integration/ownwork.go only:
//   - Postgres's counters (pg_stat_*_tables/indexes, pg_statio_*,
//     pg_stat_statements, pg_stat_database) and their snapshot are read by
//     SettledTableStats, which settles them first. pg_stat_activity is the
//     sessions' list, not a counter: tests read it to wait for a lock or end
//     sessions, and may.
//   - a statement counter (a pgx tracer) counts by the ownership the helper
//     decides (CountOwnStatements, TapStores), never every statement a
//     process-global pool sends;
//   - a graph-call counter (a gRPC interceptor) counts through the same
//     ownership, never every call the process-global graph client makes: an
//     interceptor goes on a client as grpc.WithUnaryInterceptor(
//     OwnGraphCalls(...)), or through throughInterceptor, which wraps it in
//     OwnGraphCalls itself, from a file throughInterceptorCallers lists;
//   - a redis round-trip counter (a go-redis hook) counts through the same
//     ownership, never every command the process-global redis client sends:
//     a hook goes on a client as AddHook(OwnRedisHook(...));
//   - a test's clock leaves out the one-time setup (StartOwnWork): a clock
//     started before a Setup* call and read after it is flagged.
//
// ownWorkAllowed is every file allowed a raw read, with its reason.
var ownWorkAllowed = map[string]string{
	"tests/integration/ownwork.go":                     "the helper",
	"tests/integration/storebudget.go":                 "the store taps: count by the helper's ownership",
	"tests/integration/pipelineCounter.go":             "counts only calls whose context carries its StoreCalls",
	"initializers/postgresInit/outOfSpace_test.go":     "a tracer's own behaviour, driven by hand; no window",
	"models/pgexec/batch_integration_test.go":          "swaps the process-global postgresInit.DBConn.SqlDB; quiet only because its binary starts no loops",
	"business/DataTable/indexSoon_integration_test.go": "last_analyze: a time ANALYZE sets, read to see it ran; no window",
	"helpers/budgetOwnWorkGuard_test.go":               "this guard",
	"tests/integration/dgraph_hot_nodes_test.go":       "counts only writes whose context carries its contender key",
	"domain/User/profileForget_test.go":                "a hook that panics, on a client to a dead address: it counts nothing",
}

// throughInterceptorCallers is every file allowed to call throughInterceptor
// (tests/integration/dgraph_budgets_test.go), with its reason. The guard sees
// the OwnGraphCalls wrap in its body, not at its callers.
var throughInterceptorCallers = map[string]string{
	"tests/integration/dgraph_budgets_test.go":  "countingClient: the graph budgets",
	"tests/integration/h5a_send_budget_test.go": "the graph queries a DM makes",
}

// ownWorkFloor is how many files measure through the helper at least, so the
// guard cannot go blind by the helper going unused.
const ownWorkFloor = 10

var (
	rawStatRead  = regexp.MustCompile(`pg_stat_(user_|all_|sys_|xact_)?(tables|indexes)|pg_statio_|pg_stat_statements|pg_stat_database|pg_stat_clear_snapshot`)
	rawTracer    = regexp.MustCompile(`\) TraceQueryStart\(`)
	rawTap       = regexp.MustCompile(`grpc\.With(Chain)?UnaryInterceptor\(|\bthroughInterceptor\(|\.AddHook\(`)
	ownTap       = regexp.MustCompile(`^(grpc\.WithUnaryInterceptor\((integration\.)?OwnGraphCalls|\.AddHook\((integration\.)?OwnRedisHook)\(`)
	clockStarted = regexp.MustCompile(`(\w+) :?= time\.Now\(\)`)
	setupCall    = regexp.MustCompile(`\b(integration\.)?(SetupEnv|SetupUnmigratedEnv|ConnectServerPostgres|SetupDgraph|SetupOpenSearch|SetupRedis|TapStores)\(`)
	helperUse    = regexp.MustCompile(`\b(SettledTableStats|CountOwnStatements|StartOwnWork|TapStores|NewOwnStatements|OwnGraphCalls|OwnRedisHook)\(`)
)

// clockBeforeSetup is the clocks a function starts before a Setup* call and
// reads with time.Since after it.
func clockBeforeSetup(src string) (out []string) {
	for _, fn := range strings.Split(src, "\nfunc ") {
		for _, m := range clockStarted.FindAllStringSubmatchIndex(fn, -1) {
			name := fn[m[2]:m[3]]
			rest := fn[m[1]:]
			s := setupCall.FindStringIndex(rest)
			if s != nil && strings.Contains(rest[s[1]:], "time.Since("+name+")") {
				out = append(out, name)
			}
		}
	}
	return out
}

// rawTaps is each counter src puts on a client other than through the
// helper's ownership: an interceptor or a redis hook given straight, or a
// call to throughInterceptor from a file throughInterceptorCallers does not
// list.
func rawTaps(rel, src string) (out []string) {
	for _, m := range rawTap.FindAllStringIndex(src, -1) {
		at, name := src[m[0]:], src[m[0]:m[1]-1]
		switch {
		case ownTap.MatchString(at):
		case name == "throughInterceptor":
			if _, ok := throughInterceptorCallers[rel]; !ok && !strings.HasSuffix(src[:m[0]], "func ") {
				out = append(out, name)
			}
		default:
			out = append(out, name)
		}
	}
	return out
}

// ownWorkFindings is what the guard finds in one file: rel is its path from
// the module's root, src its text.
func ownWorkFindings(rel, src string) (bad []string) {
	if _, ok := ownWorkAllowed[rel]; ok {
		return nil
	}
	if m := rawStatRead.FindString(src); m != "" {
		bad = append(bad, rel+": reads "+m+" raw (SettledTableStats)")
	}
	if rawTracer.MatchString(src) {
		bad = append(bad, rel+": counts statements with its own tracer (CountOwnStatements)")
	}
	for _, tap := range rawTaps(rel, src) {
		own := "OwnGraphCalls"
		if tap == ".AddHook" {
			own = "OwnRedisHook"
		}
		bad = append(bad, rel+": puts a counter on a client with "+tap+"(, which counts every goroutine's calls ("+own+")")
	}
	for _, c := range clockBeforeSetup(src) {
		bad = append(bad, rel+": the clock "+c+" starts before the setup and is read after it (StartOwnWork)")
	}
	return bad
}

// The shapes a budget has counted more than its own work in (CR-646's guard
// mutants), each written as its file was. g1b: a new file puts the package's
// raw counter on the graph client through throughInterceptor. g1: the file
// that defines throughInterceptor, while it put its interceptor on the client
// as given, and already held OwnGraphCalls, adds a raw counter beside it. g2:
// a new file counts statements with its own pgx tracer.
const (
	shapeG1b = `package integration_test

func TestANewGraphBudget(t *testing.T) {
	dg := integration.SetupDgraph(t)
	c := &roundTrips{}
	throughInterceptor(t, dg.Endpoint, c.intercept)
	if n := c.n.Load(); n > 3 {
		t.Errorf("took %d graph calls, want at most 3", n)
	}
}
`
	shapeG1 = `package integration_test

func (c *roundTrips) intercept(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	c.n.Add(1)
	return invoker(ctx, method, req, reply, cc, opts...)
}

func countingClient(t *testing.T, endpoint string) *roundTrips {
	c := &roundTrips{}
	throughInterceptor(t, endpoint, integration.OwnGraphCalls(c.intercept))
	return c
}

func everyCallCounter(t *testing.T, endpoint string) *roundTrips {
	c := &roundTrips{}
	throughInterceptor(t, endpoint, c.intercept)
	return c
}

func throughInterceptor(t *testing.T, endpoint string, in grpc.UnaryClientInterceptor) {
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(in))
	if err != nil {
		t.Fatal(err)
	}
	dgraphInit.DgraphClient = dgo.NewDgraphClient(api.NewDgraphClient(conn))
}
`
	shapeG2 = `package integration_test

type everyStatement struct{ n atomic.Int64 }

func (c *everyStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}
`
	// shapeRedis counts round trips with a hook of its own on the
	// process-global redis client (countRedis, scardTrips: CR-646 N1).
	shapeRedis = `package integration_test

func TestANewRedisBudget(t *testing.T) {
	integration.SetupRedis(t)
	hook := &countingHook{}
	redisInit.RedisClient.AddHook(hook)
	if n := hook.n.Load(); n != 1 {
		t.Errorf("took %d round trips", n)
	}
}
`
	// shapeOwnRedis puts its hook on the redis client through the helper's
	// ownership: nothing to flag.
	shapeOwnRedis = `package integration_test

func TestARedisBudgetOfItsOwn(t *testing.T) {
	hook := &countingHook{}
	redisInit.RedisClient.AddHook(integration.OwnRedisHook(hook))
}
`
	// shapeOwnGraph puts its counter on the graph client through the
	// helper's ownership: nothing to flag.
	shapeOwnGraph = `package integration_test

func (c *calls) intercept(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	c.n.Add(1)
	return invoker(ctx, method, req, reply, cc, opts...)
}

func TestAGraphBudgetOfItsOwn(t *testing.T) {
	c := &calls{}
	conn, _ := grpc.NewClient(endpoint, grpc.WithUnaryInterceptor(integration.OwnGraphCalls(c.intercept)))
	_ = conn
}
`
)

// The guard flags every shape above that counts more than its own work, for
// that reason, and lets the helper's own shape through.
func TestTheGuardFlagsEveryCounterThatCountsOthersWork(t *testing.T) {
	for _, c := range []struct{ name, rel, src, want string }{
		{"g1b", "tests/integration/zz_new_graph_budget_test.go", shapeG1b, "(OwnGraphCalls)"},
		{"g1", "tests/integration/dgraph_budgets_test.go", shapeG1, "(OwnGraphCalls)"},
		{"g2", "tests/integration/zz_new_statement_budget_test.go", shapeG2, "(CountOwnStatements)"},
		{"own graph", "tests/integration/zz_own_graph_budget_test.go", shapeOwnGraph, ""},
		{"redis", "tests/integration/zz_new_redis_budget_test.go", shapeRedis, "(OwnRedisHook)"},
		{"own redis", "tests/integration/zz_own_redis_budget_test.go", shapeOwnRedis, ""},
	} {
		got := ownWorkFindings(c.rel, c.src)
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: flagged %q, want nothing: it counts through the helper", c.name, got)
			}
			continue
		}
		if !strings.Contains(strings.Join(got, "\n"), c.want) {
			t.Errorf("%s: the guard found %q, want a line naming %s: this counter counts every goroutine's calls", c.name, got, c.want)
		}
	}
}

func TestBudgetTestsCountOnlyTheirOwnWork(t *testing.T) {
	root := ".."
	var bad []string
	users := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || !(strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "tests/")) {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(b)
		if helperUse.MatchString(src) && rel != "tests/integration/ownwork.go" && rel != "helpers/budgetOwnWorkGuard_test.go" {
			users++
		}
		bad = append(bad, ownWorkFindings(rel, src)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Errorf("%s", b)
	}
	if users < ownWorkFloor {
		t.Errorf("%d files measure through tests/integration/ownwork.go, want at least %d: the guard has gone blind", users, ownWorkFloor)
	}
}
