//go:build integration
// +build integration

package integration_test

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/tests/integration"
)

// TestEveryGrantGoesOnlyToAMember: the one member check (OnlyMembers) says no
// to everyone who isn't a live member of the workspace (an app's bot, a
// deactivated member, one deactivated in Postgres whose graph write hasn't
// landed yet, an external person), and the share pickers offer members only.
func TestEveryGrantGoesOnlyToAMember(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	searcher, mate, gone, drift, outsider := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	now := time.Now()
	for _, p := range []struct {
		id       uuid.UUID
		name     string
		external bool
		off      *time.Time
	}{
		{searcher, "kestrel-searcher", false, nil}, {mate, "kestrel-mate", false, nil},
		{gone, "kestrel-gone", false, &now}, {drift, "kestrel-drift", false, &now}, {outsider, "kestrel-outsider", true, nil},
	} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, is_external, deleted_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())`, p.id, p.name+"@example.test", p.name, p.name, p.external, p.off); err != nil {
			t.Fatalf("seed %s: %v", p.name, err)
		}
	}
	off := now.UTC().Format(time.RFC3339)
	dg.Mutate(t, []map[string]any{
		{"uid": "_:searcher", "dgraph.type": "User", "user_uuid": searcher.String(), "user_name": "kestrel-searcher"},
		{"uid": "_:mate", "dgraph.type": "User", "user_uuid": mate.String(), "user_name": "kestrel-mate"},
		{"uid": "_:gone", "dgraph.type": "User", "user_uuid": gone.String(), "user_name": "kestrel-gone", "user_deleted_at": off},
		// Deactivated in Postgres, the graph's write not landed yet (DeactivateUser
		// writes Postgres first; a failed graph write is retried by the admin).
		{"uid": "_:drift", "dgraph.type": "User", "user_uuid": drift.String(), "user_name": "kestrel-drift"},
		{"uid": "_:outsider", "dgraph.type": "User", "user_uuid": outsider.String(), "user_name": "kestrel-outsider", "is_external": true},
	})
	// An installed app's bot, made the way the app platform makes it.
	app, err := userBusiness.EnsureAppBot(ctx, uuid.New(), "kestrel-app", "")
	if err != nil {
		t.Fatalf("the app's bot: %v", err)
	}
	// A bot row not flagged external (every writer flags both; a row made by
	// hand or before bots were external by class): a bot is refused by its own
	// flag, not by is_external.
	botOnly := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, is_bot, is_external, created_at, updated_at)
		VALUES ($1, 'kestrel-botonly@example.test', 'kestrel-botonly', 'kestrel-botonly', true, false, NOW(), NOW())`, botOnly); err != nil {
		t.Fatalf("seed the bot row: %v", err)
	}
	if _, err := userDomain.BackfillSearchNames(ctx); err != nil {
		t.Fatal(err)
	}

	t.Run("OnlyMembers says no to everyone who isn't a live member", func(t *testing.T) {
		for name, id := range map[string]string{"an app's bot": app.UUID, "a deactivated member": gone.String(),
			"a member deactivated in Postgres alone": drift.String(), "an external person": outsider.String(),
			"a bot row not flagged external": botOnly.String()} {
			if ok, err := principalBusiness.OnlyMembers(ctx, []string{id}); err != nil || ok {
				t.Errorf("%s: OnlyMembers said %v, %v, want false", name, ok, err)
			}
			if ok, err := principalBusiness.OnlyMembers(ctx, []string{mate.String(), id}); err != nil || ok {
				t.Errorf("a member and %s: OnlyMembers said %v, %v, want false", name, ok, err)
			}
		}
		if ok, err := principalBusiness.OnlyMembers(ctx, []string{mate.String(), searcher.String()}); err != nil || !ok {
			t.Errorf("two members: OnlyMembers said %v, %v, want true", ok, err)
		}
	})

	want := []string{mate.String(), searcher.String()}
	sort.Strings(want)
	offered := func(t *testing.T, ids []string) {
		t.Helper()
		sort.Strings(ids)
		if len(ids) != len(want) || (len(ids) == 2 && (ids[0] != want[0] || ids[1] != want[1])) {
			names := map[string]string{mate.String(): "mate", searcher.String(): "searcher", gone.String(): "a deactivated member",
				drift.String(): "a member deactivated in Postgres alone", outsider.String(): "an external person", app.UUID: "an app's bot"}
			var got []string
			for _, id := range ids {
				got = append(got, names[id])
			}
			t.Errorf("offered %v, want the two members alone", got)
		}
	}

	t.Run("S5 the doc share picker offers members only", func(t *testing.T) {
		users, err := docBusiness.SearchUsersForDoc(ctx, searcher.String(), "", "kestrel")
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, u := range users {
			ids = append(ids, u.Uuid)
		}
		offered(t, ids)
	})

	t.Run("the board share picker offers members only", func(t *testing.T) {
		users, err := boardBusiness.SearchUsersForBoard(ctx, searcher.String(), "", "kestrel")
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, u := range users {
			ids = append(ids, u.Uuid)
		}
		offered(t, ids)
	})

	t.Run("S8 the channel add picker offers members only", func(t *testing.T) {
		room := uuid.NewString()
		dg.Mutate(t, []map[string]any{{"uid": "_:room", "dgraph.type": "Channel", "ch_uuid": room, "ch_name": "kestrel-room", "ch_private": false}})
		users, err := userBusiness.UsersListNotExistInGivenChannel(ctx, room)
		if err != nil {
			t.Fatal(err)
		}
		// The picker lists everyone outside the channel: this test's people only.
		ours := map[string]bool{searcher.String(): true, mate.String(): true, gone.String(): true, drift.String(): true,
			outsider.String(): true, app.UUID: true, botOnly.String(): true}
		var ids []string
		for _, u := range users {
			if ours[u.Uuid] {
				ids = append(ids, u.Uuid)
			}
		}
		offered(t, ids)
	})

	t.Run("MembersOf keeps the members in their order, and nobody left is []", func(t *testing.T) {
		// Members in the reverse of their sorted order, so a sort can't pass.
		first, second := mate.String(), searcher.String()
		if first < second {
			first, second = second, first
		}
		person := func(id string) *dgraphStruct.DgraphUser { return &dgraphStruct.DgraphUser{Uuid: id} }
		kept, err := principalBusiness.MembersOf(ctx, []*dgraphStruct.DgraphUser{person(first), person(gone.String()),
			person(app.UUID), nil, person("not-a-uuid"), person(drift.String()), person(second), person(outsider.String())})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range kept {
			got = append(got, p.Uuid)
		}
		if strings.Join(got, " ") != first+" "+second {
			t.Errorf("kept %v, want the two members in the order given: %v", got, []string{first, second})
		}
		for name, people := range map[string][]*dgraphStruct.DgraphUser{"nobody given": nil,
			"no member among them": {person(gone.String()), person(botOnly.String()), person(outsider.String())}} {
			kept, err := principalBusiness.MembersOf(ctx, people)
			if err != nil || kept == nil || len(kept) != 0 {
				t.Errorf("%s: MembersOf gave %v (nil %v), %v, want []", name, kept, kept == nil, err)
			}
		}
	})
}
