//go:build integration
// +build integration

package integration_test

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// TestAnEventsAccountGuestsAreMembers: a guest an event names by account is a
// live member of the workspace (the one member check). An app's bot, a
// member deactivated in Postgres whose graph write hasn't landed yet, or an
// external person, named by account, is not made a guest; the member beside
// them is.
func TestAnEventsAccountGuestsAreMembers(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	ctx := context.Background()

	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	drift := seedCalendarPerson(t, env.PG, dg, "Drift")
	// Deactivated in Postgres; the graph's write not landed yet (DeactivateUser
	// writes Postgres first).
	if _, err := env.PG.Exec(`UPDATE users SET deleted_at = NOW() WHERE id = $1`, drift.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	// An external person's account: the rule invites anyone else by address.
	outsider := seedCalendarPerson(t, env.PG, dg, "Outsider")
	if _, err := env.PG.Exec(`UPDATE users SET is_external = true WHERE id = $1`, outsider.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	// An installed app's bot, made the way the app platform makes it.
	app, err := userBusiness.EnsureAppBot(ctx, uuid.New(), "heron-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}

	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	end := start.Add(time.Hour)
	ev, err := calendarBusiness.Events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Heron sync", Notify: "none",
		Start: calendarBusiness.When{At: &start, Zone: "UTC"}, End: calendarBusiness.When{At: &end, Zone: "UTC"},
		Attendees: []calendarBusiness.GuestInput{{UUID: ben.UserDgraphInfo.Uuid}, {UUID: app.UUID}, {UUID: drift.UserDgraphInfo.Uuid},
			{UUID: outsider.UserDgraphInfo.Uuid}}})
	if err != nil {
		t.Fatalf("Ana's event: %v", err)
	}
	got, err := calendarBusiness.Events.Get(ctx, ana, ev.ID)
	if err != nil {
		t.Fatalf("Ana reads her event: %v", err)
	}
	var guests []string
	for _, g := range got.Attendees {
		if g.UUID != "" && g.UUID != ana.UserDgraphInfo.Uuid {
			guests = append(guests, g.UUID)
		}
	}
	sort.Strings(guests)
	if len(guests) != 1 || guests[0] != ben.UserDgraphInfo.Uuid {
		t.Errorf("the event's account guests are %v, want Ben (%s) alone: not the app's bot (%s), not Drift (%s), not Outsider (%s)",
			guests, ben.UserDgraphInfo.Uuid, app.UUID, drift.UserDgraphInfo.Uuid, outsider.UserDgraphInfo.Uuid)
	}
}
