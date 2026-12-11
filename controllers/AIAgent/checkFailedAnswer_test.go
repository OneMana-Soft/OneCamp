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

// V-1285: a check an agent's save makes whose read failed (the pinned model,
// whether whoever added its remote is an admin, where it is scoped:
// helpers.RefusedUnless) is ours, so the agent form answers it 500 in our
// words, never 400 in the refusal's and never with the cause; what the check
// refused keeps its 400 and its words.
func TestAFailedCheckIsA500OnTheAgentForm(t *testing.T) {
	refusal := &helpers.Refusal{Status: http.StatusBadRequest, Msg: "selected model is not available"}
	failed := helpers.RefusedUnless(context.Background(), "controllers/AIAgent test", false, errors.New("pq: connection refused"), refusal)
	w := httptest.NewRecorder()
	writeManageErr(w, failed)
	if body := w.Body.String(); w.Code != http.StatusInternalServerError || !strings.Contains(body, "Please try again.") ||
		strings.Contains(body, refusal.Msg) || strings.Contains(body, "connection refused") {
		t.Errorf("an edit whose check failed: got %d %s, want 500 in our words", w.Code, body)
	}
	w = httptest.NewRecorder()
	writeManageErr(w, refusal)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), refusal.Msg) {
		t.Errorf("the refusal: got %d %s, want 400 in its words", w.Code, w.Body.String())
	}
}
