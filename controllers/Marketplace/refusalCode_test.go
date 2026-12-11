package controllers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
)

// V-1282: one refusal type (helpers.Refusal). A kind's refusal keeps its Code
// through the install: the answer carries it beside the words the web reads
// (msg), with its own status.
func TestARefusalsCodeReachesTheInstallsAnswer(t *testing.T) {
	refusal := &helpers.Refusal{Code: "model_gone", Status: http.StatusBadRequest, Msg: "selected model is not available"}
	w := install(t, fmt.Errorf("failed to install agent: %w", refusal))
	var body struct {
		Code string `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != refusal.Status || body.Code != refusal.Code || body.Msg != refusal.Msg {
		t.Errorf("got %d %s (%v), want %d with code %q and msg %q", w.Code, w.Body.String(), err, refusal.Status, refusal.Code, refusal.Msg)
	}
}
