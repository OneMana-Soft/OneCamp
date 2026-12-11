//go:build integration
// +build integration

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

	boardController "github.com/akashc777/OneCamp/controllers/Board"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Board share guard: each case is refused in the same words, through every
// role, and the board's sharing stays as it was; a member is still shared with.
func TestBoardShareGuard(t *testing.T) {
	t.Setenv("JWT_SECRET", "board-share-guard-secret")
	t.Setenv("ALLOWED_USERS", "")
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the project pool at the test database: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	owner, member, a, b, c := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, p := range []struct {
		id                 uuid.UUID
		name               string
		gone, outside, bot bool
	}{{owner, "owner", false, false, false}, {member, "member", false, false, false},
		{a, "a", true, false, false}, {b, "b", false, true, false}, {c, "c", false, true, true}} {
		var deletedAt *time.Time
		if p.gone {
			now := time.Now()
			deletedAt = &now
		}
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, is_external, is_bot, deleted_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NOW(), NOW())`, p.id, p.name+"@example.com", p.name, p.name, p.outside, p.bot, deletedAt); err != nil {
			t.Fatalf("seed %s: %v", p.name, err)
		}
	}
	gone := time.Now().UTC().Format(time.RFC3339)
	people := dg.Mutate(t, []map[string]any{
		{"uid": "_:owner", "dgraph.type": "User", "user_uuid": owner.String(), "user_name": "owner"},
		{"uid": "_:member", "dgraph.type": "User", "user_uuid": member.String(), "user_name": "member"},
		{"uid": "_:a", "dgraph.type": "User", "user_uuid": a.String(), "user_name": "a", "user_deleted_at": gone},
		{"uid": "_:b", "dgraph.type": "User", "user_uuid": b.String(), "user_name": "b", "is_external": true},
		{"uid": "_:c", "dgraph.type": "User", "user_uuid": c.String(), "user_name": "c", "is_external": true, "is_bot": true},
	})
	newBoard := func(t *testing.T) (id, uid string) {
		t.Helper()
		id = uuid.NewString()
		return id, dg.Mutate(t, map[string]any{"uid": "_:b", "dgraph.type": "Board", "board_uuid": id, "board_title": "Launch plan",
			"board_private": true, "board_deleted_at": "0001-01-01T00:00:00Z", "board_created_by": map[string]any{"uid": people["owner"]}})["b"]
	}

	r := chi.NewRouter()
	r.Use(customMiddleware.VerifyAuth)
	r.Post("/board/updateBoardPermissions", boardController.UpdateBoardPermissions)
	share := func(t *testing.T, board string, body map[string]any) (int, string) {
		t.Helper()
		token, err := helpers.SignSessionToken(owner.String(), helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		body["board_uuid"] = board
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/board/updateBoardPermissions", bytes.NewReader(raw))
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var answer struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code, answer.Msg
	}
	roles := map[string]string{"add_editors": "board_editing_users", "add_viewers": "board_reading_users",
		"add_commenters": "board_commenting_users", "add_co_owners": "board_owning_users"}

	words := map[string]string{}
	for _, k := range []struct{ name, id string }{{"d", uuid.NewString()}, {"a", a.String()}, {"b", b.String()}, {"c", c.String()}} {
		t.Run("case "+k.name, func(t *testing.T) {
			board, uid := newBoard(t)
			for field := range roles {
				code, msg := share(t, board, map[string]any{field: []string{k.id}})
				if code != http.StatusForbidden || msg == "" {
					t.Errorf("case %s %s: ACCEPTED, answered %d %q, want 403", k.name, field, code, msg)
				}
				if prev, ok := words[k.name]; ok && prev != msg {
					t.Errorf("case %s %s: answered %q, then %q", k.name, field, prev, msg)
				}
				words[k.name] = msg
				for _, pred := range roles {
					if n := countOf(t, dg, uid, pred); n != 0 {
						t.Errorf("case %s %s: ACCEPTED, %d written to %s", k.name, field, n, pred)
					}
				}
			}
			if k.name != "d" && words[k.name] != words["d"] {
				t.Errorf("case %s: answered %q, want the same words as case d (%q)", k.name, words[k.name], words["d"])
			}
		})
	}

	// A list is taken whole or not at all: one outsider beside a member, in
	// either order, is refused in case d's words, and the member isn't
	// written either.
	t.Run("a list with one outsider is refused whole", func(t *testing.T) {
		for field := range roles {
			for _, list := range []struct {
				name string
				ids  []string
			}{{"member, a", []string{member.String(), a.String()}}, {"a, member", []string{a.String(), member.String()}}} {
				board, uid := newBoard(t)
				code, msg := share(t, board, map[string]any{field: list.ids})
				if code != http.StatusForbidden {
					t.Errorf("[%s] %s: ACCEPTED, answered %d %q, want 403", list.name, field, code, msg)
				} else if msg == "" || msg != words["d"] {
					t.Errorf("[%s] %s: answered %q, want the same words as case d (%q)", list.name, field, msg, words["d"])
				}
				for _, pred := range roles {
					if n := countOf(t, dg, uid, pred); n != 0 {
						t.Errorf("[%s] %s: ACCEPTED, %d written to %s", list.name, field, n, pred)
					}
				}
			}
		}
	})

	t.Run("a member is still shared with", func(t *testing.T) {
		board, uid := newBoard(t)
		if code, msg := share(t, board, map[string]any{"add_viewers": []string{member.String()}}); code != http.StatusOK {
			t.Fatalf("answered %d %q, want 200", code, msg)
		}
		if got := holders(t, dg, uid, "board_reading_users"); len(got) != 1 || got[0] != member.String() {
			t.Errorf("the board's viewers are %v, want the member alone", got)
		}
	})
}
