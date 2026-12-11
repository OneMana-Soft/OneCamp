//go:build integration
// +build integration

package integration_test

// V-1460: the share boxes (the board and doc people searches) and the people
// picker (business/User.GetChannelsAndUsers, behind the calendar share and
// forwarding) find a member by their whole email address, typed in any case,
// as they find them by name, against Postgres 12 and Dgraph. An address finds
// only whom the search shows by name: a deactivated member is not found by
// theirs, and part of an address finds nobody by it.
//
// Setup as TestPeopleSearchByEveryName (people_search_test.go):
// integration.SetupEnv, postgresInit.ConnectPostgres, integration.SetupDgraph
// and its Mutate, then userDomain.BackfillSearchNames.
//
// Run: go test -tags=integration ./tests/integration/ -run TestShareBoxesFindAMemberByTheirExactEmail -v

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestShareBoxesFindAMemberByTheirExactEmail(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)

	ivy, kofi, dara, me := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	const (
		ivyAddr  = "ivy.chen@example.test"
		kofiAddr = "qa.lead@north.example.test" // nothing in common with Kofi Mensah, kofi.m
		daraAddr = "dara.okafor@example.test"
	)
	for _, p := range []struct {
		id              uuid.UUID
		email, username string
		deactivated     bool
	}{
		{ivy, ivyAddr, "ivy.c", false},
		{kofi, kofiAddr, "kofi.m", false},
		{dara, daraAddr, "dara.o", true},
		{me, "me@example.test", "me", false},
	} {
		// deleted_at as DeactivateUser writes it.
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, created_at, updated_at, deleted_at)
			VALUES ($1, $2, $3, NOW(), NOW(), CASE WHEN $4 THEN NOW() END)`, p.id, p.email, p.username, p.deactivated); err != nil {
			t.Fatal(err)
		}
	}
	// A live member's node carries the zero deletion time (Ivy) or none at
	// all (Kofi); a deactivated one's carries when (as writeGraphDeletedAt).
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:ivy", "dgraph.type": "User", "user_uuid": ivy.String(), "user_name": "Ivy", "user_full_name": "Ivy Chen", "user_email_id": ivyAddr, "user_deleted_at": "0001-01-01T00:00:00Z"},
		{"uid": "_:kofi", "dgraph.type": "User", "user_uuid": kofi.String(), "user_name": "Kofi", "user_full_name": "Kofi Mensah", "user_email_id": kofiAddr},
		{"uid": "_:dara", "dgraph.type": "User", "user_uuid": dara.String(), "user_name": "Dara", "user_full_name": "Dara Okafor", "user_email_id": daraAddr, "user_deleted_at": "2026-11-01T09:00:00Z"},
		{"uid": "_:me", "dgraph.type": "User", "user_uuid": me.String(), "user_name": "Me", "user_email_id": "me@example.test", "user_deleted_at": "0001-01-01T00:00:00Z"},
	})
	if _, err := userDomain.BackfillSearchNames(ctx); err != nil {
		t.Fatal(err)
	}

	routes := shareBoxRoutes(ctx, me, uids["me"])
	// Terms are named, never printed: a test log holds no address.
	for route, search := range routes {
		find := func(label, term string) map[string]string {
			t.Helper()
			got, err := search(term)
			if err != nil {
				t.Fatalf("%s, %s: %v", route, label, err)
			}
			return got
		}
		for _, c := range []struct {
			label, term, handle string
			id                  uuid.UUID
		}{
			{"Ivy's address in mixed case", "Ivy.Chen@Example.TEST", "ivy.c", ivy},
			{"Kofi's address in mixed case", "QA.Lead@North.Example.Test", "kofi.m", kofi},
			{"Kofi's address as stored", kofiAddr, "kofi.m", kofi},
		} {
			got := find(c.label, c.term)
			if h, ok := got[c.id.String()]; !ok {
				t.Errorf("%s: %s found nobody by it (%d found)", route, c.label, len(got))
			} else if h != c.handle {
				t.Errorf("%s: %s found them with handle %q, want %q", route, c.label, h, c.handle)
			}
		}
		for _, c := range []struct{ label, term string }{
			{"Kofi's local part alone", "qa.lead"},
			{"Kofi's address minus its last character", kofiAddr[:len(kofiAddr)-1]},
			{"Kofi's local part and @", "qa.lead@"},
		} {
			if _, ok := find(c.label, c.term)[kofi.String()]; ok {
				t.Errorf("%s: %s found Kofi: only the whole address finds by address", route, c.label)
			}
		}
		if _, ok := find("Dara's address", "Dara.Okafor@Example.Test")[dara.String()]; ok {
			t.Errorf("%s: a deactivated member was found by their address", route)
		}
		// Names and handles still find as before.
		if _, ok := find("Kofi's full name", "Kofi Mensah")[kofi.String()]; !ok {
			t.Errorf("%s: Kofi's full name no longer finds him", route)
		}
	}
}

// handlesOf is who a people search found: their uuid to their handle.
func handlesOf(users []*dgraphStruct.DgraphUser) map[string]string {
	out := make(map[string]string, len(users))
	for _, u := range users {
		out[u.Uuid] = u.Handle
	}
	return out
}

// shareBoxRoutes is each people-search route's entry as its controller calls
// it for me (meUID my node), as who it found: their uuid to their handle (the
// same fields as a search by name).
func shareBoxRoutes(ctx context.Context, me uuid.UUID, meUID string) map[string]func(term string) (map[string]string, error) {
	return map[string]func(term string) (map[string]string, error){
		"board": func(term string) (map[string]string, error) {
			users, err := boardBusiness.SearchUsersForBoard(ctx, me.String(), "me@example.test", term)
			return handlesOf(users), err
		},
		"doc": func(term string) (map[string]string, error) {
			users, err := docBusiness.SearchUsersForDoc(ctx, me.String(), "me@example.test", term)
			return handlesOf(users), err
		},
		"people picker": func(term string) (map[string]string, error) {
			list, err := userBusiness.GetChannelsAndUsers(ctx, meUID, me.String(), "me@example.test", term)
			out := map[string]string{}
			for _, r := range list {
				if r.Type == "user" {
					out[r.UserUuid] = r.UserHandle
				}
			}
			return out, err
		},
	}
}

// V-1471: a deactivated member is found by nothing in a people search: not by
// display name, full name, @handle or address, through any route. Deactivated
// as the product does it, by userBusiness.DeactivateUser (Postgres deleted_at
// through UpdateDeletedTimeByUUID, then the graph's user_deleted_at), on the
// stores TestDeactivationFailsClosed uses (liveSessionStores, recordLiveOps).
// An active member is found by each, whether their node carries the zero
// deletion time or none.
func TestADeactivatedMemberIsFoundByNothing(t *testing.T) {
	env, dg := liveSessionStores(t)
	recordLiveOps(t)
	ctx := context.Background()

	ivy, kofi, dara, me := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	const (
		ivyAddr  = "ivy.chen@example.test"
		kofiAddr = "qa.lead@north.example.test"
		daraAddr = "dara.okafor@example.test"
	)
	for _, p := range []struct {
		id              uuid.UUID
		email, username string
	}{
		{ivy, ivyAddr, "ivy.c"},
		{kofi, kofiAddr, "kofi.m"},
		{dara, daraAddr, "dara.o"},
		{me, "me@example.test", "me"},
	} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, created_at, updated_at)
			VALUES ($1, $2, $3, NOW(), NOW())`, p.id, p.email, p.username); err != nil {
			t.Fatal(err)
		}
	}
	const live = "0001-01-01T00:00:00Z"
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:ivy", "dgraph.type": "User", "user_uuid": ivy.String(), "user_name": "Ivy", "user_full_name": "Ivy Chen", "user_email_id": ivyAddr, "user_deleted_at": live},
		{"uid": "_:kofi", "dgraph.type": "User", "user_uuid": kofi.String(), "user_name": "Kofi", "user_full_name": "Kofi Mensah", "user_email_id": kofiAddr},
		{"uid": "_:dara", "dgraph.type": "User", "user_uuid": dara.String(), "user_name": "Dara", "user_full_name": "Dara Okafor", "user_email_id": daraAddr, "user_deleted_at": live},
		{"uid": "_:me", "dgraph.type": "User", "user_uuid": me.String(), "user_name": "Me", "user_email_id": "me@example.test", "user_deleted_at": live},
	})
	if _, err := userDomain.BackfillSearchNames(ctx); err != nil {
		t.Fatal(err)
	}
	if err := userBusiness.DeactivateUser(ctx, dara); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	// Each way to find a person, named (a test log holds no address).
	ways := func(name, fullName, handle, addr string) [][2]string {
		return [][2]string{{"display name", name}, {"full name", fullName}, {"@handle", "@" + handle}, {"address", strings.ToUpper(addr[:1]) + addr[1:]}}
	}
	for route, search := range shareBoxRoutes(ctx, me, uids["me"]) {
		for _, m := range []struct {
			who   string
			id    uuid.UUID
			ways  [][2]string
			found bool
		}{
			{"an active member with a zero deletion time", ivy, ways("Ivy", "Ivy Chen", "ivy.c", ivyAddr), true},
			{"an active member with no deletion time", kofi, ways("Kofi", "Kofi Mensah", "kofi.m", kofiAddr), true},
			{"a deactivated member", dara, ways("Dara", "Dara Okafor", "dara.o", daraAddr), false},
		} {
			for _, w := range m.ways {
				got, err := search(w[1])
				if err != nil {
					t.Fatalf("%s, %s's %s: %v", route, m.who, w[0], err)
				}
				if _, ok := got[m.id.String()]; ok != m.found {
					t.Errorf("%s: %s by their %s: found %v, want %v", route, m.who, w[0], ok, m.found)
				}
			}
		}
	}
}
