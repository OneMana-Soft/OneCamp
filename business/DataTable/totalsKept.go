package business

// A read's column totals, kept for the reader's later windows (claude-sheets-03,
// after CODE-REVIEWER-878's measure). A table formula that reads a total
// (SUM(ALL({Price})), SUMIF, COUNTIF, LOOKUP) has its totals worked out by Row
// Query over the whole table, one query a condition (columnTotals.go), and a
// grid reads a table in windows: on a 100,000-row table each later window
// paid for them again, +183 ms at the p50 for one SUM over a formula's column
// and one SUMIF (8 Dec 2026), on every scroll.
//
// So a later window (one read after a cursor, or at a place) reads the totals
// its reader's last read worked out, while they are younger than
// totalsKeptFor; every other read (a first window, the bundle, a row's read, a
// write's answer, the refetch a write's live message asks each open view
// for) works them out again and keeps them. A write that changes a totalled
// column so reaches the next later window through its own answer, or, for
// another reader, through the refetch of the row it wrote. A window's rows
// all read the same totals, as the first window's did.
//
// Kept by reader, table, the reader's zone and every field's id, kind and
// settings (a formula's text is its settings): another person, or a field
// changed, never reads totals worked out for another. In this process only:
// another server answers a later window by working its totals out.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"sync"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	formula "github.com/akashc777/OneCamp/business/Formula"
)

// totalsKeptFor is how long a later window may read a read's totals.
const totalsKeptFor = time.Minute

// totalsKeptMost bounds the totals kept, every reader's and table's together.
const totalsKeptMost = 2048

// laterWindow marks a read as a later window of a spec's rows (QueryRows).
type laterWindow struct{}

func asLaterWindow(ctx context.Context) context.Context {
	return context.WithValue(ctx, laterWindow{}, true)
}

type keptTotal struct {
	at     time.Time
	totals map[string]formula.Value
}

var totalsKept = struct {
	sync.Mutex
	m map[string]keptTotal
}{m: map[string]keptTotal{}}

// keptNow is the clock the kept totals age by: a seam, so a test ages them.
var keptNow = time.Now

// totalsKey is whose totals of which table, as its fields are now.
func (c *computed) totalsKey(who accessBusiness.Subject) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%+v\x00%s\x00", c.own, who, c.loc)
	for _, f := range c.fields {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", f.Id, f.Type, f.Config)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// keptTotals is the totals kept under key, while they are young enough.
func keptTotals(key string) (map[string]formula.Value, bool) {
	totalsKept.Lock()
	defer totalsKept.Unlock()
	k, ok := totalsKept.m[key]
	if !ok || keptNow().Sub(k.at) >= totalsKeptFor {
		return nil, false
	}
	return maps.Clone(k.totals), true
}

// keepTotals keeps a read's totals under key; past totalsKeptMost, those
// too old to read go first, then all.
func keepTotals(key string, totals map[string]formula.Value) {
	now := keptNow()
	totalsKept.Lock()
	defer totalsKept.Unlock()
	if len(totalsKept.m) >= totalsKeptMost {
		for k, v := range totalsKept.m {
			if now.Sub(v.at) >= totalsKeptFor {
				delete(totalsKept.m, k)
			}
		}
		if len(totalsKept.m) >= totalsKeptMost {
			clear(totalsKept.m)
		}
	}
	totalsKept.m[key] = keptTotal{at: now, totals: maps.Clone(totals)}
}
