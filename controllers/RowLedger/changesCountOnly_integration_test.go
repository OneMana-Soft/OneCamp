//go:build integration

package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	business "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// The header's count on each open (claude-sheets-02, CR846 FIX 4): GET
// /tables/{id}/changes?count_only=1 answers the first page's count and seen
// point with no changes, as the first page counts them; without it the first
// page lists them too.
func TestChangesCountOnlyAnswersTheCountAlone(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	owner := uuid.New()
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
		INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'counted@example.test', 'counted', 'Counted', NOW(), NOW())`, owner); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	actor := business.Actor{UserID: owner, IsAdmin: true}
	table, err := business.CreateTable(ctx, business.TableInput{Name: "Vendors", Visibility: "workspace"}, actor)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	f, err := business.CreateField(ctx, table.Id, business.FieldInput{Name: "Status", Type: model.FieldText}, actor)
	if err != nil {
		t.Fatalf("create field: %v", err)
	}
	row, err := business.CreateRow(ctx, table.Id, business.RowInput{Values: map[string]interface{}{f.Id.String(): "Open"}}, actor)
	if err != nil {
		t.Fatalf("create row: %v", err)
	}
	ai := actor
	ai.Kind = rowLedger.ActorAI
	if _, err := business.PatchRow(ctx, table.Id, row.Id, map[string]interface{}{f.Id.String(): "Paid"}, ai); err != nil {
		t.Fatalf("the AI's edit: %v", err)
	}

	read := func(query string) (int, business.Unseen) {
		req := httptest.NewRequest(http.MethodGet, "/tables/"+table.Id.String()+"/changes"+query, nil)
		rc := chi.NewRouteContext()
		rc.URLParams.Add("id", table.Id.String())
		reqCtx := context.WithValue(req.Context(), chi.RouteCtxKey, rc)
		reqCtx = context.WithValue(reqCtx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: userModels.User{Id: owner, IsAdmin: true}})
		w := httptest.NewRecorder()
		ChangesUnseen(w, req.WithContext(reqCtx))
		var out struct {
			Data business.Unseen `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET changes%s answered %d %q: %v", query, w.Code, w.Body.String(), err)
		}
		return w.Code, out.Data
	}
	code, counted := read("?count_only=1")
	if code != http.StatusOK || counted.Count == nil || *counted.Count != 1 || len(counted.Items) != 0 || counted.Since == nil || counted.More {
		t.Errorf("count_only=1 answered %d %+v, want 200, count 1, a seen point, no changes", code, counted)
	}
	code, page := read("")
	if code != http.StatusOK || page.Count == nil || *page.Count != 1 || len(page.Items) != 1 {
		t.Errorf("the first page answered %d %+v, want 200, count 1 and the AI's change", code, page)
	}
}
