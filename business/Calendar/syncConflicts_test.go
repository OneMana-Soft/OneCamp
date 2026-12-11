package Calendar

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	calendarSyncBusiness "github.com/akashc777/OneCamp/business/CalendarSync"
	ICS "github.com/akashc777/OneCamp/business/ICS"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
)

// memConflict is a conflict as calendar_sync_conflicts keeps it: resolvedHow
// is "" while it is open.
type memConflict struct {
	models.SyncConflict
	resolvedHow string
}

func (m *memLedger) keepConflicts(_ context.Context, cs []models.SyncConflict) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range cs {
		for i := range m.conflicts {
			if m.conflicts[i].EventID == c.EventID && m.conflicts[i].resolvedHow == "" {
				m.conflicts[i].resolvedHow = conflictSuperseded
			}
		}
		m.conflicts = append(m.conflicts, memConflict{SyncConflict: c})
	}
	return nil
}

func (m *memLedger) conflictsOf(_ context.Context, owner uuid.UUID, limit, offset int) ([]models.SyncConflict, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []models.SyncConflict
	for i := len(m.conflicts) - 1; i >= 0; i-- {
		if c := m.conflicts[i]; c.OwnerID == owner && c.resolvedHow == "" {
			out = append(out, c.SyncConflict)
		}
	}
	out = out[min(offset, len(out)):]
	return out[:min(limit, len(out))], nil
}

func (m *memLedger) openConflict(_ context.Context, id, owner uuid.UUID) (*models.SyncConflict, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.conflicts {
		if c.ID == id && c.OwnerID == owner && c.resolvedHow == "" {
			return &c.SyncConflict, nil
		}
	}
	return nil, nil
}

func (m *memLedger) resolveConflict(_ context.Context, id, owner uuid.UUID, how string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, c := range m.conflicts {
		if c.ID == id && c.OwnerID == owner && c.resolvedHow == "" {
			m.conflicts[i].resolvedHow = how
			return true, nil
		}
	}
	return false, nil
}

// conflictHows is each kept conflict's losing title and how it was resolved
// ("" open), oldest first.
func (m *memLedger) conflictHows(t *testing.T) []string {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, c := range m.conflicts {
		var v LosingVersion
		if err := json.Unmarshal(c.Losing, &v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v.Title+"|"+c.resolvedHow)
	}
	return out
}

// When both sides changed an event, the later change wins as before; when it
// is the provider's, OneCamp's losing version is kept, once per event: a
// newer conflict supersedes the open one. When OneCamp's change is the later,
// it is sent and nothing is kept. Only the event's owner sees, keeps or
// dismisses it, and Keep mine puts the losing version back through the
// ordinary edit, which sends it.
func TestAConflictTheProviderWinsKeepsTheOwnersLosingVersion(t *testing.T) {
	h := newHarness(t)
	sam, maya := h.member("Sam"), h.member("Maya")
	g := newLiveGoogle(func() time.Time { return h.clock })
	start := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	standup := func(title string) {
		h.clock = h.clock.Add(time.Minute)
		g.put(calendarSyncBusiness.Change{ExternalID: "st", Event: ICS.Event{UID: "standup@google.com", Summary: title, Start: start, End: start.Add(15 * time.Minute), Zone: "UTC"}})
	}
	standup("Standup")
	ledger, sweep := syncWithGoogle(t, h, sam, g)
	sweep()
	ctx := context.Background()
	editWith := func(p EventPatch) {
		t.Helper()
		h.clock = h.clock.Add(time.Minute)
		e := eventFromGoogle(h, "standup@google.com")
		seq := e.Sequence
		p.Sequence = &seq
		if _, err := h.s.Update(ctx, sam, e.ID.String(), p); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(title string) {
		t.Helper()
		editWith(EventPatch{Title: &title})
	}
	title := func() string { return eventFromGoogle(h, "standup@google.com").Title }

	// Only Google changed it, while it was in step: Google's change is
	// taken, and nothing is kept (the commonest pull).
	standup("Standup, moved at Google")
	sweep()
	if got := title(); got != "Standup, moved at Google" {
		t.Fatalf("Google's change wasn't taken: %q", got)
	}
	if got := ledger.conflictHows(t); len(got) != 0 {
		t.Fatalf("a change only Google made kept a conflict: %v", got)
	}

	// Sam's change, then Google's later one: Google's wins, Sam's is kept.
	edit("Standup, Sam's agenda")
	standup("Standup at Google")
	sweep()
	if got := title(); got != "Standup at Google" {
		t.Fatalf("the later change didn't win: %q", got)
	}
	if got := ledger.conflictHows(t); !slices.Equal(got, []string{"Standup, Sam's agenda|"}) {
		t.Fatalf("conflicts %v", got)
	}

	// Google's change, then Sam's later one: Sam's wins and is sent; nothing
	// more is kept.
	standup("Standup moved at Google")
	edit("Standup, Sam's later agenda")
	sweep()
	if got := title(); got != "Standup, Sam's later agenda" {
		t.Fatalf("the later change didn't win: %q", got)
	}
	if got := ledger.conflictHows(t); !slices.Equal(got, []string{"Standup, Sam's agenda|"}) {
		t.Fatalf("OneCamp's winning change kept a conflict: %v", got)
	}
	sweep()

	// Another conflict on the event supersedes the open one. Sam's change
	// also made it private and free; an incremental pull takes Google's
	// public, busy version over both.
	third, private, free := "Standup, Sam's third agenda", visibilityPrivate, transparencyTransparent
	editWith(EventPatch{Title: &third, Visibility: &private, Transparency: &free})
	standup("Standup, Google's third")
	sweep()
	if e := eventFromGoogle(h, "standup@google.com"); e.Visibility == visibilityPrivate || e.Transparency == transparencyTransparent {
		t.Fatalf("Google's later change didn't replace private, free: %q %q", e.Visibility, e.Transparency)
	}
	if got := ledger.conflictHows(t); !slices.Equal(got, []string{"Standup, Sam's agenda|superseded", "Standup, Sam's third agenda|"}) {
		t.Fatalf("conflicts %v", got)
	}

	// Sam lists it; Maya sees nothing of it, and can neither keep nor
	// dismiss it.
	list, err := h.s.SyncConflicts(ctx, sam, nil)
	if err != nil || len(list.Conflicts) != 1 {
		t.Fatalf("Sam's conflicts %+v %v", list, err)
	}
	c := list.Conflicts[0]
	e := eventFromGoogle(h, "standup@google.com")
	if c.Event != e.ID.String() || c.Provider != "google" || c.Losing.Title != "Standup, Sam's third agenda" || c.Losing.Start.At == nil || !c.Losing.Start.At.Equal(start) {
		t.Fatalf("Sam's conflict %+v", c)
	}
	if theirs, err := h.s.SyncConflicts(ctx, maya, nil); err != nil || len(theirs.Conflicts) != 0 {
		t.Fatalf("Maya sees %+v %v", theirs, err)
	}
	if _, err := h.s.KeepMine(ctx, maya, c.ID); !errors.Is(err, ErrNoSuchSyncConflict) {
		t.Fatalf("Maya kept Sam's: %v", err)
	}
	if err := h.s.DismissConflict(ctx, maya, c.ID); !errors.Is(err, ErrNoSuchSyncConflict) {
		t.Fatalf("Maya dismissed Sam's: %v", err)
	}
	if got := title(); got != "Standup, Google's third" {
		t.Fatalf("Maya's keep changed it: %q", got)
	}

	// Keep mine, a minute on, puts Sam's version back as Sam's own edit,
	// which is sent.
	h.clock = h.clock.Add(time.Minute)
	if _, err := h.s.KeepMine(ctx, sam, c.ID); err != nil {
		t.Fatal(err)
	}
	if got := title(); got != "Standup, Sam's third agenda" {
		t.Fatalf("Keep mine left %q", got)
	}
	if e := eventFromGoogle(h, "standup@google.com"); e.Visibility != visibilityPrivate || e.Transparency != transparencyTransparent {
		t.Fatalf("Keep mine didn't put back private, free: %q %q", e.Visibility, e.Transparency)
	}
	sweep()
	if p := g.pushed(); !slices.Contains(p, "update Standup, Sam's third agenda") {
		t.Fatalf("Keep mine wasn't sent: %v", p)
	}
	if got := ledger.conflictHows(t); !slices.Equal(got, []string{"Standup, Sam's agenda|superseded", "Standup, Sam's third agenda|kept"}) {
		t.Fatalf("conflicts %v", got)
	}
	if _, err := h.s.KeepMine(ctx, sam, c.ID); !errors.Is(err, ErrNoSuchSyncConflict) {
		t.Fatalf("a kept conflict was kept again: %v", err)
	}

	// Dismissed, it is resolved and the event left as it is.
	edit("Standup, Sam's fourth")
	standup("Standup, Google's fourth")
	sweep()
	list, err = h.s.SyncConflicts(ctx, sam, nil)
	if err != nil || len(list.Conflicts) != 1 {
		t.Fatalf("Sam's conflicts %+v %v", list, err)
	}
	if err := h.s.DismissConflict(ctx, sam, list.Conflicts[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := title(); got != "Standup, Google's fourth" {
		t.Fatalf("dismiss changed it: %q", got)
	}
	if got := ledger.conflictHows(t); got[len(got)-1] != "Standup, Sam's fourth|dismissed" {
		t.Fatalf("conflicts %v", got)
	}
}
