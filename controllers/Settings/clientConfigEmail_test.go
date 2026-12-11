package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// email_enabled is whether an invitation or a password reset can arrive. The
// public demo sends none whatever key is set (V-1261), so there it is false
// and no screen promises email.
func TestClientConfigSaysEmailIsOffOnTheDemo(t *testing.T) {
	t.Setenv("RESEND_API_KEY", "re_test")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	for _, c := range []struct {
		demo string
		want bool
	}{
		{"", true},
		{"true", false},
	} {
		t.Setenv("DEMO_MODE", c.demo)
		w := httptest.NewRecorder()
		GetClientConfig(w, httptest.NewRequest(http.MethodGet, "/config/client", nil))
		var body struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("unreadable answer: %v", err)
		}
		if body.Data["email_enabled"] != c.want {
			t.Errorf("a key set, DEMO_MODE=%q: email_enabled %v, want %v", c.demo, body.Data["email_enabled"], c.want)
		}
	}
}
