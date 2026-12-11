//go:build integration
// +build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
)

// V-1312. An admin switches a member off on the admin route while the
// member's account row is in the cache every authenticated request reads
// (GetActiveUserWithAdminFlagByUserUUID, kept an hour): the member's very
// next request is refused, on the route's own auth (VerifyAuth, then the
// admin check) and its own controller.
func TestAdminDeactivateRouteRefusesTheirNextRequest(t *testing.T) {
	t.Setenv("JWT_SECRET", "admin-deactivate-route-integration-secret")
	env := SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	SetupRedis(t)
	StubMqttClient(t)
	dg := SetupDgraph(t)

	admin, member := seedPerson(t, env, true), seedPerson(t, env, false)
	adminID, memberID := admin.UserPostgresInfo.Id.String(), member.UserPostgresInfo.Id.String()
	dg.Mutate(t, []map[string]any{
		{"uid": "_:admin", "dgraph.type": "User", "user_uuid": adminID, "user_name": "ada", "user_full_name": "Ada"},
		{"uid": "_:member", "dgraph.type": "User", "user_uuid": memberID, "user_name": "max", "user_full_name": "Max"},
	})

	send := func(h http.Handler, as, method, path, body string) int {
		t.Helper()
		token, err := helpers.SignSessionToken(as, helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	deactivateRoute := customMiddleware.VerifyAuth(customMiddleware.VerifyAdminAuthOnlyPostgres(http.HandlerFunc(userController.DeactivateUser)))
	membersRoute := customMiddleware.VerifyAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))

	if code := send(membersRoute, memberID, http.MethodGet, "/user/me", ""); code != http.StatusOK {
		t.Fatalf("the member's request before: HTTP %d, want 200", code)
	}
	var cached userModels.User
	if found, _ := redisStore.GetJSON(ctx, registry.UserProfile, []string{memberID}, &cached); !found || cached.Id.String() != memberID {
		t.Fatal("the member's request did not leave their account row in the cache, so nothing below tests the cache")
	}

	if code := send(deactivateRoute, adminID, http.MethodPost, "/admin/deactivateUser", `{"user_uuid":"`+memberID+`"}`); code != http.StatusOK {
		t.Fatalf("the admin's deactivate: HTTP %d, want 200", code)
	}
	if code := send(membersRoute, memberID, http.MethodGet, "/user/me", ""); code != http.StatusUnauthorized {
		t.Fatalf("the member's request right after the deactivation: HTTP %d, want 401", code)
	}
}
