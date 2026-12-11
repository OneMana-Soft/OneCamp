//go:build integration
// +build integration

package integration

import (
	"testing"
	"time"
)

// A test's own time is the same whether it runs alone in a fresh binary or
// after another test: the binary's one-time setup (a server's start, the
// template's migrations, shared.go) lands in whichever test asks first, and is
// not that test's work. TestRelationWrites took 24.7 s after another test and
// 58.5 s alone on the same code (B331).
func TestATestsOwnTimeLeavesOutTheBinarysOneTimeSetup(t *testing.T) {
	const setup, work, within = time.Second, 50 * time.Millisecond, 250 * time.Millisecond
	var srv shared[struct{}] // a fresh binary's: no server started yet
	start := func() (*struct{}, func(), error) {
		time.Sleep(setup)
		return &struct{}{}, func() {}, nil
	}
	timed := func() time.Duration {
		began := StartOwnWork() // at the test's first line
		if _, err := srv.get(start); err != nil {
			t.Fatal(err)
		}
		time.Sleep(work)
		return began.Elapsed()
	}
	alone := timed() // first in the binary: the start lands here
	after := timed() // after another test
	if d := alone - after; d > within || d < -within {
		t.Errorf("the same work took %v alone and %v after another test, want them within %v: the one-time setup was counted as the test's own", alone.Round(time.Millisecond), after.Round(time.Millisecond), within)
	}
}
