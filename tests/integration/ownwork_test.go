//go:build integration
// +build integration

package integration_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/redis/go-redis/v9"
)

// olderWorker is a stand-in for a worker some earlier test left running (the
// import reaper's sweep, V-1503): a goroutine alive before the count starts,
// which runs n statements on the server's pool once go is closed.
func olderWorker(n int) (goAhead chan struct{}, done chan error) {
	goAhead, done = make(chan struct{}), make(chan error, 1)
	go func() {
		<-goAhead
		for i := 0; i < n; i++ {
			if _, err := postgresInit.DBConn.SqlDB.ExecContext(context.Background(), `SELECT 1`); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	return goAhead, done
}

// A budget test's statement count holds the test's own statements, never
// another goroutine's that ran on the same pool while it counted (V-1503).
func TestABudgetCountsOnlyItsOwnStatements(t *testing.T) {
	env := integration.ConnectServerPostgres(t)
	ctx := context.Background()
	goAhead, done := olderWorker(3)
	pg := integration.CountOwnStatements(t, env.DSN)
	close(goAhead)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `SELECT 2`); err != nil {
		t.Fatal(err)
	}
	if sent := sentSince(pg); len(sent) != 1 || sent[0] != "SELECT 2" {
		t.Errorf("counted %d statements %q, want only the test's own SELECT 2: another goroutine's statements landed in the count", len(sent), sent)
	}
}

// What a call sent before it returned is what its own goroutine sent and what
// the goroutines it waited for sent, never what work it handed off sent
// (helpers.GoSafe and its kin, or a goroutine such work started), however
// soon that ran: on the 2-core runner a message's notices read its people
// before the test's Take, and the DM's budget counted it (V-1675). The
// handed-off statements are still the count's own, only not on the path.
func TestABudgetsPathLeavesOutWorkItsCallHandedOff(t *testing.T) {
	env := integration.ConnectServerPostgres(t)
	ctx := context.Background()
	pg := integration.CountOwnStatements(t, env.DSN)
	exec := func(n int) {
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, fmt.Sprintf("SELECT %d", n)); err != nil {
			t.Error(err)
		}
	}
	exec(1) // the call's own goroutine
	done := make(chan struct{})
	helpers.GoSafeNamed("test.handedOff", func() { exec(2); close(done) })
	<-done // handed off, though it ran before the call went on
	helpers.EachBounded("test.each", []int{3}, 1, exec)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); exec(4) }()
	wg.Wait() // started and waited for
	done = make(chan struct{})
	helpers.GoSafeNamed("test.handedOffStarts", func() {
		inner := make(chan struct{})
		go func() { exec(5); close(inner) }()
		<-inner
		close(done)
	})
	<-done // started by handed-off work
	onPath, handedOff := pg.TakeOnPath()
	if got, want := fmt.Sprint(onPath), "[SELECT 1 SELECT 3 SELECT 4]"; got != want {
		t.Errorf("on the path: %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(handedOff), "[SELECT 2 SELECT 5]"; got != want {
		t.Errorf("handed off: %s, want %s", got, want)
	}
}

// A store tap's window holds what the measured call and the goroutines it
// started did, never what a goroutine older than the window did while it was
// open (the storebudget flake: "async pg=1, want 0").
func TestAStoreTapWindowLeavesOutAGoroutineOlderThanIt(t *testing.T) {
	env := integration.SetupEnv(t)
	integration.SetupRedis(t)
	dg := integration.SetupDgraph(t)
	search := integration.SetupOpenSearch(t)
	taps := integration.TapStores(t, env, dg, search)
	goAhead, done := olderWorker(1)
	var callErr error
	w, err := taps.Measure(func() {
		close(goAhead)
		callErr = <-done
	})
	if err != nil {
		t.Fatal(err)
	}
	if callErr != nil {
		t.Fatal(callErr)
	}
	var none integration.Counts
	if w.Sync != none || w.Async != none {
		t.Errorf("an older goroutine's SELECT counted sync %v, async %v (async calls %q); want none: it is not the call's", w.Sync, w.Async, w.AsyncCalls)
	}
}

// A graph budget's call count (countingClient) holds the test's own calls,
// never another goroutine's that went through the same process-global graph
// client while it counted: the graph counter is the pool's class.
func TestAGraphCountLeavesOutAGoroutineOlderThanIt(t *testing.T) {
	dg := integration.SetupDgraph(t)
	ctx := context.Background()
	read := func() error {
		txn := dgraphInit.DgraphClient.NewReadOnlyTxn()
		defer func() { _ = txn.Discard(ctx) }()
		_, err := txn.Query(ctx, `{ q(func: uid(0x1)) { uid } }`)
		return err
	}
	goAhead, done := make(chan struct{}), make(chan error, 1)
	go func() {
		<-goAhead
		for i := 0; i < 3; i++ {
			if err := read(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	graph := countingClient(t, dg.Endpoint)
	close(goAhead)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := read(); err != nil {
		t.Fatal(err)
	}
	if n := graph.n.Load(); n != 1 {
		t.Errorf("counted %d graph calls, want only the test's own 1: another goroutine's calls landed in the count", n)
	}
}

// A redis round-trip budget (countRedis, and scardTrips beside it) counts
// the commands of the goroutine that opened it and the goroutines it starts,
// never a goroutine older than it on the same process-global client (CR-646
// N1).
func TestARedisCountLeavesOutAGoroutineOlderThanIt(t *testing.T) {
	integration.SetupRedis(t)
	ctx := context.Background()
	get := func() error {
		if err := redisInit.RedisClient.Get(ctx, "c15:own-redis:none").Err(); err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
		return nil
	}
	goAhead, done := make(chan struct{}), make(chan error, 1)
	go func() {
		<-goAhead
		for i := 0; i < 3; i++ {
			if err := get(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	counter := countRedis(t)
	close(goAhead)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := get(); err != nil {
		t.Fatal(err)
	}
	if got := counter.take(); len(got) != 1 {
		t.Errorf("counted %d redis commands %q, want only the test's own 1: another goroutine's commands landed in the count", len(got), got)
	}
}
