package Calendar

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// The calendar's change rule for what an event's call made is asked for a
// page of events at once (EventsTheyMayChange, MAIN CR 4970): its organiser
// may change an event, a guest only where the organiser lets guests change
// it, nobody else (a workspace admin outside it neither); an instance is
// decided as its series is, by its ref or by its override's own id; an
// instance its series doesn't have, an event in the trash, a ref to no event
// and one that isn't an event id are nobody's. Each answer is the one the
// single event's rule (CallArtefactKeysToChange) gives, which asks the page's
// rule for its one id.
func TestAPageOfEventsIsDecidedByTheEventsOwnChangeRule(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	lon := zone(t, "Europe/London")
	jonas, maya, lee, ada := h.member("Jonas"), h.member("Maya"), h.member("Lee"), h.adminOf("Ada")

	review := h.create(jonas, "Design review", maya, lee)
	open := h.create(jonas, "Open plan", maya)
	yes := true
	if _, err := h.s.Update(ctx, jonas, open.ID, EventPatch{Sequence: seq(open.Sequence), GuestsCanModify: &yes}); err != nil {
		t.Fatal(err)
	}
	gone := h.create(jonas, "Cancelled offsite", maya)
	h.store.mu.Lock()
	h.store.events[uuid.MustParse(gone.ID)].DeletedAt = &h.clock
	h.store.mu.Unlock()

	standUp := h.series(jonas, "Stand-up", "FREQ=WEEKLY", time.Date(2026, 10, 20, 9, 15, 0, 0, lon), 30, maya)
	occurrence := instanceRef(uuid.MustParse(standUp.ID), time.Date(2026, 10, 27, 9, 15, 0, 0, lon), false)
	notOne := instanceRef(uuid.MustParse(standUp.ID), time.Date(2026, 10, 28, 9, 15, 0, 0, lon), false)
	in := h.between(jonas, time.Date(2026, 11, 2, 0, 0, 0, 0, lon), time.Date(2026, 11, 4, 0, 0, 0, 0, lon))
	if len(in) != 1 {
		t.Fatalf("the stand-up of 3 Nov: %d instances", len(in))
	}
	later := "Stand-up (late start)"
	if _, err := h.s.Update(ctx, jonas, in[0].ID, EventPatch{Sequence: &in[0].Sequence, Title: &later, Scope: ScopeThis}); err != nil {
		t.Fatal(err)
	}
	var override string
	h.store.mu.Lock()
	for id, e := range h.store.events {
		if e.SeriesID != nil && e.SeriesID.String() == standUp.ID {
			override = id.String()
		}
	}
	h.store.mu.Unlock()
	if override == "" {
		t.Fatal("changing one stand-up made no override")
	}

	refs := []string{review.ID, open.ID, gone.ID, standUp.ID, occurrence, notOne, override, uuid.NewString(), "not an event id"}
	all := map[string]bool{review.ID: true, open.ID: true, standUp.ID: true, occurrence: true, override: true}
	for _, c := range []struct {
		name string
		who  *model.UserInfo
		want map[string]bool
	}{
		{"Jonas, the organiser", jonas, all},
		{"Maya, a guest the organiser lets change one event", maya, map[string]bool{open.ID: true}},
		{"Lee, a guest who may only read", lee, map[string]bool{}},
		{"Ada, a workspace admin on none of them", ada, map[string]bool{}},
	} {
		got, err := h.s.EventsTheyMayChange(ctx, c.who, refs)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s may change %v, want %v", c.name, got, c.want)
		}
		for _, ref := range refs {
			_, err := h.s.CallArtefactKeysToChange(ctx, c.who, ref)
			if (err == nil) != got[ref] {
				t.Errorf("%s, %s: the page says %v, the event's own rule %v", c.name, ref, got[ref], err)
			}
		}
	}
	// The single event's rule keeps its words: a guest who may only read is
	// refused as for any change, anyone else as for no event at all.
	if _, err := h.s.CallArtefactKeysToChange(ctx, maya, occurrence); !errors.Is(err, ErrOnlyCreatorChanges) {
		t.Errorf("Maya, a guest of the series, on its instance: %v, want only its organiser changes it", err)
	}
	if _, err := h.s.CallArtefactKeysToChange(ctx, ada, override); !errors.Is(err, ErrEventNotFound) {
		t.Errorf("Ada on the override: %v, want no such event", err)
	}
	if keys, err := h.s.CallArtefactKeysToChange(ctx, jonas, override); err != nil ||
		!reflect.DeepEqual(keys.Events, []uuid.UUID{uuid.MustParse(override), uuid.MustParse(standUp.ID)}) {
		t.Errorf("Jonas on the override: %+v, %v; want the override's keys and its series'", keys, err)
	}
}

// A page is two reads however many events it holds, instances and overrides
// among them (the events with their series, then their guests), never a read
// an event; a read that fails answers nothing.
func TestAPageOfEventsIsTwoReadsWhateverItsSize(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	lon := zone(t, "Europe/London")
	jonas, maya := h.member("Jonas"), h.member("Maya")
	standUp := h.series(jonas, "Stand-up", "FREQ=DAILY", time.Date(2026, 10, 20, 9, 15, 0, 0, lon), 30, maya)
	in := h.between(jonas, time.Date(2026, 10, 21, 0, 0, 0, 0, lon), time.Date(2026, 10, 22, 0, 0, 0, 0, lon))
	title := "Stand-up, moved"
	if _, err := h.s.Update(ctx, jonas, in[0].ID, EventPatch{Sequence: &in[0].Sequence, Title: &title, Scope: ScopeThis}); err != nil {
		t.Fatal(err)
	}
	var refs []string
	h.store.mu.Lock()
	for id, e := range h.store.events {
		if e.SeriesID != nil {
			refs = append(refs, id.String())
		}
	}
	h.store.mu.Unlock()
	refs = append(refs, standUp.ID, instanceRef(uuid.MustParse(standUp.ID), time.Date(2026, 10, 23, 9, 15, 0, 0, lon), false))
	for _, n := range []int{1, 10, 50} {
		page := append([]string(nil), refs...)
		for i := 0; i < n; i++ {
			page = append(page, h.create(jonas, fmt.Sprintf("Review %d", i), maya).ID)
		}
		h.store.resetReads()
		got, err := h.s.EventsTheyMayChange(ctx, jonas, page)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(page) {
			t.Errorf("%d events: Jonas may change %d of his %d", n, len(got), len(page))
		}
		if pages, guests, one := h.store.readsOf("eventsWithSeries"), h.store.readsOf("attendees"), h.store.readsOf("get"); pages != 1 || guests != 1 || one != 0 {
			t.Errorf("%d events: read the page %d times, its guests %d, one event %d; want once, once, never", len(page), pages, guests, one)
		}
	}
	for _, read := range []string{"eventsWithSeries", "attendees"} {
		h.store.mu.Lock()
		h.store.failNext = map[string]error{read: errors.New("Postgres is down")}
		h.store.mu.Unlock()
		if got, err := h.s.EventsTheyMayChange(ctx, jonas, refs); err == nil || got != nil {
			t.Errorf("with %s failing: %v, %v; want nothing and the error", read, got, err)
		}
	}
}
