//go:build integration

package integration_test

// The calendar's change rule for what an event's call made, asked by an
// override's own id, reads the override's series in the same page
// (CODE-REVIEWER-898 item 3): domain/CalendarV2 EventsWithTheirSeries, its
// second UNION, the series of a live override named by its own id. An
// instance changed on its own holds its series' call, so the series'
// organiser may change it and a guest he doesn't let change it may not; once
// the override is in the trash, it is not found. Since CR 4970 every change
// of a call's artefacts (CallArtefactKeysToChange) and Settings > Archive's
// recordings (EventsTheyMayChange) run this statement; the in-memory store in
// business/Calendar only imitates it, so this runs it on real Postgres.

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	"github.com/google/uuid"
)

func TestTheChangeRuleAskedByAnOverridesOwnIDReadsItsSeries(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	ctx := context.Background()
	env, dg := calendarStores(t)
	sam := seedCalendarPerson(t, env.PG, dg, "Sam")
	maya := seedCalendarPerson(t, env.PG, dg, "Maya")
	events := calendarBusiness.Events

	// A daily Standup of three that Sam organises, with Maya a guest he
	// doesn't let change it; the second Standup is renamed on its own, which
	// makes it an override of the series.
	first := time.Now().UTC().Truncate(24 * time.Hour).Add(9 * time.Hour)
	end, no := first.Add(30*time.Minute), false
	series, err := events.Create(ctx, sam, calendarBusiness.EventInput{Title: "Standup", Notify: "none",
		Start: calendarBusiness.When{At: &first, Zone: "UTC"}, End: calendarBusiness.When{At: &end},
		Attendees:       []calendarBusiness.GuestInput{{UUID: maya.UserPostgresInfo.Id.String()}},
		GuestsCanModify: &no, Recurrence: &calendarBusiness.Recurrence{Rule: "FREQ=DAILY;COUNT=3"}})
	if err != nil {
		t.Fatalf("Sam's Standup: %v", err)
	}
	seriesID := uuid.MustParse(series.ID)
	second := first.AddDate(0, 0, 1)
	ref := series.ID + "_" + second.Format("20060102T150405Z")
	alone := "Standup, on its own"
	if _, err := events.Update(ctx, sam, ref, calendarBusiness.EventPatch{Sequence: &series.Sequence, Title: &alone, Scope: calendarBusiness.ScopeThis}); err != nil {
		t.Fatalf("Sam renames the second Standup on its own: %v", err)
	}
	var override uuid.UUID
	if err := env.PG.QueryRow(`SELECT id FROM events WHERE series_id = $1 AND recurrence_id = $2 AND deleted_at IS NULL`, seriesID, second).Scan(&override); err != nil {
		t.Fatalf("the second Standup's override: %v", err)
	}

	// Asked by the override's own id: the instance it is, held by its series.
	keys, err := events.CallArtefactKeysToChange(ctx, sam, override.String())
	if err != nil || !slices.Equal(keys.Events, []uuid.UUID{override, seriesID}) {
		t.Errorf("Sam asked by the override's own id: %v (%v), want the events [override %s, series %s]", keys.Events, err, override, seriesID)
	}
	if _, err := events.CallArtefactKeysToChange(ctx, maya, override.String()); !errors.Is(err, calendarBusiness.ErrOnlyCreatorChanges) {
		t.Errorf("Maya, a guest who may not change it, asked by the override's own id: %v, want %v", err, calendarBusiness.ErrOnlyCreatorChanges)
	}
	// The page rule alike: the override's id alone (its series read by the
	// second UNION only), and beside the instance's ref.
	for _, asked := range [][]string{{override.String()}, {override.String(), ref}} {
		may, err := events.EventsTheyMayChange(ctx, sam, asked)
		if err != nil {
			t.Fatalf("Sam's page %v: %v", asked, err)
		}
		for _, id := range asked {
			if !may[id] {
				t.Errorf("Sam's page %v: he may not change %s, which he organises (%v)", asked, id, may)
			}
		}
		if theirs, err := events.EventsTheyMayChange(ctx, maya, asked); err != nil || len(theirs) != 0 {
			t.Errorf("Maya's page %v: %v (%v), want none: she may only read it", asked, theirs, err)
		}
	}

	// The second Standup deleted on its own: its override goes to the trash,
	// and both ways of asking answer as for no event.
	if err := events.Delete(ctx, sam, ref, calendarBusiness.ScopeThis, nil); err != nil {
		t.Fatalf("Sam deletes the second Standup on its own: %v", err)
	}
	var trashed bool
	if err := env.PG.QueryRow(`SELECT deleted_at IS NOT NULL FROM events WHERE id = $1`, override).Scan(&trashed); err != nil || !trashed {
		t.Fatalf("the override after the delete: in the trash %v (%v), want in the trash", trashed, err)
	}
	if _, err := events.CallArtefactKeysToChange(ctx, sam, override.String()); !errors.Is(err, calendarBusiness.ErrEventNotFound) {
		t.Errorf("Sam asked by the trashed override's own id: %v, want %v", err, calendarBusiness.ErrEventNotFound)
	}
	if may, err := events.EventsTheyMayChange(ctx, sam, []string{override.String(), ref}); err != nil || len(may) != 0 {
		t.Errorf("Sam's page of the trashed override and its instance: %v (%v), want none: not found", may, err)
	}
}
