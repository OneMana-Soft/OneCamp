package CalDAV

import (
	"strings"
	"testing"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
)

// A write goes ahead only while the app's If-Match names the etag a GET
// serves, and If-None-Match: * only when nothing is at the href yet.
func TestAWriteGoesAheadOnlyWhileTheAppsETagHolds(t *testing.T) {
	const cur = `"abc"`
	for _, c := range []struct {
		name                     string
		ifMatch, ifNoneMatch, at string
		want                     bool
	}{
		{"no condition, nothing there", "", "", "", true},
		{"no condition, something there", "", "", cur, true},
		{"create only, nothing there", "", "*", "", true},
		{"create only, something there", "", "*", cur, false},
		{"the etag a GET served", cur, "", cur, true},
		{"one of a list", `"x", ` + cur, "", cur, true},
		{"a stale etag", `"old"`, "", cur, false},
		{"an etag where nothing is", cur, "", "", false},
		{"any, something there", "*", "", cur, true},
		{"any, nothing there", "*", "", "", false},
		{"a weak etag never matches a write", "W/" + cur, "", cur, false},
	} {
		if got := PreconditionHolds(c.ifMatch, c.ifNoneMatch, c.at); got != c.want {
			t.Errorf("%s: PreconditionHolds(%q, %q, %q) = %v, want %v", c.name, c.ifMatch, c.ifNoneMatch, c.at, got, c.want)
		}
	}
}

// An app names what it makes; OneCamp keeps that name as long as it fits a
// path segment and the column.
func TestAnItemNameIsOnePathSegmentOfAtMost255Bytes(t *testing.T) {
	for name, want := range map[string]bool{
		"6F1E2D3C-4B5A-4978-8695-A4B3C2D1E0F9": true,
		"uid-from-davx5@example.org":           true,
		"":                                     false,
		"a/b":                                  false,
		strings.Repeat("x", 255):               true,
		strings.Repeat("x", 256):               false,
		strings.Repeat("é", 128):               false, // 256 bytes
		"café meeting":                         true,
		"a\x00b":                               false, // not text: never reaches Postgres
		"\xff":                                 false,
		"tab\there":                            false,
		"del\x7f":                              false,
	} {
		if got := ValidName(name); got != want {
			t.Errorf("ValidName(%.20q…) = %v, want %v", name, got, want)
		}
	}
}

// A calendar shows writable only to a token that may write the calendar and
// a member who may add events to it; Apple and DAVx5 read it from this set.
func TestACalendarIsWritableOnlyForAWriteTokenAndAMemberWhoMayAdd(t *testing.T) {
	read := []string{apiTokenBusiness.ScopeCalendarRead}
	both := []string{apiTokenBusiness.ScopeCalendarRead, apiTokenBusiness.ScopeCalendarWrite}
	for _, c := range []struct {
		scopes []string
		mayAdd bool
		want   bool
	}{
		{read, true, false},
		{read, false, false},
		{both, false, false},
		{both, true, true},
	} {
		if got := MayWrite(c.scopes, c.mayAdd); got != c.want {
			t.Errorf("MayWrite(%v, %v) = %v, want %v", c.scopes, c.mayAdd, got, c.want)
		}
	}
	privileges := func(r Response) string {
		for _, p := range r.Props {
			if p.Local == "current-user-privilege-set" {
				return p.Inner
			}
		}
		return ""
	}
	ro := privileges(CalendarResponse("/caldav/calendars/p/c/", "Work", `"t"`, false))
	rw := privileges(CalendarResponse("/caldav/calendars/p/c/", "Work", `"t"`, true))
	if !strings.Contains(ro, "<d:read/>") || strings.Contains(ro, "write") || strings.Contains(ro, "bind") {
		t.Errorf("a read-only calendar's privileges: %s", ro)
	}
	for _, want := range []string{"<d:read/>", "<d:write-content/>", "<d:bind/>", "<d:unbind/>"} {
		if !strings.Contains(rw, want) {
			t.Errorf("a writable calendar's privileges lack %s: %s", want, rw)
		}
	}
	if !strings.Contains(Header, "calendar-access") || strings.Contains(Header, "auto-schedule") {
		t.Errorf("DAV header %q", Header)
	}
}

// The href an app chose is served back exactly, escaped as a path segment.
func TestAnItemPathKeepsTheAppsName(t *testing.T) {
	if got := ItemPath("p", "c", "6F1E2D3C-4B5A-4978-8695-A4B3C2D1E0F9"); got != "/caldav/calendars/p/c/6F1E2D3C-4B5A-4978-8695-A4B3C2D1E0F9.ics" {
		t.Errorf("an upper-case UUID: %s", got)
	}
	if got := ItemPath("p", "c", "a b@x"); got != "/caldav/calendars/p/c/a%20b@x.ics" {
		t.Errorf("a name with a space: %s", got)
	}
}
