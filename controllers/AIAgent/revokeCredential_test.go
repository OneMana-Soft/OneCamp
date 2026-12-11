package controllers

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	business "github.com/akashc777/OneCamp/business/AIAgent"
	"github.com/akashc777/OneCamp/helpers"
	tokenModel "github.com/akashc777/OneCamp/models/postgres/ApiToken"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// CR-738 F2: revoking a credential from the agent inventory (the kill switch's
// credential half) when the store failed is our failure: it is logged and
// answered 503 in our words, never 404 with the store's own text, which an
// admin reads as "already gone" while the credential still works. Only nothing
// live by that id (the store's not-found) is a 404, in its words, and isn't
// logged: it is an answer.
func TestRevokeInventoryCredentialAnswersAFailedStoreAsAFailure(t *testing.T) {
	const storeText = `pq: relation "api_tokens" does not exist`
	cases := []struct {
		name     string
		err      error
		code     int
		words    string
		errorLog int
	}{
		{"a store that failed", errors.New(storeText), http.StatusServiceUnavailable, "Try again in a moment.", 1},
		{"no live credential by that id", helpers.NotFound("that credential is already revoked or expired"), http.StatusNotFound, "that credential is already revoked or expired", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var logs bytes.Buffer
			prevLog := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			prevFn := revokeCredentialFn
			t.Cleanup(func() { slog.SetDefault(prevLog); revokeCredentialFn = prevFn })
			revokeCredentialFn = func(context.Context, uuid.UUID, business.Actor) (*tokenModel.ApiToken, error) {
				return nil, c.err
			}

			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", uuid.NewString())
			r := httptest.NewRequest(http.MethodPost, "/agents/inventory/credentials/x/revoke", nil)
			r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
			w := httptest.NewRecorder()
			RevokeInventoryCredential(w, r)

			body := w.Body.String()
			if w.Code != c.code || !strings.Contains(body, c.words) {
				t.Errorf("got %d %s, want %d with %q", w.Code, body, c.code, c.words)
			}
			if strings.Contains(body, "pq:") || strings.Contains(body, "api_tokens") {
				t.Errorf("the body carries the store's text: %s", body)
			}
			if n := strings.Count(logs.String(), "level=ERROR"); n != c.errorLog {
				t.Errorf("%d error log lines, want %d: %s", n, c.errorLog, logs.String())
			}
			if c.errorLog > 0 && !strings.Contains(logs.String(), "api_tokens") {
				t.Errorf("the log line doesn't carry the store's error: %s", logs.String())
			}
		})
	}
}
