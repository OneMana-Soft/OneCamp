package business

import (
	"slices"
	"testing"
	"time"

	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	"github.com/google/uuid"
)

// V-1294: how a page of the pass's read ends, and where the next one starts.
func TestTheNudgeWalkResumesWhereThePageWasCut(t *testing.T) {
	ana := uuid.MustParse("10000000-0000-0000-0000-000000000000")
	bo := uuid.MustParse("20000000-0000-0000-0000-0000000000ff")
	page := func(owners ...uuid.UUID) []memoryModels.DigestItem {
		var items []memoryModels.DigestItem
		for _, o := range owners {
			items = append(items, memoryModels.DigestItem{OwnerID: o, Item: &memoryModels.MemoryItem{ID: uuid.New()}})
		}
		return items
	}
	for _, tc := range []struct {
		name     string
		items    []memoryModels.DigestItem
		cutAt    uuid.UUID
		complete bool
		next     uuid.UUID
	}{
		{"nothing to read: whole, the walk starts over", nil, uuid.Nil, true, uuid.Nil},
		{"short of the cap: whole, the walk starts over", page(ana, bo), uuid.Nil, true, uuid.Nil},
		{"full: cut in the last owner, reread whole next", page(ana, ana, bo), bo, false, bo},
		{"full of one owner: resumes past them", page(bo, bo, bo), bo, false, uuid.MustParse("20000000-0000-0000-0000-000000000100")},
		{"full of the last uuid's: the walk starts over", page(uuid.Max, uuid.Max, uuid.Max), uuid.Max, false, uuid.Nil},
	} {
		cutAt, complete, next := nextActionablePage(tc.items, 3)
		if cutAt != tc.cutAt || complete != tc.complete || next != tc.next {
			t.Errorf("%s: got cut at %s, whole %v, next %s; want %s, %v, %s", tc.name, cutAt, complete, next, tc.cutAt, tc.complete, tc.next)
		}
	}
}

// V-1294: the read reaches back as far as the pass nudges, and a little more.
func TestTheActionableReadCoversWhatThePassNudges(t *testing.T) {
	now := time.Date(2026, 11, 19, 0, 30, 0, 0, time.FixedZone("IST", 5*3600+1800))
	r := actionableRead(now, uuid.Nil)
	y, m, d := now.Date()
	oldestDue := time.Date(y, m, d-NeedsMeNowDays, 0, 0, 0, 0, now.Location())
	if !r.OverdueBefore.Equal(now) || r.OverdueFrom.After(oldestDue) {
		t.Errorf("commitments due in [%s, %s); want from no later than %s, the oldest day commitmentNeedsMeNow nudges of", r.OverdueFrom, r.OverdueBefore, oldestDue)
	}
	oldestTouch := oldestDue.Add(-nudgeStaleAfter)
	if !r.StaleBefore.Equal(now.Add(-nudgeStaleAfter)) || r.StaleFrom.After(oldestTouch) {
		t.Errorf("questions untouched in [%s, %s); want from no later than %s, the oldest questionNeedsMeNow nudges of", r.StaleFrom, r.StaleBefore, oldestTouch)
	}
	// V-1333: a commitment is nudged of by its due date alone
	// (commitmentNeedsMeNow), so only questions are read for being stale.
	if !slices.Equal(r.StaleKinds, []string{memoryModels.KindQuestion}) {
		t.Errorf("items read for being stale are of kinds %v; want questions alone", r.StaleKinds)
	}
	if r.Limit != nudgeMaxRows || r.Limit > memoryModels.MaxActionableForDigest {
		t.Errorf("limit %d; want nudgeMaxRows (%d), at most MaxActionableForDigest", r.Limit, nudgeMaxRows)
	}
}
