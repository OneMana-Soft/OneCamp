//go:build integration
// +build integration

package integration

// A budget test counts and times only its own work (BH1 C15: V-1502, V-1503,
// the store-tap flake). Three things land in a test's window that are not its
// work, and this file is where each is left out; a guard
// (helpers.TestBudgetTestsCountOnlyTheirOwnWork) holds every budget test to it.
//
//   - Other goroutines' calls on the process-global stores. The server's pool,
//     graph and search clients are the whole process's, so a loop an earlier
//     test started, or a goroutine it left behind, calls through the same
//     connections a test counts: a backend pid or an application_name can't
//     tell them apart. A call is a window's own by its goroutine (owner).
//   - Postgres 12's counters, which a backend sends late: at the end of a
//     statement only once half a second has passed since it last sent them,
//     or when it ends, so an idle pooled connection keeps its last reads to
//     itself until its next statement, which may be the next window's (there
//     is no pg_stat_force_next_flush before Postgres 15). SettledTableStats
//     ends the pools' idle connections first.
//   - The binary's one-time setup: shared.go starts each server and migrates
//     the template on first use, inside whichever test asks first, alone in a
//     rerun. StartOwnWork's clock leaves it out.

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"net"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

// handOff are the long-lived goroutines that do a request's work handed to
// them (models/postgres/AdminAudit's chain writer writes a request's audit
// rows): their calls are the window's whatever their age.
var handOff = []string{"models/postgres/AdminAudit.(*chainWriter).run"}

// owner tells a window's own calls from the rest by goroutine. The goroutine
// that opened the window, and every goroutine started from it after it
// opened, are the window's. A goroutine alive when it opened (an earlier
// test's leftover, a loop nothing names) and every goroutine started from one
// are not. A goroutine whose line back can't be followed (its starter ended
// unseen, or a timer started it) counts as the window's, as every goroutine
// did before: a budget counts too much rather than hide a call.
type owner struct {
	caller   uint64
	mu       sync.Mutex
	older    map[uint64]bool   // alive when the window opened, the caller aside
	parent   map[uint64]uint64 // who started whom, as far as seen; 0 for none
	detached map[uint64]bool   // started as work nobody waits for (handedOff), as far as seen
	verdict  map[uint64]bool
	path     map[uint64]bool
}

// handedOff says whether the goroutine whose stack st is runs work its starter
// does not wait for: one helpers.GoSafe (or its kin: Named, Bounded, Loop)
// started, which by its contract is fire-and-forget (a message's notices, its
// search entry, its events). helpers.EachBounded starts its items the same
// way but returns only when every one is done, so its items are not handed
// off: they are on the path of the call that runs it. Not every GoSafe is
// fire-and-forget, though: some calls wait for theirs with a WaitGroup
// (business/DataTable's loadBundle, business/DocHome's docSearch), and this
// still calls their work handed off, so a budget on a path whose call waits
// for its goroutines counts with Take and roundTrips.n, not TakeOnPath and
// path.
func handedOff(st []byte) bool {
	i := bytes.LastIndex(st, []byte("\ncreated by "))
	if i < 0 {
		return false
	}
	line := st[i+len("\ncreated by "):]
	if j := bytes.IndexAny(line, " \n"); j >= 0 {
		line = line[:j]
	}
	return bytes.HasSuffix(line, []byte("/helpers.goSafe")) && !bytes.Contains(st, []byte("/helpers.EachBounded["))
}

// allStacks is every goroutine's stack, as a panic prints them.
func allStacks() []byte {
	b := make([]byte, 1<<20)
	for {
		n := runtime.Stack(b, true)
		if n < len(b) {
			return b[:n]
		}
		b = make([]byte, 2*len(b))
	}
}

// startedIn is the goroutine that started the one whose stack st is ("created
// by ... in goroutine 12"), 0 when the stack names none.
func startedIn(st []byte) uint64 {
	i := bytes.LastIndex(st, []byte("\ncreated by "))
	if i < 0 {
		return 0
	}
	line := st[i+1:]
	if j := bytes.IndexByte(line, '\n'); j >= 0 {
		line = line[:j]
	}
	k := bytes.LastIndex(line, []byte(" in goroutine "))
	if k < 0 {
		return 0
	}
	id, _ := strconv.ParseUint(string(line[k+len(" in goroutine "):]), 10, 64)
	return id
}

// learn adds every live goroutine of dump to o.parent, and returns them.
func (o *owner) learn(dump []byte) map[uint64]bool {
	alive := map[uint64]bool{}
	for _, st := range bytes.Split(dump, []byte("\n\n")) {
		if !bytes.HasPrefix(st, []byte("goroutine ")) {
			continue
		}
		id := goroutineID(st)
		alive[id] = true
		o.parent[id] = startedIn(st)
		if handedOff(st) {
			o.detached[id] = true
		}
	}
	return alive
}

// openOwner is the ownership of a window the calling goroutine opens now.
func openOwner() *owner {
	dump := allStacks()
	o := &owner{caller: goroutineID(dump), parent: map[uint64]uint64{}, detached: map[uint64]bool{}, verdict: map[uint64]bool{}, path: map[uint64]bool{}}
	o.older = o.learn(dump)
	delete(o.older, o.caller)
	return o
}

// owns says whether the call a goroutine makes, its stack st, is the window's.
func (o *owner) owns(st []byte) bool {
	gid := goroutineID(st)
	if gid == o.caller {
		return true
	}
	for _, fn := range handOff {
		if bytes.Contains(st, []byte(fn)) {
			return true
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if v, ok := o.verdict[gid]; ok {
		return v
	}
	v := o.follow(gid, startedIn(st))
	o.verdict[gid] = v
	return v
}

// follow walks from g, started in p, back to the caller or to a goroutine
// older than the window.
func (o *owner) follow(g, p uint64) bool {
	looked := false
	for range 1000 {
		switch {
		case o.older[g]:
			return false
		case g == o.caller:
			return true
		case p == 0:
			return true // a root, or a timer's: can't be followed
		}
		g = p
		q, ok := o.parent[g]
		if !ok && !looked {
			o.learn(allStacks())
			looked = true
			q, ok = o.parent[g]
		}
		if !ok {
			return !o.older[g] // ended unseen: the window's, unless older
		}
		p = q
	}
	return true
}

// onPath says whether a call the window owns, its goroutine's stack st, was on
// the path of the call that opened it: made by the caller's own goroutine, or
// by one it started and waited for. A call made by work handed off on the way
// (handedOff), or by a goroutine that work started, was not, however soon it
// ran: "before it returned" is a race with the scheduler for those (the 2-core
// runner sent a message's notices' read before the test's Take, V-1675). A
// goroutine whose line back can't be followed counts as on the path, as
// owns does: a budget counts too much rather than hide a call.
func (o *owner) onPath(st []byte) bool {
	gid := goroutineID(st)
	if gid == o.caller {
		return true
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if v, ok := o.path[gid]; ok {
		return v
	}
	v := !handedOff(st)
	if v {
		looked := false
		for g, n := startedIn(st), 0; v && g != 0 && g != o.caller && n < 1000; n++ {
			if _, seen := o.parent[g]; !seen && !looked {
				o.learn(allStacks())
				looked = true
			}
			if _, seen := o.parent[g]; !seen {
				break // ended unseen: on the path, as far as can be told
			}
			v = !o.detached[g]
			g = o.parent[g]
		}
	}
	o.path[gid] = v
	return v
}

// mine says whether a call, its goroutine's stack st, is the window's: not
// a loop's (notTheRequests) and owned.
func (o *owner) mine(st []byte) bool {
	for _, name := range notTheRequests {
		if bytes.Contains(st, []byte(name)) {
			return false
		}
	}
	return o.owns(st)
}

// OwnGraphCalls is in, run only for the graph calls the calling goroutine's
// window owns, the window opening now; every other call goes straight on. A
// counter on the process-global graph client (countingClient) then counts the
// test's own calls, never a loop's or an older goroutine's.
func OwnGraphCalls(in grpc.UnaryClientInterceptor) grpc.UnaryClientInterceptor {
	own := openOwner()
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if st := ownStack(); own.mine(st) {
			return in(context.WithValue(ctx, onPathKey{}, own.onPath(st)), method, req, reply, cc, invoker, opts...)
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

type onPathKey struct{}

// OnPath says whether the graph call whose context ctx is, one OwnGraphCalls
// ran its interceptor for, was on the path of the call that opened the window
// (owner.onPath): a counter of what a call does before it returns counts only
// those.
func OnPath(ctx context.Context) bool {
	v, _ := ctx.Value(onPathKey{}).(bool)
	return v
}

// OwnRedisHook is h, run only for the redis commands (and dials) the calling
// goroutine's window owns, the window opening now; every other goes straight
// on. A counter hooked on the process-global redis client
// (countRedis, scardTrips) then counts the test's own commands, never a
// loop's or an older goroutine's.
func OwnRedisHook(h redis.Hook) redis.Hook { return ownRedis{h: h, own: openOwner()} }

type ownRedis struct {
	h   redis.Hook
	own *owner
}

func (o ownRedis) DialHook(next redis.DialHook) redis.DialHook {
	in := o.h.DialHook(next)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if o.own.mine(ownStack()) {
			return in(ctx, network, addr)
		}
		return next(ctx, network, addr)
	}
}

func (o ownRedis) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	in := o.h.ProcessHook(next)
	return func(ctx context.Context, cmd redis.Cmder) error {
		if o.own.mine(ownStack()) {
			return in(ctx, cmd)
		}
		return next(ctx, cmd)
	}
}

func (o ownRedis) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	in := o.h.ProcessPipelineHook(next)
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if o.own.mine(ownStack()) {
			return in(ctx, cmds)
		}
		return next(ctx, cmds)
	}
}

// ownStack is the calling goroutine's stack.
func ownStack() []byte {
	bp := stacks.Get().(*[]byte)
	defer stacks.Put(bp)
	return append([]byte(nil), (*bp)[:runtime.Stack(*bp, false)]...)
}

// OwnStatements counts the statements the test's own goroutine, and the
// goroutines it starts, send through the server's pool: never a loop's
// (notTheRequests) or a goroutine's older than the count.
type OwnStatements struct {
	own   *owner
	total atomic.Int64
	mu    sync.Mutex
	sqls  []string
	path  []bool // whether sqls[i] was on the path (owner.onPath)
}

// NewOwnStatements is a tracer that counts the calling goroutine's own
// statements, for a pool a test connects itself
// (postgresInit.ConnectTracedForTest).
func NewOwnStatements() *OwnStatements { return &OwnStatements{own: openOwner()} }

// Load is how many statements it has counted in all.
func (c *OwnStatements) Load() int64 { return c.total.Load() }

// CountOwnStatements points the server's pool (postgresInit) at a new one on
// dsn that counts the test's own statements, until t ends.
func CountOwnStatements(t *testing.T, dsn string) *OwnStatements {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	c := NewOwnStatements()
	cfg.Tracer = c
	db := stdlib.OpenDB(*cfg)
	was := postgresInit.DBConn.SqlDB
	postgresInit.DBConn.SqlDB = db
	t.Cleanup(func() {
		postgresInit.DBConn.SqlDB = was
		_ = db.Close()
	})
	return c
}

func (c *OwnStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	st := ownStack()
	if !c.own.mine(st) {
		return ctx
	}
	onPath := c.own.onPath(st)
	c.total.Add(1)
	c.mu.Lock()
	c.sqls = append(c.sqls, d.SQL)
	c.path = append(c.path, onPath)
	c.mu.Unlock()
	return ctx
}

func (c *OwnStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Take is the statements counted since the last Take.
func (c *OwnStatements) Take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.sqls
	c.sqls, c.path = nil, nil
	return out
}

// TakeOnPath is Take split in two: the statements sent on the path of the
// call that opened the count (owner.onPath), which is what it sent before it
// returned, and the ones work it handed off sent, whenever that ran.
func (c *OwnStatements) TakeOnPath() (onPath, handedOff []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, s := range c.sqls {
		if c.path[i] {
			onPath = append(onPath, s)
		} else {
			handedOff = append(handedOff, s)
		}
	}
	c.sqls, c.path = nil, nil
	return onPath, handedOff
}

// TableStats is what Postgres counted for some tables: scans through them and
// the rows those read, the index entries read and the rows fetched by them,
// and the tables' pages read from its cache or the disk.
type TableStats struct {
	SeqScans, SeqTuples, IndexTuples, IndexFetches, HeapBlocks int64
}

const (
	// statsApart is how far apart two reads of the counters are: Postgres 12
	// answers a read from a stats file up to half a second old.
	statsApart = 600 * time.Millisecond
	// statsCap is how long the counters may take to settle before the test
	// fails.
	statsCap = 20 * time.Second
)

// openEnvs are the tests' databases' pools that are open: SettledTableStats
// ends their idle connections too.
var openEnvs sync.Map // *Env -> struct{}

// SettledTableStats is the counters of tables once every transaction so far
// is in them: the idle connections of the server's pool and of every open
// Env have ended (a backend sends its counts when it ends) and two reads
// statsApart agree. It fails the test if they don't within statsCap.
func SettledTableStats(ctx context.Context, t testing.TB, tables ...string) TableStats {
	t.Helper()
	db := postgresInit.DBConn.SqlDB
	return settledAfterEnding(ctx, t, db, append([]*sql.DB{db}, envPools()...), tables)
}

// SettledTableStatsKeepingSessions is SettledTableStats for a test whose
// server-pool sessions must live on, because what a session keeps is what
// it tests (its prepared statements, and the plans Postgres keeps for them).
// Rather than ending them, it has each idle one send its counts: Postgres 12
// sends a session's counts at the end of a statement half a second or more
// after it last sent them, so each runs one statement statsApart after the
// call. Every open Env's idle connections end, as in SettledTableStats.
func SettledTableStatsKeepingSessions(ctx context.Context, t testing.TB, tables ...string) TableStats {
	t.Helper()
	db := postgresInit.DBConn.SqlDB
	time.Sleep(statsApart)
	if err := sendCounts(ctx, db); err != nil {
		t.Fatalf("settle the counters: have the kept sessions send their counts: %v", err)
	}
	return settledAfterEnding(ctx, t, db, envPools(), tables)
}

// envPools are the open Envs' pools.
func envPools() (pools []*sql.DB) {
	openEnvs.Range(func(k, _ any) bool {
		pools = append(pools, k.(*Env).PG)
		return true
	})
	return pools
}

// settledAfterEnding is the counters of tables, read on db, once the idle
// connections of pools have ended and two reads statsApart apart agree.
func settledAfterEnding(ctx context.Context, t testing.TB, db *sql.DB, pools []*sql.DB, tables []string) TableStats {
	t.Helper()
	var pids []int64
	for _, p := range pools {
		ended, err := endIdle(ctx, p)
		if err != nil {
			t.Fatalf("settle the counters: end a pool's idle connections: %v", err)
		}
		pids = append(pids, ended...)
	}
	deadline := time.Now().Add(statsCap)
	for {
		var left int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid = ANY($1)`, pids).Scan(&left); err != nil {
			t.Fatalf("settle the counters: %v", err)
		}
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("settle the counters: %d of the %d ended connections still open after %v", left, len(pids), statsCap)
		}
		time.Sleep(20 * time.Millisecond)
	}
	last := readTableStats(ctx, t, db, tables)
	for {
		time.Sleep(statsApart)
		now := readTableStats(ctx, t, db, tables)
		if now == last {
			return now
		}
		if time.Now().After(deadline) {
			t.Fatalf("the counters of %v never held still across two reads %v apart in %v: %+v, then %+v", tables, statsApart, statsCap, last, now)
		}
		last = now
	}
}

// sendCounts has each idle connection of db run one statement and go back to
// the pool, open: a session sends its counts at a statement's end.
func sendCounts(ctx context.Context, db *sql.DB) error {
	var conns []*sql.Conn
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	for range db.Stats().Idle {
		c, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		conns = append(conns, c)
	}
	for _, c := range conns {
		if _, err := c.ExecContext(ctx, `SELECT 1`); err != nil {
			return err
		}
	}
	return nil
}

// endIdle ends the idle connections of db, and returns their backends' pids.
func endIdle(ctx context.Context, db *sql.DB) (pids []int64, err error) {
	var conns []*sql.Conn
	for range db.Stats().Idle {
		c, err := db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		conns = append(conns, c)
	}
	for _, c := range conns {
		var pid int64
		if err := c.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err == nil {
			pids = append(pids, pid)
		}
		_ = c.Raw(func(any) error { return driver.ErrBadConn }) // the pool ends it, not reuses it
		_ = c.Close()
	}
	return pids, nil
}

func readTableStats(ctx context.Context, t testing.TB, db *sql.DB, tables []string) (s TableStats) {
	t.Helper()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("read the counters: %v", err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
		t.Fatalf("read the counters: %v", err)
	}
	err = c.QueryRowContext(ctx, `SELECT COALESCE(SUM(t.seq_scan), 0), COALESCE(SUM(t.seq_tup_read), 0),
		COALESCE(SUM(i.idx_tup_read), 0), COALESCE(SUM(t.idx_tup_fetch), 0), COALESCE(SUM(s.heap_blks_read + s.heap_blks_hit), 0)
		FROM pg_stat_user_tables t JOIN pg_statio_user_tables s ON s.relid = t.relid
		LEFT JOIN LATERAL (SELECT SUM(x.idx_tup_read) AS idx_tup_read FROM pg_stat_user_indexes x WHERE x.relid = t.relid) i ON TRUE
		WHERE t.relname = ANY($1)`, tables).Scan(&s.SeqScans, &s.SeqTuples, &s.IndexTuples, &s.IndexFetches, &s.HeapBlocks)
	if err != nil {
		t.Fatalf("read the counters of %v: %v", tables, err)
	}
	return s
}

// oneTime is how long the binary's one-time setup has taken so far: every
// shared server's start (shared.get), the template's migrations among them.
var oneTime atomic.Int64

// OwnWork is a clock of a test's own work: the wall time since it started,
// less the binary's one-time setup that ran meanwhile, in whichever test it
// landed. A test that times itself, and an A/B that compares two runs, reads
// it ("own work" in each test's log), never the test's whole wall time.
type OwnWork struct {
	began time.Time
	setup int64
}

// StartOwnWork starts a clock of the test's own work.
func StartOwnWork() OwnWork { return OwnWork{began: time.Now(), setup: oneTime.Load()} }

// Elapsed is the test's own work since the clock started.
func (c OwnWork) Elapsed() time.Duration {
	return time.Since(c.began) - time.Duration(oneTime.Load()-c.setup)
}

// ownWorkLogged are the tests that log their own work at their end.
var ownWorkLogged sync.Map // *testing.T -> struct{}

// logOwnWork logs, when t ends, its own work since its first Setup* call:
// the line an A/B reads.
func logOwnWork(t *testing.T) {
	if _, done := ownWorkLogged.LoadOrStore(t, struct{}{}); done {
		return
	}
	clock := StartOwnWork()
	t.Cleanup(func() {
		ownWorkLogged.Delete(t)
		t.Logf("own work %v (the binary's one-time setup, %v, left out)", clock.Elapsed().Round(time.Millisecond), time.Duration(oneTime.Load()).Round(time.Millisecond))
	})
}
