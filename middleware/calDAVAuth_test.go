package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	"github.com/google/uuid"
)

// A calendar app signs in to CalDAV with Basic: any user name, an API token
// as the password. DropBasicAuth hands CalDAV the token as a bearer one, the
// user name gone before the tracing sees it, and drops Basic everywhere else.
func TestDropBasicAuthHandsCalDAVItsTokenAlone(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/caldav/", "Bearer oc_secret"},
		{"/caldav/calendars/p/c/e.ics", "Bearer oc_secret"},
		{"/.well-known/caldav", "Bearer oc_secret"},
		{"/v1/events", ""},
		{"/caldavx/", ""},
		{"/public/calendar/x.ics", ""},
	}
	for _, c := range cases {
		var got string
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		req.SetBasicAuth("ana@acme.test", "oc_secret")
		DropBasicAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("Authorization")
			if _, _, ok := r.BasicAuth(); ok {
				t.Errorf("%s: Basic reached the handler", c.path)
			}
		})).ServeHTTP(httptest.NewRecorder(), req)
		if got != c.want {
			t.Errorf("%s: Authorization %q, want %q", c.path, got, c.want)
		}
	}
	// No password, nothing handed on.
	req := httptest.NewRequest(http.MethodGet, "/caldav/", nil)
	req.SetBasicAuth("ana@acme.test", "")
	DropBasicAuth(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if h := r.Header.Get("Authorization"); h != "" {
			t.Errorf("an empty password handed on %q", h)
		}
	})).ServeHTTP(httptest.NewRecorder(), req)
}

// CalDAV's token check is VerifyApiToken's, refusing in the words a calendar
// app answers by asking for a password: a Basic challenge.
func TestVerifyCalDAVTokenChallengesWithBasic(t *testing.T) {
	reached := false
	h := VerifyCalDAVToken(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("PROPFIND", "/caldav/", nil))
	if reached || rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d reached=%v", rec.Code, reached)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != `Basic realm="OneCamp"` {
		t.Errorf("challenge %q", got)
	}
	// /v1 keeps its own answer: never a Basic challenge. (The AI edition's is a
	// Bearer challenge naming its MCP sign-in; this edition has no MCP server.)
	rec = httptest.NewRecorder()
	VerifyApiToken(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/events", nil))
	if got := rec.Header().Get("WWW-Authenticate"); rec.Code != http.StatusUnauthorized || strings.HasPrefix(got, "Basic ") {
		t.Errorf("/v1 challenge %d %q", rec.Code, got)
	}
}

// A token bound to an agent (from a database the AI edition ran on) is refused
// on every surface before anyone is looked up: this edition has no agents.
func TestVerifyTokenRefusesAnAgentBoundToken(t *testing.T) {
	agent := uuid.New()
	was := validateToken
	validateToken = func(context.Context, string) (*apiTokenBusiness.AuthResult, error) {
		return &apiTokenBusiness.AuthResult{UserID: uuid.New(), TokenID: uuid.New(), AgentID: &agent}, nil
	}
	defer func() { validateToken = was }()

	for name, h := range map[string]func(http.Handler) http.Handler{"/v1": VerifyApiToken, "CalDAV": VerifyCalDAVToken} {
		reached := false
		req := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
		req.Header.Set("Authorization", "Bearer oc_bound")
		rec := httptest.NewRecorder()
		h(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })).ServeHTTP(rec, req)
		if reached || rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "the acting agent may not act") {
			t.Errorf("%s: an agent-bound token got %d reached=%v %q", name, rec.Code, reached, rec.Body.String())
		}
	}
}
