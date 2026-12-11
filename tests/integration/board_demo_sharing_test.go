//go:build integration
// +build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	demoGuard "github.com/akashc777/OneCamp/business/DemoGuard"
	boardController "github.com/akashc777/OneCamp/controllers/Board"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	"github.com/akashc777/OneCamp/tests/integration"
)

// demoSharingWords is the demo's refusal of a change to who can open one of
// its own docs or boards.
const demoSharingWords = "Everyone who opens the demo shares this, so who can open it can't be changed here. " +
	"Anything you make yourself, you can share."

// The demo keeps who can open its own boards from its shared visitor, as it
// keeps its docs': sharing one and changing its general access are refused in
// the docs' words, and nothing is written. A board the visitor made after the
// seeding is theirs to share, and off the demo the same change is made as before.
func TestDemoKeepsItsBoardsSharingFromTheVisitor(t *testing.T) {
	t.Setenv("JWT_SECRET", "board-demo-sharing-secret")
	t.Setenv("ALLOWED_USERS", "")
	t.Setenv("DEMO_MODE", "true")
	t.Setenv("DEMO_USER_EMAIL", "visitor@demo.example")
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the project pool at the test database: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	seeded := time.Now().Add(-time.Hour).UTC()
	if err := demoGuard.MarkSeeded(seeded); err != nil {
		t.Fatalf("record the seeding: %v", err)
	}

	visitor, member := uuid.New(), uuid.New()
	for _, p := range []struct {
		id    uuid.UUID
		email string
	}{{visitor, "visitor@demo.example"}, {member, "member@demo.example"}} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, p.id, p.email, p.id.String()[:8], p.id.String()[:8]); err != nil {
			t.Fatalf("seed %s: %v", p.email, err)
		}
	}
	people := dg.Mutate(t, []map[string]any{
		{"uid": "_:visitor", "dgraph.type": "User", "user_uuid": visitor.String(), "user_name": "visitor"},
		{"uid": "_:member", "dgraph.type": "User", "user_uuid": member.String(), "user_name": "member"},
	})
	newBoard := func(t *testing.T, created time.Time) (id, uid string) {
		t.Helper()
		id = uuid.NewString()
		return id, dg.Mutate(t, map[string]any{"uid": "_:b", "dgraph.type": "Board", "board_uuid": id, "board_title": "Launch plan",
			"board_private": true, "board_deleted_at": "0001-01-01T00:00:00Z", "board_created_at": created.Format(time.RFC3339),
			"board_created_by": map[string]any{"uid": people["visitor"]}})["b"]
	}
	private := func(t *testing.T, uid string) bool {
		t.Helper()
		var got struct {
			N []struct {
				Private bool `json:"board_private"`
			} `json:"n"`
		}
		if err := json.Unmarshal(dg.Query(t, fmt.Sprintf(`{ n(func: uid(%s)) { board_private } }`, uid)), &got); err != nil || len(got.N) != 1 {
			t.Fatalf("read the board: %v", err)
		}
		return got.N[0].Private
	}

	r := chi.NewRouter()
	r.Use(customMiddleware.VerifyAuth)
	r.Post("/board/updateBoardPermissions", boardController.UpdateBoardPermissions)
	r.Post("/board/updateBoard", boardController.UpdateBoard)
	call := func(t *testing.T, path string, body map[string]any) (int, string, string) {
		t.Helper()
		token, err := helpers.SignSessionToken(visitor.String(), helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var answer struct {
			Code string `json:"code"`
			Msg  string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer.Code, answer.Msg
	}

	t.Run("one of the demo's boards keeps its sharing", func(t *testing.T) {
		board, uid := newBoard(t, seeded.Add(-10*time.Minute))
		if code, kind, msg := call(t, "/board/updateBoardPermissions", map[string]any{"board_uuid": board, "add_editors": []string{member.String()}}); code != http.StatusForbidden || kind != "demo" || msg != demoSharingWords {
			t.Errorf("sharing it answered %d %q %q, want 403 demo in the docs' words", code, kind, msg)
		}
		if n := countOf(t, dg, uid, "board_editing_users"); n != 0 {
			t.Errorf("the refused share wrote %d editors", n)
		}
		for _, field := range []string{"board_private", "board_editors_share"} {
			if code, kind, msg := call(t, "/board/updateBoard", map[string]any{"board_uuid": board, field: false}); code != http.StatusForbidden || kind != "demo" || msg != demoSharingWords {
				t.Errorf("changing %s answered %d %q %q, want 403 demo in the docs' words", field, code, kind, msg)
			}
		}
		if !private(t, uid) {
			t.Error("the refused change opened the board to everyone")
		}
		if code, _, msg := call(t, "/board/updateBoard", map[string]any{"board_uuid": board, "board_title": "Renamed"}); code != http.StatusOK {
			t.Errorf("renaming it answered %d %q, want 200: only its sharing is kept", code, msg)
		}
	})

	t.Run("a board the visitor made after the seeding is theirs to share", func(t *testing.T) {
		board, uid := newBoard(t, seeded.Add(30*time.Minute))
		if code, _, msg := call(t, "/board/updateBoardPermissions", map[string]any{"board_uuid": board, "add_editors": []string{member.String()}}); code != http.StatusOK {
			t.Fatalf("answered %d %q, want 200", code, msg)
		}
		if got := holders(t, dg, uid, "board_editing_users"); len(got) != 1 || got[0] != member.String() {
			t.Errorf("the board's editors are %v, want the member alone", got)
		}
	})

	t.Run("off the demo, the same person shares it as before", func(t *testing.T) {
		t.Setenv("DEMO_MODE", "")
		board, uid := newBoard(t, seeded.Add(-10*time.Minute))
		if code, _, msg := call(t, "/board/updateBoardPermissions", map[string]any{"board_uuid": board, "add_editors": []string{member.String()}}); code != http.StatusOK {
			t.Fatalf("sharing answered %d %q, want 200", code, msg)
		}
		if got := holders(t, dg, uid, "board_editing_users"); len(got) != 1 || got[0] != member.String() {
			t.Errorf("the board's editors are %v, want the member alone", got)
		}
		if code, _, msg := call(t, "/board/updateBoard", map[string]any{"board_uuid": board, "board_private": false}); code != http.StatusOK || private(t, uid) {
			t.Errorf("opening it answered %d %q, want 200 and the board open", code, msg)
		}
	})
}
