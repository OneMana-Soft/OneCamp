package CalDAV

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
)

// PreconditionHolds is whether a PUT or DELETE may go ahead (RFC 7232 3.1,
// 3.2): If-Match must name etag, the one a GET of the href serves ("" when
// nothing is there; "*" names anything there), and If-None-Match: * holds
// only where nothing is yet. A weak etag never matches a write. Pure.
func PreconditionHolds(ifMatch, ifNoneMatch, etag string) bool {
	if strings.TrimSpace(ifNoneMatch) == "*" && etag != "" {
		return false
	}
	ifMatch = strings.TrimSpace(ifMatch)
	if ifMatch == "" {
		return true
	}
	if etag == "" {
		return false
	}
	for _, m := range strings.Split(ifMatch, ",") {
		if m = strings.TrimSpace(m); m == "*" || m == etag {
			return true
		}
	}
	return false
}

// ValidName is whether an app's name for an item fits: one path segment of
// at most 255 bytes (the column's CHECK), and text: UTF-8 without control
// characters, so a name that isn't is refused before any read. Pure.
func ValidName(name string) bool {
	return name != "" && len(name) <= 255 && !strings.Contains(name, "/") && utf8.ValidString(name) && !strings.ContainsFunc(name, unicode.IsControl)
}

// ItemName is an app's name for an item as its href escapes it (an
// item path's Event, ParsePath), unescaped as a write stores it, and
// whether it is a ValidName: the one reading of a name for a write and a
// calendar-multiget alike. Pure.
func ItemName(escaped string) (string, bool) {
	name, err := url.PathUnescape(escaped)
	return name, err == nil && ValidName(name)
}

// MayWrite is whether a calendar is writable to a token: it may write the
// calendar (calendar:write) and its member may add events there. Pure.
func MayWrite(scopes []string, mayAdd bool) bool {
	return mayAdd && apiTokenBusiness.HasScope(scopes, apiTokenBusiness.ScopeCalendarWrite)
}

// privileges is DAV:current-user-privilege-set: read, and on a calendar
// the token may write, write-content, bind and unbind (RFC 3744 5.4).
func privileges(writable bool) Prop {
	if !writable {
		return readOnly
	}
	return Prop{NSDAV, "current-user-privilege-set", "<d:privilege><d:read/></d:privilege><d:privilege><d:write-content/></d:privilege><d:privilege><d:bind/></d:privilege><d:privilege><d:unbind/></d:privilege>"}
}
