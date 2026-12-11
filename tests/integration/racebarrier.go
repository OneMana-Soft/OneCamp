//go:build integration
// +build integration

package integration

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// RaceToTheWrite runs racers at once and makes them meet at the write: a
// transaction of the test's own holds hold (a statement taking a lock the
// write needs and the reads before it don't, such as LOCK TABLE t IN SHARE
// MODE, or a row's FOR UPDATE that an insert's foreign key check waits on),
// the racers start together, and the hold is let go only once every racer is
// either waiting on a lock in this database or has returned. So each racer's
// check runs before any racer's write, every time, with no sleep standing in
// for the order. A claim taken before the check (a transaction lock, an
// advisory lock tried and refused) leaves one racer at the write and the
// rest waiting on, or refused by, the claim: the hold goes then too, and
// they run one at a time.
//
// It returns once every racer has. A racer must not call t.Fatal: it records
// what it was told, and the test reads that after.
func (e *Env) RaceToTheWrite(t *testing.T, hold string, args []any, racers ...func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := e.PG.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the hold: %v", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op once committed
	if _, err := tx.ExecContext(ctx, hold, args...); err != nil {
		t.Fatalf("hold the write (%s): %v", hold, err)
	}

	start := make(chan struct{})
	var returned atomic.Int64
	var wg sync.WaitGroup
	for _, race := range racers {
		wg.Add(1)
		go func(race func()) {
			defer wg.Done()
			defer returned.Add(1)
			<-start
			race()
		}(race)
	}
	close(start)

	want := int64(len(racers))
	deadline := time.Now().Add(time.Minute)
	for {
		var waiting int64
		if err := e.PG.QueryRowContext(ctx, lockWaiters).Scan(&waiting); err != nil {
			_ = tx.Rollback()
			wg.Wait()
			t.Fatalf("read who waits on a lock: %v", err)
		}
		if waiting+returned.Load() >= want {
			break
		}
		if time.Now().After(deadline) {
			_ = tx.Rollback()
			wg.Wait()
			t.Fatalf("the racers never all reached the write: %d waiting on a lock and %d returned, of %d", waiting, returned.Load(), want)
		}
		time.Sleep(5 * time.Millisecond) // how often pg_locks is read; the order comes from the hold
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("let the write go: %v", err)
	}
	wg.Wait()
}

// lockWaiters is how many of this database's client backends wait on a lock.
const lockWaiters = `
	SELECT count(DISTINCT l.pid) FROM pg_locks l
	JOIN pg_stat_activity a ON a.pid = l.pid
	WHERE NOT l.granted AND a.datname = current_database() AND a.backend_type = 'client backend'`

// UntilWaitingOnALock returns once n of this database's client backends wait
// on a lock, or with an error after a minute. A racer of RaceToTheWrite whose
// check must come after another racer's starts with it: the other has then
// checked and waits at its held write, so the late racer's check sees nothing
// of what the other writes once the hold goes (its claim, if it took one,
// it does). A racer calls it, and records the error rather than t.Fatal.
func (e *Env) UntilWaitingOnALock(n int64) error {
	deadline := time.Now().Add(time.Minute)
	for {
		var waiting int64
		if err := e.PG.QueryRow(lockWaiters).Scan(&waiting); err != nil {
			return fmt.Errorf("read who waits on a lock: %w", err)
		}
		if waiting >= n {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d waiting on a lock after a minute, want %d", waiting, n)
		}
		time.Sleep(5 * time.Millisecond) // how often pg_locks is read; the order comes from the hold
	}
}
