package controllers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// V-1286: a table check whose read failed (helpers.RefusedUnless, as
// ChangeLinks reads the table its links point at) is the store's failure,
// answered as every other one here (503, the web offers Retry: V-583), never
// the refusal's 4xx and never with the cause.
func TestAFailedTableCheckIsTheStoresFailure(t *testing.T) {
	refusal := errors.New("not authorized for this table")
	failed := helpers.RefusedUnless(context.Background(), "controllers/DataTable test", false,
		errors.New(`sql: Scan error on column index 6, name "created_at"`), refusal)
	w := httptest.NewRecorder()
	writeErr(w, failed)
	if body := w.Body.String(); w.Code != http.StatusServiceUnavailable || !strings.Contains(body, "couldn't be read or changed just now") ||
		strings.Contains(body, refusal.Error()) || strings.Contains(body, "Scan error") {
		t.Errorf("a read that failed: got %d %s, want 503 in our words", w.Code, body)
	}
}
