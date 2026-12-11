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

// V-1286 (and V-1281's workflow form): a check whose read failed
// (helpers.RefusedUnless) is ours, so the rules form and the workflow form
// answer it 500 in their own words, never 400 in the refusal's and never with
// the cause; what the check refused keeps its 400 and its words.
func TestAFailedCheckIsA500OnTheWorkflowForms(t *testing.T) {
	refusal := errors.New("everyone a rule names must be in the project")
	failed := helpers.RefusedUnless(context.Background(), "controllers/Workflow test", false,
		errors.New("rpc error: code = Unavailable desc = dgraph-alpha:9080"), refusal)
	for _, c := range []struct {
		name  string
		write func(http.ResponseWriter, error)
	}{{"the rules form", writeRuleErr}, {"the workflow form", writeManageErr}} {
		w := httptest.NewRecorder()
		c.write(w, failed)
		if body := w.Body.String(); w.Code != http.StatusInternalServerError || !strings.Contains(body, "Please try again.") ||
			strings.Contains(body, refusal.Error()) || strings.Contains(body, "dgraph") {
			t.Errorf("%s, a read that failed: got %d %s, want 500 in our words", c.name, w.Code, body)
		}
		w = httptest.NewRecorder()
		c.write(w, refusal)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), refusal.Error()) {
			t.Errorf("%s, the refusal: got %d %s, want 400 in its words", c.name, w.Code, w.Body.String())
		}
	}
}
