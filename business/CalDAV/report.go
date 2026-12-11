package CalDAV

// CalDAV reports (gcal-8 H5b): what a REPORT on a calendar asks
// (calendar-query, calendar-multiget, RFC 4791 7.8-7.9; sync-collection,
// RFC 6578), the entries it is answered with and the DAV:error body of a
// refused precondition. Pure.

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"time"
)

// The reports a calendar answers.
const (
	ReportQuery    = "calendar-query"
	ReportMultiget = "calendar-multiget"
	ReportSync     = "sync-collection"
)

// Report is what a REPORT asks: its kind, the props it wants for each
// entry, a calendar-query's range (either end may be missing), a multiget's
// hrefs and a sync-collection's token ("" for the first sync).
type Report struct {
	Kind      string
	Asked     Asked
	From, To  *time.Time
	Hrefs     []string
	SyncToken string
}

// ErrUnsupportedFilter is a calendar-query filter this server cannot keep
// (anything but VCALENDAR > VEVENT with an optional time-range): refused
// with CALDAV:supported-filter, never answered as a full listing.
var ErrUnsupportedFilter = errors.New("caldav: unsupported calendar-query filter")

// ErrUnsupportedReport is a REPORT this server doesn't answer.
var ErrUnsupportedReport = errors.New("caldav: unsupported report")

type element struct{ XMLName xml.Name }

type compFilter struct {
	Name      string `xml:"name,attr"`
	TimeRange *struct {
		Start string `xml:"start,attr"`
		End   string `xml:"end,attr"`
	} `xml:"urn:ietf:params:xml:ns:caldav time-range"`
	Comps []compFilter `xml:"urn:ietf:params:xml:ns:caldav comp-filter"`
	Other []element    `xml:",any"`
}

// ParseReport reads a REPORT's body, refused as ParsePropfind refuses one.
func ParseReport(r io.Reader) (Report, error) {
	raw, err := readBody(r)
	if err != nil || len(raw) == 0 {
		return Report{}, ErrBadBody
	}
	var body struct {
		XMLName xml.Name
		AllProp *struct{} `xml:"DAV: allprop"`
		Prop    *propList `xml:"DAV: prop"`
		Filter  *struct {
			Comps []compFilter `xml:"urn:ietf:params:xml:ns:caldav comp-filter"`
			Other []element    `xml:",any"`
		} `xml:"urn:ietf:params:xml:ns:caldav filter"`
		Hrefs     []string `xml:"DAV: href"`
		SyncToken *string  `xml:"DAV: sync-token"`
	}
	if err := xml.Unmarshal(raw, &body); err != nil {
		return Report{}, ErrBadBody
	}
	out := Report{Asked: askedOf(body.AllProp != nil, body.Prop)}
	switch body.XMLName {
	case xml.Name{Space: NSCalDAV, Local: ReportQuery}:
		out.Kind = ReportQuery
		if body.Filter == nil || len(body.Filter.Other) > 0 || len(body.Filter.Comps) != 1 {
			return Report{}, ErrUnsupportedFilter
		}
		out.From, out.To, err = eventFilter(body.Filter.Comps[0])
		if err != nil {
			return Report{}, err
		}
	case xml.Name{Space: NSCalDAV, Local: ReportMultiget}:
		out.Kind = ReportMultiget
		for _, h := range body.Hrefs {
			out.Hrefs = append(out.Hrefs, strings.TrimSpace(h))
		}
	case xml.Name{Space: NSDAV, Local: ReportSync}:
		if body.SyncToken == nil {
			return Report{}, ErrBadBody
		}
		out.Kind, out.SyncToken = ReportSync, strings.TrimSpace(*body.SyncToken)
	default:
		return Report{}, ErrUnsupportedReport
	}
	return out, nil
}

// eventFilter is the range of the one filter kept: VCALENDAR holding at
// most a VEVENT, which holds at most a time-range in UTC.
func eventFilter(cal compFilter) (from, to *time.Time, err error) {
	if cal.Name != "VCALENDAR" || cal.TimeRange != nil || len(cal.Other) > 0 || len(cal.Comps) > 1 {
		return nil, nil, ErrUnsupportedFilter
	}
	if len(cal.Comps) == 0 {
		return nil, nil, nil
	}
	ev := cal.Comps[0]
	if ev.Name != "VEVENT" || len(ev.Other) > 0 || len(ev.Comps) > 0 {
		return nil, nil, ErrUnsupportedFilter
	}
	if ev.TimeRange == nil {
		return nil, nil, nil
	}
	if from, err = utcOf(ev.TimeRange.Start); err == nil {
		to, err = utcOf(ev.TimeRange.End)
	}
	return from, to, err
}

// utcOf is a time-range bound ("20261119T000000Z"); nil when missing.
func utcOf(s string) (*time.Time, error) {
	if s = strings.TrimSpace(s); s == "" {
		return nil, nil
	}
	t, err := time.Parse("20060102T150405Z", s)
	if err != nil {
		return nil, ErrBadBody
	}
	return &t, nil
}

// ObjectResponse is an event as a report answers it: its etag and, when it
// was read, its iCalendar (the bytes a GET of it serves).
func ObjectResponse(at, etag string, ics []byte) Response {
	r := ItemResponse(at, etag)
	if ics != nil {
		r.Props = append(r.Props, Prop{NSCalDAV, "calendar-data", Text(string(ics))})
	}
	return r
}

// GoneResponse is an href answered 404 with no fields: an event that left
// (RFC 6578 3.5) or one that isn't the asker's to read (RFC 4791 7.9).
func GoneResponse(at string) Response { return Response{Href: at, Gone: true} }

// SyncMultistatus is Multistatus carrying the sync-collection's new token.
func SyncMultistatus(asked Asked, rs []Response, token string) []byte {
	return multistatus(asked, rs, "<d:sync-token>"+Text(token)+"</d:sync-token>")
}

// SyncTokenProp is a calendar's DAV:sync-token, the first a sync starts from.
func SyncTokenProp(token string) Prop { return Prop{NSDAV, "sync-token", Text(token)} }

// supportedReports is what a calendar's DAV:supported-report-set names.
var supportedReports = Prop{NSDAV, "supported-report-set",
	"<d:supported-report><d:report><c:calendar-query/></d:report></d:supported-report>" +
		"<d:supported-report><d:report><c:calendar-multiget/></d:report></d:supported-report>" +
		"<d:supported-report><d:report><d:sync-collection/></d:report></d:supported-report>"}

// Error is the DAV:error body (RFC 4918 16) of a refused precondition,
// naming href where one is given (no-uid-conflict names the resource that
// holds the UID: RFC 4791 5.3.2.1).
func Error(ns, local string, href ...string) []byte {
	inner := "/>"
	if len(href) > 0 {
		inner = "><d:href>" + Text(href[0]) + "</d:href></" + prefixes[ns] + ":" + local + ">"
	}
	return []byte(`<?xml version="1.0" encoding="utf-8"?>` + "\n" +
		`<d:error xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><` + prefixes[ns] + ":" + local + inner + "</d:error>\n")
}
