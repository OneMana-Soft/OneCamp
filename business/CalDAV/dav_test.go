package CalDAV

import (
	"encoding/xml"
	"strings"
	"testing"
)

// wellFormed fails when out isn't one XML document.
func wellFormed(t *testing.T, out string) {
	t.Helper()
	d := xml.NewDecoder(strings.NewReader(out))
	for {
		if _, err := d.Token(); err != nil {
			if err.Error() == "EOF" {
				return
			}
			t.Fatalf("not well-formed XML (%v): %s", err, out)
		}
	}
}

func TestCalDAVReadsWhatAPropfindAsks(t *testing.T) {
	for _, body := range []string{"", `<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:allprop/></d:propfind>`} {
		asked, err := ParsePropfind(strings.NewReader(body))
		if err != nil || !asked.All {
			t.Errorf("%q: want every property, got %+v %v", body, asked, err)
		}
	}
	asked, err := ParsePropfind(strings.NewReader(`<propfind xmlns="DAV:"><prop><displayname/><getctag xmlns="http://calendarserver.org/ns/"/></prop></propfind>`))
	if err != nil || asked.All || !asked.Wants(NSDAV, "displayname") || !asked.Wants(NSCalendarServer, "getctag") || asked.Wants(NSDAV, "resourcetype") {
		t.Errorf("a named prop list: %+v %v", asked, err)
	}
	if _, err := ParsePropfind(strings.NewReader(`<propfind xmlns="DAV:"><prop>`)); err == nil {
		t.Error("a broken body is refused")
	}
	if _, err := ParsePropfind(strings.NewReader(`<!DOCTYPE x [<!ENTITY a "aaaa">]><propfind xmlns="DAV:"><prop><displayname>&a;</displayname></prop></propfind>`)); err == nil {
		t.Error("an entity the body defines is refused")
	}
}

func TestCalDAVACalendarIsReadOnlyWithItsNamespaces(t *testing.T) {
	out := string(Multistatus(Asked{All: true}, []Response{CalendarResponse("/caldav/calendars/p/c/", "Team & <Co>", `"ctag-1"`, false)}))
	wellFormed(t, out)
	for _, want := range []string{`xmlns:d="DAV:"`, `xmlns:c="urn:ietf:params:xml:ns:caldav"`, "<d:href>/caldav/calendars/p/c/</d:href>",
		"<d:collection/>", "<c:calendar/>", `<c:comp name="VEVENT"/>`, "Team &amp; &lt;Co&gt;", "ctag-1", "<d:read/>", "HTTP/1.1 200 OK"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	for _, never := range []string{"<d:write", "<d:all/>", "<d:bind", "<d:unbind"} {
		if strings.Contains(out, never) {
			t.Errorf("a read-only calendar advertises %q: %s", never, out)
		}
	}
	if out := string(Multistatus(Asked{All: true}, []Response{CalendarResponse("/x/", "N", `"t"`, false)})); strings.Contains(out, "calendar-color") {
		t.Errorf("a hue's name is no colour an app reads: %s", out)
	}
}

func TestCalDAVAnswersOnlyWhatWasAsked(t *testing.T) {
	asked, err := ParsePropfind(strings.NewReader(`<propfind xmlns="DAV:"><prop><displayname/><getctag xmlns="http://calendarserver.org/ns/"/><foo xmlns="urn:x"/></prop></propfind>`))
	if err != nil {
		t.Fatal(err)
	}
	out := string(Multistatus(asked, []Response{CalendarResponse("/c/", "Mine", `"t1"`, false)}))
	wellFormed(t, out)
	if !strings.Contains(out, "Mine") || !strings.Contains(out, "t1") || strings.Contains(out, "supported-calendar-component-set") {
		t.Errorf("answers the asked props alone: %s", out)
	}
	if !strings.Contains(out, "HTTP/1.1 404 Not Found") || !strings.Contains(out, "foo") {
		t.Errorf("an unknown prop is a 404 propstat: %s", out)
	}
}

// A property asked with no namespace is answered 404 in a well-formed
// element: a prefix is never bound to the empty name.
func TestCalDAVAnUnknownPropWithNoNamespaceIsWellFormed(t *testing.T) {
	asked, err := ParsePropfind(strings.NewReader(`<d:propfind xmlns:d="DAV:"><d:prop><d:displayname/><plain/></d:prop></d:propfind>`))
	if err != nil {
		t.Fatal(err)
	}
	out := string(Multistatus(asked, []Response{CalendarResponse("/c/", "Mine", `"t1"`, false)}))
	wellFormed(t, out)
	if strings.Contains(out, `=""`) || !strings.Contains(out, "plain") || !strings.Contains(out, "HTTP/1.1 404 Not Found") {
		t.Errorf("a prop with no namespace: %s", out)
	}
}

func TestCalDAVDiscoveryAndItems(t *testing.T) {
	out := string(Multistatus(Asked{All: true}, []Response{
		RootResponse("/caldav/", "/caldav/principals/p1/"),
		PrincipalResponse("/caldav/principals/p1/", "/caldav/calendars/p1/", "Ana"),
		HomeResponse("/caldav/calendars/p1/"),
		ItemResponse("/caldav/calendars/p1/c1/e1.ics", `"e-1"`),
	}))
	wellFormed(t, out)
	for _, want := range []string{"<d:current-user-principal><d:href>/caldav/principals/p1/</d:href></d:current-user-principal>",
		"<c:calendar-home-set><d:href>/caldav/calendars/p1/</d:href></c:calendar-home-set>", "<d:displayname>Ana</d:displayname>",
		"<d:getetag>&#34;e-1&#34;</d:getetag>", "text/calendar"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}

func TestCalDAVPaths(t *testing.T) {
	cases := []struct {
		in   string
		want Path
		ok   bool
	}{
		{"/caldav/", Path{Kind: KindRoot}, true},
		{"/caldav", Path{Kind: KindRoot}, true},
		{"/caldav/principals/p1/", Path{Kind: KindPrincipal, Person: "p1"}, true},
		{"/caldav/calendars/p1/", Path{Kind: KindHome, Person: "p1"}, true},
		{"/caldav/calendars/p1/c1/", Path{Kind: KindCalendar, Person: "p1", Calendar: "c1"}, true},
		{"/caldav/calendars/p1/c1", Path{Kind: KindCalendar, Person: "p1", Calendar: "c1"}, true},
		{"/caldav/calendars/p1/c1/e1.ics", Path{Kind: KindItem, Person: "p1", Calendar: "c1", Event: "e1"}, true},
		{"/caldav/calendars/p1/c1/e1", Path{}, false},
		{"/caldav/calendars/p1/c1/e1.ics/x", Path{}, false},
		{"/caldav/other/", Path{}, false},
	}
	for _, c := range cases {
		got, ok := ParsePath(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
