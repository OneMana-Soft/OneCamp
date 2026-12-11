package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	// /v1 keeps its own challenge.
	rec = httptest.NewRecorder()
	VerifyApiToken(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/events", nil))
	if got := rec.Header().Get("WWW-Authenticate"); rec.Code != http.StatusUnauthorized || !strings.HasPrefix(got, "Bearer ") {
		t.Errorf("/v1 challenge %d %q", rec.Code, got)
	}
}
