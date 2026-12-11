//go:build integration
// +build integration

// Ask about this and What's missing? on a board (claude-boards-03): POST /board/aiAsk lets on the board's editors and
// owner only, as /board/aiCluster does (one shared gate in controllers/Board). No integration test fakes an AI
// provider (none for aiCluster either), so the editor's ask runs with AI off and is answered exactly as Cluster
// answers the same editor: proof it passed the gate and met Cluster's own refusal. Viewers and commenters are
// refused 403 and so is an outsider, in Cluster's words; a board that isn't there 404, a bad body or a bad uuid 400.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestBoardAIAsk' -v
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

func TestBoardAIAskLetsOnlyEditorsAsk(t *testing.T) {
	t.Setenv("JWT_SECRET", "board-ai-ask-secret")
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
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"@ask.test", name+"-ask", name); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		nodes = append(nodes, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": name})
	}
	people := dg.Mutate(t, nodes)
	board := uuid.NewString()
	dg.Mutate(t, map[string]any{"uid": "_:b", "dgraph.type": "Board", "board_uuid": board, "board_title": "Launch",
		"board_private": true, "board_deleted_at": "0001-01-01T00:00:00Z", "board_created_by": map[string]any{"uid": people["owner"]}})

	r := chi.NewRouter()
	r.Use(customMiddleware.VerifyAuth)
	r.Post("/board/updateBoardPermissions", boardController.UpdateBoardPermissions)
	r.Post("/board/aiAsk", boardController.AskBoard)
	r.Post("/board/aiCluster", boardController.ClusterBoard)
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
	body := func(b string, extra map[string]any) []byte {
		m := map[string]any{"board_uuid": b, "mode": "ask", "question": "What do people want?",
			"items": []map[string]string{{"id": "a", "text": "cheaper plan"}, {"id": "b", "text": "dark mode"}, {"id": "c", "text": "offline"}}}
		for k, v := range extra {
			m[k] = v
		}
		raw, _ := json.Marshal(m)
		return raw
	}
	for _, s := range []map[string]any{{"add_editors": []string{ed.String()}}, {"add_viewers": []string{vi.String()}}, {"add_commenters": []string{cm.String()}}} {
		s["board_uuid"] = board
		raw, _ := json.Marshal(s)
		if code, msg := call(owner, "/board/updateBoardPermissions", raw); code != http.StatusOK {
			t.Fatalf("share %v: %d %s", s, code, msg)
		}
	}

	t.Run("the owner and an editor pass the gate and meet Cluster's own answer", func(t *testing.T) {
		for name, who := range map[string]uuid.UUID{"owner": owner, "editor": ed} {
			askCode, askMsg := call(who, "/board/aiAsk", body(board, nil))
			clusterCode, clusterMsg := call(who, "/board/aiCluster", body(board, nil))
			if askCode == http.StatusForbidden || askCode == http.StatusNotFound || askCode != clusterCode {
				t.Errorf("%s: ask %d %s, cluster %d %s", name, askCode, askMsg, clusterCode, clusterMsg)
			}
			var a, c struct {
				Msg string `json:"msg"`
			}
			_ = json.Unmarshal([]byte(askMsg), &a)
			_ = json.Unmarshal([]byte(clusterMsg), &c)
			if a.Msg == "" || a.Msg != c.Msg {
				t.Errorf("%s: ask said %q, cluster %q", name, a.Msg, c.Msg)
			}
		}
	})
	t.Run("viewers, commenters and an outsider are refused, as Cluster refuses them", func(t *testing.T) {
		// Cluster's gate (GetBasicBoardByUUID, then CanEdit) is the one both share: whoever can't edit gets its 403.
		for name, who := range map[string]uuid.UUID{"viewer": vi, "commenter": cm, "outsider": out} {
			code, msg := call(who, "/board/aiAsk", body(board, nil))
			clusterCode, clusterMsg := call(who, "/board/aiCluster", body(board, nil))
			if code != http.StatusForbidden || code != clusterCode || msg != clusterMsg {
				t.Errorf("%s: ask %d %s, cluster %d %s, want both 403 in the same words", name, code, msg, clusterCode, clusterMsg)
			}
		}
		if code, msg := call(ed, "/board/aiAsk", body(uuid.NewString(), nil)); code != http.StatusNotFound {
			t.Errorf("a board that isn't there: %d %s, want 404", code, msg)
		}
	})
	t.Run("a bad body or a bad board uuid is a 400", func(t *testing.T) {
		if code, msg := call(ed, "/board/aiAsk", []byte(`{"board_uuid":`)); code != http.StatusBadRequest {
			t.Errorf("a broken body: %d %s, want 400", code, msg)
		}
		if code, msg := call(ed, "/board/aiAsk", body("not-a-board", nil)); code != http.StatusBadRequest {
			t.Errorf("a bad uuid: %d %s, want 400", code, msg)
		}
	})
}
