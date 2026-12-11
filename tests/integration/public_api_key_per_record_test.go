//go:build integration
// +build integration

package integration_test

// An Idempotency-Key's kept answer is the record it was kept for (V-1584),
// against real Postgres and Redis through the public API's own chain: a
// caller that reuses one key for a sync run sends the same change to two rows
// of a table. The second row's change runs and is stored; it is never
// answered with the first row's kept answer while the row stays as it was.
// The first row's retry is still answered from its first answer.
//
// Run: go test -tags=integration ./tests/integration/ -run TestAKeyReusedOnAnotherRowChangesThatRow -v

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
	_ "github.com/akashc777/OneCamp/controllers/V1" // registers the tables' routes
	"github.com/akashc777/OneCamp/helpers"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestAKeyReusedOnAnotherRowChangesThatRow(t *testing.T) {
	w := newTableWorld(t, "amara")
	integration.SetupRedis(t)
	deals := w.table("amara", "Deals")
	stage := w.field("amara", deals, "Stage", dataTableModel.FieldText, nil)
	row := func() uuid.UUID {
		t.Helper()
		r, err := dataTableBusiness.CreateRow(w.ctx, deals.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{stage: "Lead"}}, w.people["amara"])
		if err != nil {
			t.Fatalf("make a row: %v", err)
		}
		return r.Id
	}
	acme, globex := row(), row()

	// Amara's token, as the token check leaves it on the context.
	amara := w.people["amara"].UserID
	token := uuid.NewString()
	api := chi.NewRouter()
	api.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), helpers.ApiTokenIDContextKey, token)
			ctx = context.WithValue(ctx, helpers.ApiScopesContextKey, []string{apiTokenBusiness.ScopeTablesRead, apiTokenBusiness.ScopeTablesWrite})
			ctx = context.WithValue(ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: userModels.User{Id: amara, EmailID: amara.String() + "@example.test"}})
			next.ServeHTTP(rw, req.WithContext(ctx))
		})
	})
	v1api.Mount(api, v1api.Middleware{RequireScope: customMiddleware.RequireScope})
	won, _ := json.Marshal(map[string]any{"values": map[string]any{stage: "Won"}})
	send := func(r uuid.UUID) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/tables/"+deals.Id.String()+"/rows/"+r.String(), strings.NewReader(string(won)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "sync-run-1")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		return rec
	}

	if first := send(acme); first.Code != http.StatusOK || w.stored(deals, acme)[stage] != "Won" {
		t.Fatalf("the first row's change answered %d %s, its Stage %v", first.Code, strings.TrimSpace(first.Body.String()), w.stored(deals, acme)[stage])
	}
	second := send(globex)
	replayed := second.Header().Get("Idempotent-Replayed") == "true"
	if got := w.stored(deals, globex)[stage]; replayed || (second.Code < 400 && got != "Won") {
		t.Errorf("a change to row B under a key first used for row A was answered %d (replayed=%q) and row B's Stage is %v: want B's own change run and stored, or the key refused as reused",
			second.Code, second.Header().Get("Idempotent-Replayed"), got)
	}
	if again := send(acme); again.Code != http.StatusOK || again.Header().Get("Idempotent-Replayed") != "true" {
		t.Errorf("the first row's retry answered %d (replayed=%q): want its first answer", again.Code, again.Header().Get("Idempotent-Replayed"))
	}
}
