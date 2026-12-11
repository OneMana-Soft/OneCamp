//go:build integration

package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	baseBusiness "github.com/akashc777/OneCamp/business/Base"
	business "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// A restore of a table whose base was deleted since, naming no base, is
// answered 409 code base_deleted in the words the trash shows the person,
// byte for byte (AT17-7; the web's TablesTrash asks where on that code and
// shows the words). The words are the answer's, never the error value's
// (staticcheck ST1005), so this holds the answer itself, the one it was.
func TestARestoreIntoADeletedBaseAnswersInTheWordsTheTrashShows(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	owner := uuid.New()
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
		INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, $2, $3, 'Owner', NOW(), NOW())`, owner, "owner-"+owner.String()[:8]+"@example.test", "owner"+owner.String()[:8]); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	actor := business.Actor{UserID: owner}
	b, err := baseBusiness.Create(ctx, baseBusiness.Input{Name: "Scratch"}, actor)
	if err != nil {
		t.Fatalf("create base: %v", err)
	}
	draft, err := business.CreateTable(ctx, business.TableInput{Name: "Draft", Visibility: "workspace", BaseID: b.Id}, actor)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	if err := business.DeleteTable(ctx, draft.Id, actor); err != nil {
		t.Fatalf("delete table: %v", err)
	}
	if err := baseBusiness.Delete(ctx, b.Id, actor); err != nil {
		t.Fatalf("delete base: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/tables/"+draft.Id.String()+"/restore", strings.NewReader(`{}`))
	rc := chi.NewRouteContext()
	rc.URLParams.Add("id", draft.Id.String())
	reqCtx := context.WithValue(req.Context(), chi.RouteCtxKey, rc)
	reqCtx = context.WithValue(reqCtx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: userModels.User{Id: owner}})
	w := httptest.NewRecorder()
	RestoreTable(w, req.WithContext(reqCtx))

	const want = `{"code":"base_deleted","msg":"Its base was deleted. Pick a base to restore it into."}`
	if w.Code != http.StatusConflict || w.Body.String() != want || w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("a restore into a deleted base: %d %q %s; want 409 %s", w.Code, w.Header().Get("Content-Type"), w.Body.String(), want)
	}
}
