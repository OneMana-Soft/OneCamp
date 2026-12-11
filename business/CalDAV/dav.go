// Package CalDAV is the protocol half of CalDAV read (gcal-8 H5a, RFC 4791
// over RFC 4918): what a PROPFIND asks, the 207 Multi-Status it is answered
// with, and the paths a calendar app walks. Pure: what a person may see is
// business/Calendar's (DAVCalendars, DAVItems, DAVEvent).
package CalDAV

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"strings"
)

// The namespaces an answer speaks, and the prefix each is written with.
const (
	NSDAV            = "DAV:"
	NSCalDAV         = "urn:ietf:params:xml:ns:caldav"
	NSCalendarServer = "http://calendarserver.org/ns/"
)

var prefixes = map[string]string{NSDAV: "d", NSCalDAV: "c", NSCalendarServer: "cs"}

// Header is the DAV header OPTIONS answers: WebDAV class 1 and CalDAV.
const Header = "1, calendar-access"

// maxBody is the most of a PROPFIND body read: a prop list is a few hundred
// bytes, so more is refused unread.
const maxBody = 64 << 10

// Asked is what a PROPFIND asks for: every property (allprop, or no body,
// RFC 4918 9.1), or those named.
type Asked struct {
	All   bool
	Names []xml.Name
}

// Wants is whether asked names the property (All asks every one).
func (a Asked) Wants(ns, local string) bool {
	if a.All {
		return true
	}
	for _, n := range a.Names {
		if n.Space == ns && n.Local == local {
			return true
		}
	}
	return false
}

// ErrBadBody is a PROPFIND body that isn't one.
var ErrBadBody = errors.New("caldav: not a PROPFIND body")

// ParsePropfind reads a PROPFIND's body: no body or allprop asks every
// property; a prop list names them. A body that defines an entity, runs past
// maxBody or isn't XML is refused (encoding/xml never expands an entity it
// doesn't know, so a defined one fails the read too).
func ParsePropfind(r io.Reader) (Asked, error) {
	raw, err := readBody(r)
	if err != nil {
		return Asked{}, err
	}
	if len(raw) == 0 {
		return Asked{All: true}, nil
	}
	var body struct {
		XMLName xml.Name  `xml:"DAV: propfind"`
		AllProp *struct{} `xml:"DAV: allprop"`
		Prop    *propList `xml:"DAV: prop"`
	}
	if err := xml.Unmarshal(raw, &body); err != nil {
		return Asked{}, ErrBadBody
	}
	return askedOf(body.AllProp != nil, body.Prop), nil
}

// readBody is a PROPFIND's or REPORT's body, trimmed: refused when it runs
// past maxBody or defines an entity.
func readBody(r io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err != nil || len(raw) > maxBody || bytes.Contains(raw, []byte("<!ENTITY")) {
		return nil, ErrBadBody
	}
	return bytes.TrimSpace(raw), nil
}

// propList is a DAV:prop naming properties.
type propList struct {
	Names []struct{ XMLName xml.Name } `xml:",any"`
}

// askedOf is what a body's allprop or prop list asks: every property
// without a list.
func askedOf(all bool, prop *propList) Asked {
	if all || prop == nil {
		return Asked{All: true}
	}
	out := Asked{}
	for _, n := range prop.Names {
		out.Names = append(out.Names, n.XMLName)
	}
	return out
}

// Prop is one property of a resource: Inner is its content, written as XML
// already (Text escapes text).
type Prop struct{ NS, Local, Inner string }

// Response is one resource of a Multi-Status.
type Response struct {
	Href  string
	Props []Prop
	// Gone answers the href 404 with no props (GoneResponse).
	Gone bool
}

// Text is s escaped for an XML element's content.
func Text(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func href(h string) string { return "<d:href>" + Text(h) + "</d:href>" }

// Multistatus is the 207 body answering asked about rs: each resource's
// props asked for under 200, and each named that it lacks under 404.
func Multistatus(asked Asked, rs []Response) []byte { return multistatus(asked, rs, "") }

// multistatus is Multistatus with tail written after the responses.
func multistatus(asked Asked, rs []Response, tail string) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` + "\n" +
		`<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav" xmlns:cs="http://calendarserver.org/ns/">`)
	for _, r := range rs {
		b.WriteString("<d:response>" + href(r.Href))
		if r.Gone {
			b.WriteString("<d:status>HTTP/1.1 404 Not Found</d:status></d:response>")
			continue
		}
		var found strings.Builder
		have := map[xml.Name]bool{}
		for _, p := range r.Props {
			have[xml.Name{Space: p.NS, Local: p.Local}] = true
			if !asked.Wants(p.NS, p.Local) {
				continue
			}
			tag := prefixes[p.NS] + ":" + p.Local
			if p.Inner == "" {
				found.WriteString("<" + tag + "/>")
			} else {
				found.WriteString("<" + tag + ">" + p.Inner + "</" + tag + ">")
			}
		}
		if found.Len() > 0 {
			b.WriteString("<d:propstat><d:prop>" + found.String() + "</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat>")
		}
		var missing strings.Builder
		for i, n := range asked.Names {
			if have[n] {
				continue
			}
			if n.Space == "" {
				// No namespace: unprefixed, as the multistatus binds no
				// default namespace (a prefix bound to "" is ill-formed).
				missing.WriteString("<" + Text(n.Local) + "/>")
				continue
			}
			p := "x" + string(rune('a'+i%26))
			missing.WriteString("<" + p + ":" + Text(n.Local) + " xmlns:" + p + `="` + Text(n.Space) + `"/>`)
		}
		if missing.Len() > 0 {
			b.WriteString("<d:propstat><d:prop>" + missing.String() + "</d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat>")
		}
		b.WriteString("</d:response>")
	}
	b.WriteString(tail + "</d:multistatus>\n")
	return []byte(b.String())
}

// readOnly is what the asker may do with every resource here: read it.
var readOnly = Prop{NSDAV, "current-user-privilege-set", "<d:privilege><d:read/></d:privilege>"}

// RootResponse is /caldav/: where the asker's principal is.
func RootResponse(at, principal string) Response {
	return Response{Href: at, Props: []Prop{
		{NSDAV, "resourcetype", "<d:collection/>"},
		{NSDAV, "current-user-principal", href(principal)},
		{NSDAV, "principal-URL", href(principal)},
		readOnly,
	}}
}

// PrincipalResponse is the asker's principal: their name and where their
// calendars are.
func PrincipalResponse(at, home, name string) Response {
	return Response{Href: at, Props: []Prop{
		{NSDAV, "resourcetype", "<d:principal/>"},
		{NSDAV, "displayname", Text(name)},
		{NSDAV, "current-user-principal", href(at)},
		{NSDAV, "principal-URL", href(at)},
		{NSCalDAV, "calendar-home-set", href(home)},
		{NSCalDAV, "calendar-user-address-set", ""},
		readOnly,
	}}
}

// HomeResponse is the collection the asker's calendars are in.
func HomeResponse(at string) Response {
	return Response{Href: at, Props: []Prop{{NSDAV, "resourcetype", "<d:collection/>"}, readOnly}}
}

// CalendarResponse is one calendar: events only, read only unless writable (privileges), its ctag moving
// whenever anything on it does. No calendar-color: apps read only
// #RRGGBB there, and a calendar's colour is a camp hue's name, which the
// server has no colour for (the web's palette holds them), so each app
// picks its own.
func CalendarResponse(at, name, ctag string, writable bool) Response {
	r := Response{Href: at, Props: []Prop{
		{NSDAV, "resourcetype", "<d:collection/><c:calendar/>"},
		{NSDAV, "displayname", Text(name)},
		{NSCalDAV, "supported-calendar-component-set", `<c:comp name="VEVENT"/>`},
		{NSCalendarServer, "getctag", Text(ctag)},
		supportedReports,
		privileges(writable),
	}}
	return r
}

// ItemResponse is one event on a calendar.
func ItemResponse(at, etag string) Response {
	return Response{Href: at, Props: []Prop{
		{NSDAV, "resourcetype", ""},
		{NSDAV, "getetag", Text(etag)},
		{NSDAV, "getcontenttype", "text/calendar; charset=utf-8; component=VEVENT"},
		readOnly,
	}}
}

// The kinds of path.
const (
	KindRoot      = "root"
	KindPrincipal = "principal"
	KindHome      = "home"
	KindCalendar  = "calendar"
	KindItem      = "item"
)

// Path is a /caldav path, read: whose it is and what it names.
type Path struct{ Kind, Person, Calendar, Event string }

// Root is where CalDAV starts.
const Root = "/caldav/"

// PrincipalPath, HomePath, CalendarPath and ItemPath are where each is.
func PrincipalPath(person string) string          { return Root + "principals/" + person + "/" }
func HomePath(person string) string               { return Root + "calendars/" + person + "/" }
func CalendarPath(person, calendar string) string { return HomePath(person) + calendar + "/" }
func ItemPath(person, calendar, event string) string {
	return CalendarPath(person, calendar) + url.PathEscape(event) + ".ics"
}

// ParsePath reads a /caldav path; false for one that names nothing here.
func ParsePath(p string) (Path, bool) {
	rest, ok := strings.CutPrefix(p, "/caldav")
	if !ok || rest != "" && rest[0] != '/' {
		return Path{}, false
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if parts[0] == "" {
		return Path{Kind: KindRoot}, true
	}
	for _, s := range parts {
		if s == "" {
			return Path{}, false
		}
	}
	switch {
	case parts[0] == "principals" && len(parts) == 2:
		return Path{Kind: KindPrincipal, Person: parts[1]}, true
	case parts[0] != "calendars" || len(parts) < 2 || len(parts) > 4:
		return Path{}, false
	case len(parts) == 2:
		return Path{Kind: KindHome, Person: parts[1]}, true
	case len(parts) == 3:
		return Path{Kind: KindCalendar, Person: parts[1], Calendar: parts[2]}, true
	}
	event, ok := strings.CutSuffix(parts[3], ".ics")
	if !ok || event == "" || strings.HasSuffix(p, "/") {
		return Path{}, false
	}
	return Path{Kind: KindItem, Person: parts[1], Calendar: parts[2], Event: event}, true
}
