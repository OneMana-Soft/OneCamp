package controllers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// A doc's read that is refused (a sensitivity label's rule, business/Label)
// answers the refusal's own status and code, as the app's export does.
func TestContentLeavesARefusedReadAnswersItsOwnStatus(t *testing.T) {
	refusal := &helpers.Refusal{Code: "label_forbids",
		Msg: "This doc is labelled Confidential: it can't be exported. Its owner or a workspace admin can change the label."}
	rec := httptest.NewRecorder()
	docError(rec, httptest.NewRequest(http.MethodGet, "/v1/docs/x", nil), refusal, true)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"label_forbids"`) || !strings.Contains(rec.Body.String(), "labelled Confidential") {
		t.Fatalf("a refused read answered %d %s; want 403 with code label_forbids and its words", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if body := rec.Body.String(); !strings.Contains(body, `"error":{"code":"forbidden"`) || !strings.Contains(body, `"hint":"This doc is labelled Confidential`) {
		t.Fatalf("a refused read answered %s; want the one error shape, its words as the hint", strings.TrimSpace(body))
	}
}
