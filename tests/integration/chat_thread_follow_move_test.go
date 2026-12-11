//go:build integration
// +build integration

package integration_test

// The move of chat-thread follow choices into resource_follows (store audit
// F5, business/ChatThread FollowMove), against real Postgres 12: on a DB
// migrated from blank it writes nothing; on one with thread_participants rows
// of every follow value it moves on (as "all") and off (as "none") and leaves
// auto alone; a second run changes nothing; a choice made after the upgrade is
// never overwritten; and the install records it ran, once.
//
// Run: go test -tags=integration ./tests/integration/ -run TestThreadFollowMove -v

import (
	"context"
	"testing"

	"github.com/google/uuid"

	chatThreadBusiness "github.com/akashc777/OneCamp/business/ChatThread"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	integration "github.com/akashc777/OneCamp/tests/integration"
)

func TestThreadFollowMove(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	rows := func() map[string]string {
		t.Helper()
		got := map[string]string{}
		r, err := env.PG.Query(`SELECT user_uuid::text || ':' || resource_uuid, mode FROM resource_follows WHERE resource_kind = 'thread'`)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		for r.Next() {
			var k, m string
			if err := r.Scan(&k, &m); err != nil {
				t.Fatal(err)
			}
			got[k] = m
		}
		return got
	}

	// From blank: nothing to move.
	if c, err := chatThreadBusiness.FollowMove.Repair(ctx); err != nil || c.Moved != 0 || len(rows()) != 0 {
		t.Fatalf("on a blank DB the move wrote %+v (%v), rows %v", c, err, rows())
	}

	// With data: a thread whose people chose on, off and auto, and one on whose
	// choice was changed to none after the upgrade (through /follows).
	thread := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO threads (id, resource_kind, resource_uuid, created_by)
		VALUES ($1, 'channel', $2, $3)`, thread, uuid.NewString(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	on, off, auto, later := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for who, follow := range map[uuid.UUID]string{on: "on", off: "off", auto: "auto", later: "on"} {
		if _, err := env.PG.Exec(`INSERT INTO thread_participants (thread_id, user_uuid, role, follow) VALUES ($1, $2, 'reader', $3)`, thread, who, follow); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.PG.Exec(`INSERT INTO resource_follows (user_uuid, resource_kind, resource_uuid, mode) VALUES ($1, 'thread', $2, 'none')`, later, thread.String()); err != nil {
		t.Fatal(err)
	}
	key := func(u uuid.UUID) string { return u.String() + ":" + thread.String() }
	want := map[string]string{key(on): "all", key(off): "none", key(later): "none"}
	c, err := chatThreadBusiness.FollowMove.Repair(ctx)
	if err != nil || c.Moved != 2 {
		t.Fatalf("the move wrote %+v (%v), want 2 (on and off; auto is no row, and the later choice stays)", c, err)
	}
	if got := rows(); len(got) != len(want) || got[key(on)] != "all" || got[key(off)] != "none" || got[key(later)] != "none" {
		t.Fatalf("after the move: %v, want %v", got, want)
	}
	if c, err := chatThreadBusiness.FollowMove.Repair(ctx); err != nil || c.Moved != 0 {
		t.Fatalf("a second run wrote %+v (%v), want nothing", c, err)
	}
	if got := rows(); len(got) != len(want) || got[key(later)] != "none" {
		t.Fatalf("after a second run: %v, want %v", got, want)
	}

	// The install runs it to the end once, then skips it.
	if _, ran, err := chatThreadBusiness.FollowMove.Run(ctx); err != nil || !ran {
		t.Fatalf("the first start's run: ran %v (%v)", ran, err)
	}
	if _, ran, err := chatThreadBusiness.FollowMove.Run(ctx); err != nil || ran {
		t.Fatalf("a later start ran it again: ran %v (%v)", ran, err)
	}
}
