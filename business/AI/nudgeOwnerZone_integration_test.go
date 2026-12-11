//go:build integration

package business

// The nudge pass counts a commitment's overdue days where its owner is
// (V-1544, bughunt-1 C6; CR-643 F2): both its halves, the read that raises
// nudges (gatherMemoryNudges) and the settle that closes the ones no longer
// needed (settleOpenNudges), with the zone the owner keeps as a person
// preference (CR-643 F1). Counted in UTC instead, an owner in Los Angeles is
// nudged from 16:00 (17:00 in winter) on the day a commitment is due, and the
// nudge on one 14 days overdue there is closed a day early.
//
// Run: PKGS=./business/AI/ (go test -tags=integration ./business/AI/ -run TestTheNudgePassCountsInItsOwnersZone -v)

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	preferencesBusiness "github.com/akashc777/OneCamp/business/Preferences"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	nudgeModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceNudge"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestTheNudgePassCountsInItsOwnersZone(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	integration.StubMqttClient(t)
	// The pass reads every owner from the walk's start.
	walked := nudgeWalkFrom()
	nudgeWalk.Store(uuid.Nil)
	t.Cleanup(func() { nudgeWalk.Store(walked) })

	// Pia keeps her zone, Los Angeles, as a person preference (the calendar's
	// working-hours card), and has no quiet hours.
	pia := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, $2, 'pia', 'pia', NOW(), NOW())`, pia, pia.String()+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if err := preferencesBusiness.Set(ctx, pia, "zone", json.RawMessage(`"America/Los_Angeles"`)); err != nil {
		t.Fatal(err)
	}
	channel := uuid.New()
	zero := "0001-01-01T00:00:00Z"
	dg.Mutate(t, []map[string]any{{"uid": "_:pia", "dgraph.type": "User", "user_uuid": pia.String(), "user_name": "pia",
		"user_channels": []map[string]any{{"uid": "_:ch", "dgraph.type": "Channel", "ch_uuid": channel.String(), "ch_name": "launch", "ch_deleted_at": zero}}}})

	// Her open commitments in #launch, each due on a day picked for it, kept
	// as the app keeps one (memoryDueAt), each with an open nudge.
	commitment := func(content, day string) string {
		t.Helper()
		due, ok := memoryDueAt(day)
		if !ok {
			t.Fatalf("%s is no day", day)
		}
		var id string
		if err := env.PG.QueryRow(`INSERT INTO workspace_memory_items
			(kind, content, status, owner_user_id, channel_uuid, due_at, dedup_hash, created_at, updated_at)
			VALUES ('commitment', $1, 'open', $2, $3, $4, $5, NOW() - interval '30 days', NOW() - interval '30 days')
			RETURNING id`, content, pia, channel, due, uuid.NewString()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := env.PG.Exec(`INSERT INTO workspace_nudges (user_id, kind, title, body, source_type, source_id, status, priority, dedup_key)
			VALUES ($1, $2, 'Overdue commitment', 'You committed to it.', 'memory', $3, 'open', 1, $4)`,
			pia, nudgeModels.KindOverdueCommitment, id, "memory:"+id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	dueToday := commitment("Send the shortlist", "2026-11-24")
	dueLongAgo := commitment("Book the venue", "2026-11-10")
	names := map[string]string{dueToday: "due 24 Nov", dueLongAgo: "due 10 Nov"}

	// 01:00 UTC on 25 Nov: 17:00 on 24 Nov in Los Angeles. The shortlist is
	// due today there, not overdue; the venue is 14 days overdue, the last
	// day it needs her now (NeedsMeNowDays). Counted in UTC, the shortlist
	// would be 1 day overdue and the venue 15, stale.
	now := time.Date(2026, 11, 25, 1, 0, 0, 0, time.UTC)

	t.Run("the read raises only what is overdue where she is", func(t *testing.T) {
		signals, err := gatherMemoryNudges(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		raised := map[string]candidateNudge{}
		for _, c := range signals.candidates {
			if c.userID == pia && c.kind == nudgeModels.KindOverdueCommitment {
				raised[c.sourceID] = c
			}
		}
		if _, ok := raised[dueToday]; ok {
			t.Errorf("the pass raises \"Overdue commitment\" for the shortlist at 17:00 on 24 Nov in Los Angeles, the day it is due")
		}
		c, ok := raised[dueLongAgo]
		if !ok {
			t.Fatalf("the pass raises nothing for the venue, 14 days overdue in Los Angeles; raised %d of hers", len(raised))
		}
		if !strings.Contains(c.body, "(was due Nov 10)") {
			t.Errorf("the venue's nudge says %q; want it was due Nov 10", c.body)
		}
	})

	t.Run("the settle closes only what no longer needs her where she is", func(t *testing.T) {
		settleOpenNudges(ctx, now)
		rows, err := env.PG.Query(`SELECT source_id, status FROM workspace_nudges WHERE user_id = $1`, pia)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		status := map[string]string{}
		for rows.Next() {
			var id, s string
			if err := rows.Scan(&id, &s); err != nil {
				t.Fatal(err)
			}
			status[names[id]] = s
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		// The venue still needs her: its nudge stays open. The shortlist's
		// nudge isn't one it should have (due today): it is closed.
		if status["due 10 Nov"] != "open" {
			t.Errorf("the settle leaves the venue's nudge %q; want open (14 days overdue in Los Angeles)", status["due 10 Nov"])
		}
		if status["due 24 Nov"] == "open" {
			t.Errorf("the settle leaves the shortlist's nudge open; want it closed (due today in Los Angeles)")
		}
	})
}
