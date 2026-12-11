//go:build integration
// +build integration

// Action items from a board's themes (claude-boards-02): POST /ai/extract-tasks with source_type "board" drafts only
// for the board's editors and owner, by the rule Cluster's gate applies (CanEdit). No integration test fakes an AI
// provider, so an editor's draft runs with AI off and gets the hidden surface (enabled false): proof it passed the
// gate. Viewers, commenters, an outsider and a board that isn't there are refused in the same words, and nothing is
// written anywhere.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestBoardDrafts' -v
package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	aiController "github.com/akashc777/OneCamp/controllers/AI"
	boardController "github.com/akashc777/OneCamp/controllers/Board"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestBoardDraftsLetOnlyEditorsDraft(t *testing.T) {
	t.Setenv("JWT_SECRET", "board-ai-tasks-secret")
	t.Setenv("ALLOWED_USERS", "")
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the project pool at the test database: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	owner, ed, vi, cm, out := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	var nodes []map[string]any
	for name, id := range map[string]uuid.UUID{"owner": owner, "ed": ed, "vi": vi, "cm": cm, "out": out} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"@drafts.test", name+"-drafts", name); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		nodes = append(nodes, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": name})
	}
	people := dg.Mutate(t, nodes)
	board := uuid.NewString()
	dg.Mutate(t, map[string]any{"uid": "_:b", "dgraph.type": "Board", "board_uuid": board, "board_title": "Retro",
		"board_private": true, "board_deleted_at": "0001-01-01T00:00:00Z", "board_created_by": map[string]any{"uid": people["owner"]}})

	r := chi.NewRouter()
	r.Use(customMiddleware.VerifyAuth)
	r.Post("/board/updateBoardPermissions", boardController.UpdateBoardPermissions)
	r.Post("/ai/extract-tasks", aiController.ExtractTasks)
	call := func(as uuid.UUID, path string, raw []byte) (int, string) {
		t.Helper()
		token, err := helpers.SignSessionToken(as.String(), helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	draft := func(b string) []byte {
		raw, _ := json.Marshal(map[string]any{"source_type": "board", "source_id": b,
			"text": "## Onboarding\n- Signup copy confuses people: Priya to rewrite it by Friday\n- The welcome email lands in spam"})
		return raw
	}
	for _, s := range []map[string]any{{"add_editors": []string{ed.String()}}, {"add_viewers": []string{vi.String()}}, {"add_commenters": []string{cm.String()}}} {
		s["board_uuid"] = board
		raw, _ := json.Marshal(s)
		if code, msg := call(owner, "/board/updateBoardPermissions", raw); code != http.StatusOK {
			t.Fatalf("share %v: %d %s", s, code, msg)
		}
	}

	t.Run("the owner and an editor pass the gate and meet AI off", func(t *testing.T) {
		for name, who := range map[string]uuid.UUID{"owner": owner, "editor": ed} {
			code, raw := call(who, "/ai/extract-tasks", draft(board))
			var got struct {
				Data struct {
					Enabled bool              `json:"enabled"`
					Tasks   []json.RawMessage `json:"tasks"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(raw), &got); code != http.StatusOK || err != nil || got.Data.Enabled || got.Data.Tasks == nil || len(got.Data.Tasks) != 0 {
				t.Errorf("%s: %d %s, want 200 with the hidden surface (AI off)", name, code, raw)
			}
		}
	})
	t.Run("viewers, commenters, an outsider and a board that isn't there are refused in the same words", func(t *testing.T) {
		const refused = "Only people who can edit this board can draft tasks from it."
		for name, c := range map[string]struct {
			who   uuid.UUID
			board string
		}{"viewer": {vi, board}, "commenter": {cm, board}, "outsider": {out, board}, "a board that isn't there": {ed, uuid.NewString()},
			"an id that is no board's": {ed, "not-a-board"}} {
			code, raw := call(c.who, "/ai/extract-tasks", draft(c.board))
			var got struct {
				Msg  string          `json:"msg"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(raw), &got); code != http.StatusBadRequest || err != nil || got.Msg != refused || got.Data != nil {
				t.Errorf("%s: %d %s, want 400 %q", name, code, raw, refused)
			}
		}
	})
}
