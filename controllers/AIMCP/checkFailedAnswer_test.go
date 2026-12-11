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

// V-1399: a check an MCP server's save makes whose read failed (whether
// whoever added it is an admin: helpers.RefusedUnless) is ours, so the form
// answers it 500 in our words, never 400 in a refusal's and never with the
// cause; a refusal keeps its 400 and its words.
func TestAFailedCheckIsA500OnTheMCPServerForm(t *testing.T) {
	refusal := errors.New("That address is on this server's own network. Only an admin can add a server or agent there.")
	failed := helpers.RefusedUnless(context.Background(), "controllers/AIMCP test", false, errors.New("pq: connection refused"), refusal)
	w := httptest.NewRecorder()
	writeErr(w, failed)
	if body := w.Body.String(); w.Code != http.StatusInternalServerError || !strings.Contains(body, "Please try again.") ||
		strings.Contains(body, "Only an admin") || strings.Contains(body, "connection refused") {
		t.Errorf("a save whose check failed: got %d %s, want 500 in our words", w.Code, body)
	}
	w = httptest.NewRecorder()
	writeErr(w, refusal)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Only an admin") {
		t.Errorf("the refusal: got %d %s, want 400 in its words", w.Code, w.Body.String())
	}
}
