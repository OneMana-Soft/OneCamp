package middleware

import (
	"net/http"
	"strings"
)

// DropBasicAuth removes an Authorization header in the Basic scheme before the
// request is traced. API tokens, MCP clients, call guests and the collab
// server all send Bearer. The tracing, though, records a Basic user name as
// the span's enduser.id, so a client that sent a token as one would have it
// kept with the trace.
//
// CalDAV is the one reader of Basic (gcal-8 H5a): a calendar app signs in
// with any user name and an API token as the password. There the password is
// handed on as the bearer token VerifyCalDAVToken checks, and the user name
// goes with the rest of the header, so it never reaches a span or a log.
func DropBasicAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, ok := r.BasicAuth(); ok {
			r.Header.Del("Authorization")
			if password != "" && isCalDAVPath(r.URL.Path) {
				r.Header.Set("Authorization", "Bearer "+password)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// isCalDAVPath is whether p is CalDAV's: /caldav and below, and its
// well-known address. Pure.
func isCalDAVPath(p string) bool {
	return p == "/caldav" || strings.HasPrefix(p, "/caldav/") || p == "/.well-known/caldav"
}
