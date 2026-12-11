package business

import (
	"slices"
	"testing"
	"time"

	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	"github.com/google/uuid"
)

// V-1330: what a digest run does with each page of its walk: who it sends
// to now, and where the next page starts. Each owner is in exactly one
// page's send, the walk always advances, and it reads at most
// maxDigestPagesPerRun pages.
func TestTheDigestWalkSendsEachOwnerOnceAndAlwaysAdvances(t *testing.T) {
	ana := uuid.MustParse("10000000-0000-0000-0000-000000000000")
	bo := uuid.MustParse("20000000-0000-0000-0000-0000000000ff")
	cy := uuid.MustParse("30000000-0000-0000-0000-000000000000")
	page := func(owners ...uuid.UUID) []memoryModels.DigestItem {
		var items []memoryModels.DigestItem
		for _, o := range owners {
			items = append(items, memoryModels.DigestItem{OwnerID: o, Item: &memoryModels.MemoryItem{ID: uuid.New()}})
		}
		return items
	}
	owners := func(items []memoryModels.DigestItem) []uuid.UUID {
		var out []uuid.UUID
		for _, di := range items {
			out = append(out, di.OwnerID)
		}
		return out
	}
	afterBo := uuid.MustParse("20000000-0000-0000-0000-000000000100")
	last := maxDigestPagesPerRun
	for _, tc := range []struct {
		name                 string
		items                []memoryModels.DigestItem
		from                 uuid.UUID
		page                 int
		send                 []uuid.UUID
		next                 uuid.UUID
		more, stuck, ceiling bool
	}{
		{"nothing to read: the walk is done", nil, uuid.Nil, 1, nil, uuid.Nil, false, false, false},
		{"short of the page: everyone sent, the walk is done", page(ana, bo), uuid.Nil, 1, []uuid.UUID{ana, bo}, uuid.Nil, false, false, false},
		{"cut in its last owner: they wait for the next page, which starts at them", page(ana, ana, bo), uuid.Nil, 1, []uuid.UUID{ana, ana}, bo, true, false, false},
		{"one owner fills the page: sent, the next page starts past them", page(bo, bo, bo), bo, 2, []uuid.UUID{bo, bo, bo}, afterBo, true, false, false},
		{"the last uuid fills the page: sent, and the walk would wrap: it stops", page(uuid.Max, uuid.Max, uuid.Max), uuid.Max, 2, []uuid.UUID{uuid.Max, uuid.Max, uuid.Max}, uuid.Nil, false, true, false},
		{"a next page not past where it started: the walk stops", page(ana, bo, bo), cy, 2, []uuid.UUID{ana}, uuid.Nil, false, true, false},
		{"the page before the ceiling: the walk goes on", page(ana, ana, bo), ana, last - 1, []uuid.UUID{ana, ana}, bo, true, false, false},
		{"the ceiling's page: its whole owners sent, the walk stops", page(ana, ana, bo), ana, last, []uuid.UUID{ana, ana}, uuid.Nil, false, false, true},
		{"the last page at the ceiling: sent, the walk is done anyway", page(ana, bo), ana, last, []uuid.UUID{ana, bo}, uuid.Nil, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := digestPage(tc.items, 3, tc.from, tc.page)
			if got := owners(step.send); !slices.Equal(got, tc.send) {
				t.Errorf("sends to %v; want %v", got, tc.send)
			}
			if step.next != tc.next || step.more != tc.more || step.stuck != tc.stuck || step.ceiling != tc.ceiling {
				t.Errorf("next %s, more %v, stuck %v, ceiling %v; want %s, %v, %v, %v", step.next, step.more, step.stuck, step.ceiling, tc.next, tc.more, tc.stuck, tc.ceiling)
			}
		})
	}
}

// V-1330: the run reads a page of every owner from where its walk is; the
// test digest reads its one person's items alone; a page is one the read
// gives whole (past MaxActionableForDigest the read gives 2000, and a full
// page would look like the last).
func TestTheDigestReadsAPageOrOnePerson(t *testing.T) {
	now := time.Now()
	ana := uuid.MustParse("10000000-0000-0000-0000-000000000000")
	r := digestRead(now, ana)
	if r.FromOwner != ana || r.ToOwner != uuid.Nil || r.Limit != maxDigestRowsPerPage {
		t.Errorf("the run's read: from %s to %s, %d rows; want from %s to the last owner, %d rows", r.FromOwner, r.ToOwner, r.Limit, ana, maxDigestRowsPerPage)
	}
	// V-1333: the digest lists stale commitments and questions alike.
	if want := []string{memoryModels.KindCommitment, memoryModels.KindQuestion}; !slices.Equal(r.StaleKinds, want) {
		t.Errorf("the run's read takes stale items of kinds %v; want %v", r.StaleKinds, want)
	}
	if one := digestReadOf(now, ana); one.FromOwner != ana || one.ToOwner != ana {
		t.Errorf("the test digest's read: from %s to %s; want %s alone", one.FromOwner, one.ToOwner, ana)
	}
	if maxDigestRowsPerPage > memoryModels.MaxActionableForDigest {
		t.Errorf("maxDigestRowsPerPage is %d, past memoryModels.MaxActionableForDigest (%d)", maxDigestRowsPerPage, memoryModels.MaxActionableForDigest)
	}
}
