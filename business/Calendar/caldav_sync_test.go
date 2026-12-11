package Calendar

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

func TestSyncTokenRoundTrips(t *testing.T) {
	at := time.Date(2026, 11, 19, 9, 30, 0, 123456000, time.UTC)
	cut := at.Add(5 * time.Minute)
	tok := syncToken(at, cut, "0123456789abcdef0123456789abcdef")
	back, backCut, sum, ok := readSyncToken(tok)
	if !ok || !back.Equal(at) || !backCut.Equal(cut) || sum != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("%q read back as %v %v %q %v", tok, back, backCut, sum, ok)
	}
	// A cut before its watermark, or a token of one time alone, isn't one.
	for _, junk := range []string{"", "urn:x", tok + "x", "urn:onecamp:caldav:sync:abc:0123", syncToken(at, cut, "short"),
		syncToken(cut, at, "0123456789abcdef0123456789abcdef"), "urn:onecamp:caldav:sync:1:0123456789abcdef0123456789abcdef"} {
		if _, _, _, ok := readSyncToken(junk); ok {
			t.Errorf("%q was read as a token", junk)
		}
	}
}

func TestSyncFingerprintRefusesASetThatChangedWithoutATombstone(t *testing.T) {
	cal, me, ben := uuid.New(), uuid.New(), uuid.New()
	w := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	before, after := w.Add(-time.Hour), w.Add(time.Minute)
	ev := func(created time.Time, deleted *time.Time) *models.Event {
		return &models.Event{ID: uuid.New(), CalendarID: cal, CreatedAt: created, UpdatedAt: created, DeletedAt: deleted}
	}
	a, b, c := ev(before, nil), ev(before, nil), ev(before, nil)
	view := accessBusiness.Decision{Level: accessBusiness.LevelEdit}
	sum := syncFingerprint(cal, me, view, w, []*models.Event{a, b, c}, nil)

	// What the token implies, rebuilt from now: an edit, an event added
	// after it and one deleted after it (its tombstone) all keep the sum.
	edited := *a
	edited.UpdatedAt = after
	added := ev(after, nil)
	gone := *c
	gone.DeletedAt = &after
	if got := syncFingerprint(cal, me, view, w, []*models.Event{&edited, b, added}, []*models.Event{&gone}); got != sum {
		t.Errorf("an edit, an add and a soft delete moved the sum")
	}
	// One that was added and deleted since leaves it as it was too.
	brief := ev(after, &after)
	if got := syncFingerprint(cal, me, view, w, []*models.Event{a, b, c}, []*models.Event{brief}); got != sum {
		t.Errorf("an event added and deleted since moved the sum")
	}
	// One that left without a tombstone (moved off, no longer shown) does not.
	if got := syncFingerprint(cal, me, view, w, []*models.Event{a, b}, nil); got == sum {
		t.Errorf("an event that left without a tombstone kept the sum")
	}
	// Nor one that came back, or arrived from elsewhere, from before the token.
	if got := syncFingerprint(cal, me, view, w, []*models.Event{a, b, c, ev(before, nil)}, nil); got == sum {
		t.Errorf("an older event that arrived kept the sum")
	}
	// The token is this person's, on this calendar, at what they may see.
	if syncFingerprint(cal, ben, view, w, []*models.Event{a, b, c}, nil) == sum ||
		syncFingerprint(uuid.New(), me, view, w, []*models.Event{a, b, c}, nil) == sum ||
		syncFingerprint(cal, me, accessBusiness.Decision{Level: accessBusiness.LevelView}, w, []*models.Event{a, b, c}, nil) == sum {
		t.Errorf("another person, calendar or view kept the sum")
	}
}

func TestSyncWatermarkStaysForAnUnchangedCalendar(t *testing.T) {
	now := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
	old := now.Add(-time.Hour)
	// Nothing since: the token stays.
	if got := syncWatermark(old, now, old.Add(-time.Minute)); !got.Equal(old) {
		t.Errorf("an unchanged calendar moved the watermark to %v", got)
	}
	// A change settled since: the watermark is that change.
	changed := now.Add(-10 * time.Minute)
	if got := syncWatermark(old, now, changed); !got.Equal(changed) {
		t.Errorf("a settled change: %v", got)
	}
	// A change a minute old is still settling: a write is stamped with the
	// app's clock before it commits (a Google pull stamps a pass's later
	// writes with its start), so the watermark stays five minutes back.
	if got := syncWatermark(old, now, now.Add(-time.Minute)); !got.Equal(now.Add(-5 * time.Minute)) {
		t.Errorf("a change a minute old moved the watermark to %v, want five minutes back", got)
	}
	// A change still settling: never past now less the settling time, so a
	// write committing late is still after it.
	if got := syncWatermark(old, now, now); !got.Equal(now.Add(-syncSettle)) {
		t.Errorf("an unsettled change: %v", got)
	}
}

// syncOn is a sync-collection on cal by who, since token.
func (h *harness) syncOn(who *model.UserInfo, cal uuid.UUID, token string) (DAVSyncDelta, error) {
	h.t.Helper()
	return h.s.DAVSync(context.Background(), who, cal.String(), token, false)
}

// ownCalendar is who's personal calendar.
func (h *harness) ownCalendar(who *model.UserInfo) uuid.UUID {
	h.t.Helper()
	cal, err := h.s.PersonCalendar(context.Background(), who, personOf(who).String())
	if err != nil {
		h.t.Fatal(err)
	}
	return cal
}

func davObjectIDs(objects []DAVObject) []string {
	out := make([]string, 0, len(objects))
	for _, o := range objects {
		out = append(out, o.ID)
	}
	return out
}

// F1 (CR-495, CR-494 F4): a write is stamped with the app's clock before it
// commits, so a token's watermark stays syncSettle behind the read: a write
// stamped two minutes before a sync and committed after it is still told,
// and once settled an unchanged calendar keeps its token.
func TestDAVSyncTellsAWriteStampedBeforeItCommitted(t *testing.T) {
	h := newHarness(t)
	maya := h.member("Maya")
	own := h.ownCalendar(maya)
	start := h.clock.Add(48 * time.Hour)
	late := h.onCalendar(own, maya, "Standup", start, "")
	h.clock = h.clock.Add(time.Hour)
	h.onCalendar(own, maya, "Review", start.Add(2*time.Hour), "")
	h.clock = h.clock.Add(30 * time.Second)
	first, err := h.syncOn(maya, own, "")
	if err != nil || len(first.Changed) != 2 {
		t.Fatalf("the first sync: %d changed (%v)", len(first.Changed), err)
	}
	// A pass that began two minutes ago commits its write now.
	h.store.events[late.ID].UpdatedAt = h.clock.Add(-2 * time.Minute)
	h.clock = h.clock.Add(10 * time.Second)
	second, err := h.syncOn(maya, own, first.Token)
	if err != nil || !slices.Contains(davObjectIDs(second.Changed), late.ID.String()) {
		t.Fatalf("a write stamped before the sync and committed after it was not told: %v (%v)", davObjectIDs(second.Changed), err)
	}
	h.clock = h.clock.Add(syncSettle + time.Minute)
	third, err := h.syncOn(maya, own, second.Token)
	if err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Minute)
	fourth, err := h.syncOn(maya, own, third.Token)
	if err != nil || len(fourth.Changed) != 0 || len(fourth.Gone) != 0 || fourth.Token != third.Token {
		t.Errorf("a settled, unchanged calendar: %d changed, %d gone, token %q -> %q (%v)", len(fourth.Changed), len(fourth.Gone), third.Token, fourth.Token, err)
	}
}

// CR-494 F1: an event sent while younger than the token's watermark is in
// the token's fingerprint all the same, so when it leaves without a
// tombstone (moved off the calendar) the next sync is refused (403), never
// a 207 that keeps it on the phone.
func TestDAVSyncRefusesWhenAnEventSentYoungLeavesWithoutATombstone(t *testing.T) {
	h := newHarness(t)
	maya := h.member("Maya")
	own := h.ownCalendar(maya)
	other, err := h.store.importedCalendar(context.Background(), personOf(maya), "Holidays", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Hour)
	young := h.onCalendar(own, maya, "Just made", h.clock.Add(24*time.Hour), "")
	first, err := h.syncOn(maya, own, "")
	if err != nil || !slices.Contains(davObjectIDs(first.Changed), young.ID.String()) {
		t.Fatalf("the first sync did not send the new event: %v (%v)", davObjectIDs(first.Changed), err)
	}
	h.store.events[young.ID].CalendarID = other
	h.clock = h.clock.Add(time.Second)
	if got, err := h.syncOn(maya, own, first.Token); !errors.Is(err, ErrSyncToken) {
		t.Errorf("an event sent young left without a tombstone, yet the sync answered %v gone %v (%v)", davObjectIDs(got.Changed), got.Gone, err)
	}
}

// F2 (CR-495, CR-494 F2): a calendar holding maxExportEvents shown events
// still syncs: its PROPFIND names a token, the first sync sends them all and
// the next tells the one edit.
func TestDAVSyncsACalendarHoldingTheMostEventsShown(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	maya := h.member("Maya")
	own := h.ownCalendar(maya)
	start := h.clock.Add(24 * time.Hour)
	var edited *models.Event
	for i := range maxExportEvents {
		e := h.onCalendar(own, maya, "Busy", start.Add(time.Duration(i)*time.Minute), "")
		if i == 0 {
			edited = e
		}
	}
	h.clock = h.clock.Add(time.Hour)
	listing, err := h.s.DAVItems(ctx, maya, own.String(), true)
	if err != nil || len(listing.Items) != maxExportEvents || listing.SyncToken == "" {
		t.Fatalf("the PROPFIND: %d items, token %q (%v)", len(listing.Items), listing.SyncToken, err)
	}
	first, err := h.syncOn(maya, own, "")
	if err != nil || len(first.Changed) != maxExportEvents || first.Token == "" {
		t.Fatalf("the first sync: %d changed, token %q (%v)", len(first.Changed), first.Token, err)
	}
	title, seq := "Moved", h.store.events[edited.ID].Sequence
	if _, err := h.s.Update(ctx, maya, edited.ID.String(), EventPatch{Sequence: &seq, Title: &title}); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Minute)
	next, err := h.syncOn(maya, own, first.Token)
	if err != nil || !slices.Equal(davObjectIDs(next.Changed), []string{edited.ID.String()}) || len(next.Gone) != 0 {
		t.Errorf("the delta: %v gone %v (%v)", davObjectIDs(next.Changed), next.Gone, err)
	}
}

// F2: a PROPFIND naming DAV:sync-token on a calendar whose token can't be
// proven (more tombstones since than one read holds) leaves the token out
// and still lists what is on it, never an error (503).
func TestDAVListingLeavesOutATokenItCannotProve(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	maya := h.member("Maya")
	own := h.ownCalendar(maya)
	start := h.clock.Add(24 * time.Hour)
	kept := h.onCalendar(own, maya, "Kept", start, "")
	for i := range maxExportEvents {
		e := h.onCalendar(own, maya, "Gone", start.Add(time.Duration(i+1)*time.Minute), "")
		at := h.clock
		if _, err := h.store.setDeleted(ctx, e.ID, &at, nil, at, nil); err != nil {
			t.Fatal(err)
		}
	}
	listing, err := h.s.DAVItems(ctx, maya, own.String(), true)
	if err != nil || listing.SyncToken != "" || len(listing.Items) != 1 || listing.Items[0].ID != kept.ID.String() {
		t.Fatalf("the PROPFIND: %d items, token %q (%v)", len(listing.Items), listing.SyncToken, err)
	}
}

// NB1 (CR-495; CR-494 NB3): a reader who sees a calendar as busy alone is
// told the ids of deleted events it was shown, never a free one's.
func TestDAVSyncTellsABusyOnlyReaderOnlyTheDeletesItWasShown(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	jonas, lee := h.member("Jonas"), h.member("Lee")
	freeBusyChoices(t, true, nil)
	lees := h.ownCalendar(lee)
	start := h.clock.Add(24 * time.Hour)
	busy := h.onCalendar(lees, lee, "Dentist", start, "")
	free := h.onCalendar(lees, lee, "Focus", start.Add(2*time.Hour), "")
	h.store.events[free.ID].Transparency = transparencyTransparent
	h.clock = h.clock.Add(time.Hour)
	first, err := h.syncOn(jonas, lees, "")
	if err != nil || !slices.Equal(davObjectIDs(first.Changed), []string{busy.ID.String()}) {
		t.Fatalf("Jonas's first sync of Lee's calendar: %v (%v)", davObjectIDs(first.Changed), err)
	}
	h.clock = h.clock.Add(time.Minute) // deleted after the sync's read
	for _, e := range []*models.Event{busy, free} {
		if err := h.s.Delete(ctx, lee, e.ID.String(), "all", nil); err != nil {
			t.Fatal(err)
		}
	}
	h.clock = h.clock.Add(time.Minute)
	next, err := h.syncOn(jonas, lees, first.Token)
	if err != nil || len(next.Changed) != 0 || !slices.Equal(next.Gone, []string{busy.ID.String()}) {
		t.Errorf("Jonas was told %v gone (want only the busy event %s) (%v)", next.Gone, busy.ID, err)
	}
}
