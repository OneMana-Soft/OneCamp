//go:build integration
// +build integration

package integration_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	scimBusiness "github.com/akashc777/OneCamp/business/Scim"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
)

// V-1312: switching someone off fails closed. Deactivation writes Postgres,
// then the graph. When the graph write fails after the Postgres write has
// landed, the caller still hears the failure, but the person is off where
// Postgres decides: their account row, cached an hour for every
// authenticated request, is forgotten, so the next read says inactive, and
// their open docs and boards are closed. Switching back on mirrors it. A
// retry converges both stores, through the admin route's re-click or a
// directory's SCIM re-send, which finds Postgres already as it asks and
// still makes the graph agree (Principal.Assess, which stops a departed
// person's agents, reads the graph).
func TestDeactivationFailsClosed(t *testing.T) {
	env, dg := liveSessionStores(t)
	live := recordLiveOps(t)
	ctx := context.Background()
	people := livePeople(t, env, "rhea", "omar", "lena")
	for name, id := range people {
		dg.Mutate(t, []map[string]any{{"uid": "_:p", "dgraph.type": "User", "user_uuid": id.String(), "user_name": name, "user_deleted_at": "0001-01-01T00:00:00Z"}})
	}
	rhea, omar, lena := people["rhea"], people["omar"], people["lena"]

	// active is the account read every authenticated request makes, through
	// its cache: a call warms the cache for the next.
	active := func(id uuid.UUID) bool {
		u, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, id)
		return err == nil && u != nil && u.Id == id
	}
	// activeTwice reads it twice: the first read caches a row that missed, so
	// the second is what the next request is served from.
	activeTwice := func(id uuid.UUID) (first, cached bool) {
		return active(id), active(id)
	}
	inGraph := func(t *testing.T, id uuid.UUID) (deactivated, agentsAllowed bool) {
		t.Helper()
		u, err := userDomain.GetDgraphRecipientByUUID(ctx, id.String())
		if err != nil {
			t.Fatalf("read %s's graph node: %v", id, err)
		}
		return helpers.IsSoftDeleted(u.DeletedAt), principalBusiness.Assess(u).Allowed
	}

	t.Run("deactivate: the graph write fails, the next request is refused and live access ends", func(t *testing.T) {
		if first, cached := activeTwice(rhea); !first || !cached {
			t.Fatal("before: Rhea is not active, so nothing below tests the cache")
		}
		dg.Break(t)
		if err := userBusiness.DeactivateUser(ctx, rhea); err == nil {
			t.Fatal("DeactivateUser answered no error with the graph unreachable: the caller can't know to retry")
		}
		if active(rhea) {
			t.Fatal("after a deactivation whose graph write failed, Rhea's next request is served from her cached active row")
		}
		if !live.closedEverywhere(rhea.String()) {
			t.Fatal("a deactivation whose graph write failed left Rhea's live doc and board sockets open")
		}
	})
	t.Run("deactivate: the retry converges", func(t *testing.T) {
		if err := userBusiness.DeactivateUser(ctx, rhea); err != nil {
			t.Fatalf("the retry: %v", err)
		}
		if deactivated, agents := inGraph(t, rhea); !deactivated || agents {
			t.Fatalf("after the retry the graph says deactivated=%v, agents allowed=%v", deactivated, agents)
		}
		if active(rhea) {
			t.Fatal("after the retry Rhea is active")
		}
	})
	t.Run("deactivate someone already deactivated", func(t *testing.T) {
		if err := userBusiness.DeactivateUser(ctx, rhea); err != nil {
			t.Fatalf("again: %v", err)
		}
		if deactivated, _ := inGraph(t, rhea); !deactivated || active(rhea) {
			t.Fatal("deactivating Rhea again brought her back")
		}
	})
	t.Run("activate: the graph write fails, the next request is let in at once", func(t *testing.T) {
		if first, cached := activeTwice(rhea); first || cached {
			t.Fatal("before: Rhea is active")
		}
		dg.Break(t)
		if err := userBusiness.ActivateUser(ctx, rhea); err == nil {
			t.Fatal("ActivateUser answered no error with the graph unreachable")
		}
		if !active(rhea) {
			t.Fatal("after an activation whose graph write failed, Rhea is still locked out by her cached inactive row")
		}
	})
	t.Run("activate: the retry converges", func(t *testing.T) {
		if err := userBusiness.ActivateUser(ctx, rhea); err != nil {
			t.Fatalf("the retry: %v", err)
		}
		if deactivated, agents := inGraph(t, rhea); deactivated || !agents || !active(rhea) {
			t.Fatalf("after the retry the graph says deactivated=%v, agents allowed=%v; active=%v", deactivated, agents, active(rhea))
		}
	})
	t.Run("the cache cold at deactivation", func(t *testing.T) {
		if err := userBusiness.DeactivateUser(ctx, omar); err != nil {
			t.Fatal(err)
		}
		if active(omar) {
			t.Fatal("Omar, deactivated with nothing cached, is active")
		}
	})

	// The directory hears a failure and sends the same state again; Postgres
	// already says it, so the change is not made again, but the graph is.
	resend := func(t *testing.T, what string, send func() error, wantDeactivated bool) {
		t.Helper()
		if err := send(); err != nil {
			t.Fatalf("%s, re-sent: %v", what, err)
		}
		if deactivated, agents := inGraph(t, lena); deactivated != wantDeactivated || agents == wantDeactivated {
			t.Fatalf("%s, re-sent: the graph says deactivated=%v, agents allowed=%v", what, deactivated, agents)
		}
	}
	patch := func(active bool) func() error {
		return func() error {
			_, err := scimBusiness.SetActive(ctx, lena.String(), active, "https://example.test/scim/v2")
			return err
		}
	}
	t.Run("SCIM active=false: the graph write fails", func(t *testing.T) {
		if first, cached := activeTwice(lena); !first || !cached {
			t.Fatal("before: Lena is not active")
		}
		dg.Break(t)
		if err := patch(false)(); err == nil {
			t.Fatal("SCIM deactivate answered success with the graph unreachable")
		}
		if active(lena) {
			t.Fatal("after a SCIM deactivate whose graph write failed, Lena's next request is served")
		}
	})
	t.Run("SCIM active=false re-sent converges", func(t *testing.T) { resend(t, "active=false", patch(false), true) })
	t.Run("SCIM active=true: the graph write fails", func(t *testing.T) {
		dg.Break(t)
		if err := patch(true)(); err == nil {
			t.Fatal("SCIM activate answered success with the graph unreachable")
		}
	})
	t.Run("SCIM active=true re-sent converges", func(t *testing.T) { resend(t, "active=true", patch(true), false) })
	t.Run("SCIM DELETE: the graph write fails", func(t *testing.T) {
		dg.Break(t)
		if err := scimBusiness.DeleteUser(ctx, lena.String()); err == nil {
			t.Fatal("SCIM DELETE answered success with the graph unreachable")
		}
		if active(lena) {
			t.Fatal("after a SCIM DELETE whose graph write failed, Lena's next request is served")
		}
	})
	t.Run("SCIM DELETE re-sent converges", func(t *testing.T) {
		resend(t, "DELETE", func() error { return scimBusiness.DeleteUser(ctx, lena.String()) }, true)
	})
}
