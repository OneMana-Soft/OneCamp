package business

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/business/Import/provider"
	prefDomain "github.com/akashc777/OneCamp/domain/UserNotificationPreference"
	"github.com/akashc777/OneCamp/helpers"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
)

// When a remembered commitment needs its person now (V-581): the one answer
// the home's attention list and the nudge engine both use. An open question
// is nudged of by the same shape (V-615): only while recently stale.
//
// A commitment needs them now while it is open, dated, due before today and
// overdue for at most NeedsMeNowDays. One without a date is pending,
// never overdue. One overdue for longer is stale: it is never in "needs me
// now" nor an urgent nudge, and the memory page asks of it "Still relevant?".
// Live is the caller's read: every read of memory items leaves out the
// deleted ones (deleted_at IS NULL).

// NeedsMeNowDays is how many days overdue a commitment, or stale an open
// question, may be and still need its person now. The demo seeds a commitment
// past it (business/AIAgent/demoagent). It is shorter than the 30 days a
// handled nudge is kept (nudgePurgeAfter), so a dismissal outlives every
// signal it holds.
const NeedsMeNowDays = 14

// A commitment's due is a day, never an instant (V-1544): kept as
// provider.Day at noon UTC, the same day everywhere from UTC−12 to UTC+11,
// and sent as "2006-01-02" counted in UTC, so the day picked comes back
// whatever zone the server reads it in. A row kept before 25 Nov 2026 is that
// day's midnight UTC, the same day counted so. It is overdue from the day
// after where its owner is.

// memoryDueAt is a stated due day ("2006-01-02") as a commitment keeps it;
// ok is false for anything else. Pure.
func memoryDueAt(s string) (at time.Time, ok bool) {
	d, ok := provider.ParseDay(s)
	if !ok {
		return time.Time{}, false
	}
	return d.At(nil), true
}

// memoryDueDay is the day a kept due stands for, counted in UTC whatever zone
// the server reads the store in (pgx scans a timestamptz in time.Local). Every
// text that names a kept due writes this day (Day.String, Day.Format), never
// the time itself. Pure.
func memoryDueDay(at time.Time) provider.Day {
	y, m, d := at.UTC().Date()
	return provider.Day{Year: y, Month: m, Day: d}
}

// ownerZones is where each owner's days fall, for a pass over many owners:
// the zone they keep (their person preference "zone", else their quiet
// hours': prefDomain.ZonesOf), read in one statement. An owner with none, or
// a failed read, counts in UTC (zoneOf).
type ownerZones map[uuid.UUID]*time.Location

func ownerZonesOf(ctx context.Context, owners []uuid.UUID) ownerZones {
	ids := make([]string, 0, len(owners))
	for _, o := range owners {
		ids = append(ids, o.String())
	}
	out := ownerZones{}
	if len(ids) == 0 {
		return out
	}
	zones, err := prefDomain.ZonesOf(ctx, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AI ownerZonesOf: the owners' zones couldn't be read, counting in UTC: %v", err)
		return out
	}
	for _, o := range owners {
		if loc, ok := helpers.FirstLocation(zones[strings.ToLower(o.String())]); ok {
			out[o] = loc
		}
	}
	return out
}

// zoneOf is the owner's zone, UTC when none is known. Pure.
func (z ownerZones) zoneOf(owner uuid.UUID) *time.Location {
	if loc := z[owner]; loc != nil {
		return loc
	}
	return time.UTC
}

// daysBefore is how many days t's day is before now's day, both counted in
// loc, the owner's zone: 0 for the same day, negative for a later one. Pure.
func daysBefore(t, now time.Time, loc *time.Location) int {
	day := func(t time.Time) time.Time {
		y, m, d := t.In(loc).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	return int(day(now).Sub(day(t)).Hours() / 24)
}

// commitmentOverdueDays is how many days before today an open, dated
// commitment was due, where its owner is (loc): 0 for due today, negative
// for due later. ok is false for anything else.
func commitmentOverdueDays(it *memoryModels.MemoryItem, now time.Time, loc *time.Location) (days int, ok bool) {
	if it == nil || it.Kind != memoryModels.KindCommitment || it.Status != memoryModels.StatusOpen || it.DueAt == nil {
		return 0, false
	}
	return daysBefore(memoryDueDay(*it.DueAt).At(loc), now, loc), true
}

// commitmentNeedsMeNow: open, dated, due before today and overdue for at most
// NeedsMeNowDays.
func commitmentNeedsMeNow(it *memoryModels.MemoryItem, now time.Time, loc *time.Location) bool {
	days, ok := commitmentOverdueDays(it, now, loc)
	return ok && days >= 1 && days <= NeedsMeNowDays
}

// commitmentIsStale: open, dated, and overdue for longer than
// NeedsMeNowDays.
func commitmentIsStale(it *memoryModels.MemoryItem, now time.Time, loc *time.Location) bool {
	days, ok := commitmentOverdueDays(it, now, loc)
	return ok && days > NeedsMeNowDays
}

// questionNeedsMeNow: an open question gone stale (untouched for
// nudgeStaleAfter) at most NeedsMeNowDays ago. One stale for longer is never
// nudged of, so a dismissal (kept nudgePurgeAfter) outlives its window.
func questionNeedsMeNow(it *memoryModels.MemoryItem, now time.Time, loc *time.Location) bool {
	if it == nil || it.Kind != memoryModels.KindQuestion || it.Status != memoryModels.StatusOpen {
		return false
	}
	staleSince := it.UpdatedAt.Add(nudgeStaleAfter)
	return !staleSince.After(now) && daysBefore(staleSince, now, loc) <= NeedsMeNowDays
}
