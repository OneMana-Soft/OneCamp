package business

import (
	"fmt"
	"testing"
	"time"

	formula "github.com/akashc777/OneCamp/business/Formula"
)

// The totals a later window reads (totalsKept.go) age out after
// totalsKeptFor, are a copy (a read that changes its map changes no other's),
// and are never more than totalsKeptMost, every reader's and table's together.
func TestKeptTotalsAgeOutAndStayBounded(t *testing.T) {
	saved := keptNow
	defer func() { keptNow = saved }()
	now := time.Now()
	keptNow = func() time.Time { return now }

	keepTotals("kept", map[string]formula.Value{"sum": formula.Number(100)})
	got, ok := keptTotals("kept")
	if !ok || len(got) != 1 {
		t.Fatalf("kept totals: %v %v", got, ok)
	}
	delete(got, "sum")
	if again, _ := keptTotals("kept"); len(again) != 1 {
		t.Errorf("a read's change to its totals reached the kept ones: %v", again)
	}
	now = now.Add(totalsKeptFor - time.Second)
	if _, ok := keptTotals("kept"); !ok {
		t.Errorf("totals younger than %v weren't read", totalsKeptFor)
	}
	now = now.Add(time.Second)
	if _, ok := keptTotals("kept"); ok {
		t.Errorf("totals %v old were read", totalsKeptFor)
	}

	for i := 0; i < totalsKeptMost+10; i++ {
		keepTotals(fmt.Sprint("reader ", i), map[string]formula.Value{"sum": formula.Number(float64(i))})
	}
	totalsKept.Lock()
	n := len(totalsKept.m)
	totalsKept.Unlock()
	if n > totalsKeptMost {
		t.Errorf("%d totals kept, past the bound of %d", n, totalsKeptMost)
	}
	if _, ok := keptTotals(fmt.Sprint("reader ", totalsKeptMost+9)); !ok {
		t.Errorf("the totals kept last were dropped")
	}
}
