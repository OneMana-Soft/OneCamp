package CalDAV

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestParseReportReadsACalendarQuery(t *testing.T) {
	body := `<?xml version="1.0"?><c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:prop><d:getetag/><c:calendar-data/></d:prop>
<c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT">
<c:time-range start="20261119T000000Z" end="20261120T120000Z"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	r, err := ParseReport(strings.NewReader(body))
	if err != nil || r.Kind != ReportQuery {
		t.Fatalf("a calendar-query: %+v, %v", r, err)
	}
	if !r.Asked.Wants(NSCalDAV, "calendar-data") || r.Asked.Wants(NSDAV, "displayname") {
		t.Errorf("the props asked: %+v", r.Asked)
	}
	if r.From == nil || !r.From.Equal(time.Date(2026, 11, 19, 0, 0, 0, 0, time.UTC)) || r.To == nil || !r.To.Equal(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("the range: %v %v", r.From, r.To)
	}
	// Either end may be missing, and no time-range at all is every event.
	open := strings.Replace(body, ` end="20261120T120000Z"`, "", 1)
	if r, err := ParseReport(strings.NewReader(open)); err != nil || r.From == nil || r.To != nil {
		t.Errorf("an open range: %+v, %v", r, err)
	}
	all := strings.Replace(body, `<c:time-range start="20261119T000000Z" end="20261120T120000Z"/>`, "", 1)
	if r, err := ParseReport(strings.NewReader(all)); err != nil || r.From != nil || r.To != nil {
		t.Errorf("no range: %+v, %v", r, err)
	}
	if _, err := ParseReport(strings.NewReader(strings.Replace(body, `20261119T000000Z`, "tomorrow", 1))); !errors.Is(err, ErrBadBody) {
		t.Errorf("a range that isn't UTC: %v", err)
	}
}

func TestParseReportRefusesFiltersItCannotKeep(t *testing.T) {
	wrap := func(inner string) string {
		return `<c:calendar-query xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:prop><d:getetag/></d:prop><c:filter>` + inner + `</c:filter></c:calendar-query>`
	}
	for name, inner := range map[string]string{
		"prop-filter": `<c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:prop-filter name="SUMMARY"><c:text-match>x</c:text-match></c:prop-filter></c:comp-filter></c:comp-filter>`,
		"VTODO":       `<c:comp-filter name="VCALENDAR"><c:comp-filter name="VTODO"/></c:comp-filter>`,
		"not VCAL":    `<c:comp-filter name="VEVENT"/>`,
		"is-not-def":  `<c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:is-not-defined/></c:comp-filter></c:comp-filter>`,
		"VALARM":      `<c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:comp-filter name="VALARM"/></c:comp-filter></c:comp-filter>`,
		"no filter":   ``,
	} {
		if _, err := ParseReport(strings.NewReader(wrap(inner))); !errors.Is(err, ErrUnsupportedFilter) {
			t.Errorf("%s: %v, want ErrUnsupportedFilter", name, err)
		}
	}
}

func TestParseReportReadsAMultigetAndASyncCollection(t *testing.T) {
	r, err := ParseReport(strings.NewReader(`<c:calendar-multiget xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">
<d:prop><d:getetag/></d:prop><d:href>/caldav/calendars/p/c/a.ics</d:href><d:href> /caldav/calendars/p/c/b.ics </d:href></c:calendar-multiget>`))
	if err != nil || r.Kind != ReportMultiget || len(r.Hrefs) != 2 || r.Hrefs[1] != "/caldav/calendars/p/c/b.ics" || r.Asked.Wants(NSCalDAV, "calendar-data") {
		t.Fatalf("a multiget: %+v, %v", r, err)
	}
	r, err = ParseReport(strings.NewReader(`<d:sync-collection xmlns:d="DAV:"><d:sync-token>urn:x:1</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`))
	if err != nil || r.Kind != ReportSync || r.SyncToken != "urn:x:1" || !r.Asked.Wants(NSDAV, "getetag") {
		t.Fatalf("a sync-collection: %+v, %v", r, err)
	}
	r, err = ParseReport(strings.NewReader(`<d:sync-collection xmlns:d="DAV:"><d:sync-token/><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`))
	if err != nil || r.Kind != ReportSync || r.SyncToken != "" {
		t.Fatalf("an initial sync: %+v, %v", r, err)
	}
	for _, junk := range []string{`<d:expand-property xmlns:d="DAV:"/>`, `<!DOCTYPE x [<!ENTITY a "b">]><d:sync-collection xmlns:d="DAV:"/>`, `not xml`, ``} {
		if _, err := ParseReport(strings.NewReader(junk)); err == nil {
			t.Errorf("%q was read as a report", junk)
		}
	}
}

func TestErrorIsWellFormedDAVError(t *testing.T) {
	for _, c := range []struct{ ns, local string }{{NSDAV, "valid-sync-token"}, {NSCalDAV, "supported-filter"}, {NSDAV, "propfind-finite-depth"}} {
		raw := Error(c.ns, c.local)
		var got struct {
			XMLName xml.Name
			Inner   []struct{ XMLName xml.Name } `xml:",any"`
		}
		if err := xml.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: %v in %s", c.local, err, raw)
		}
		if got.XMLName != (xml.Name{Space: NSDAV, Local: "error"}) || len(got.Inner) != 1 || got.Inner[0].XMLName != (xml.Name{Space: c.ns, Local: c.local}) {
			t.Errorf("%s: %+v", c.local, got)
		}
	}
}

func TestSyncMultistatusTellsGoneAsAStatusAndCarriesTheToken(t *testing.T) {
	asked := Asked{Names: []xml.Name{{Space: NSDAV, Local: "getetag"}, {Space: NSCalDAV, Local: "calendar-data"}}}
	out := string(SyncMultistatus(asked, []Response{
		ObjectResponse("/a.ics", `"e1"`, []byte("BEGIN:VCALENDAR\r\nEND:VCALENDAR\r\n")),
		GoneResponse("/b.ics"),
	}, "urn:x:2"))
	if !strings.Contains(out, "<d:response><d:href>/b.ics</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>") {
		t.Errorf("a gone member: %s", out)
	}
	if !strings.Contains(out, "<c:calendar-data>BEGIN:VCALENDAR") || !strings.Contains(out, "<d:sync-token>urn:x:2</d:sync-token></d:multistatus>") {
		t.Errorf("the data and the token: %s", out)
	}
	if strings.Contains(out, "xmlns:ic") {
		t.Errorf("an unused namespace: %s", out)
	}
	var v struct{ XMLName xml.Name }
	if err := xml.Unmarshal([]byte(out), &v); err != nil {
		t.Errorf("ill-formed: %v", err)
	}
}
