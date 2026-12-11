//go:build integration

package integration_test

// V-1327: an event's organiser decides whether its guests see the guest
// list (guests_can_see_guests). The web shows a guest with the list hidden
// the organiser and their own row only (guestsShown); a calendar app over
// CalDAV (a GET and a calendar-query REPORT), the export and a personal feed
// show them no more, against real Postgres 12, Dgraph and Redis over the
// real router. Ana organises; Ben and Cara are members and Dora an email
// guest. Ben reads Ana as the organiser and himself as the one guest
// everywhere; Ana reads every guest; with the list shown, Ben does too.
// Ben's getetag and sync-collection tell him nothing of Cara either: her
// answer moves neither while the list is hidden, yet Ana's edit, his own
// answer and, with the list shown, Cara's still move both. A weekly series
// with a changed and a skipped week lists only Ben in each VEVENT. The
// retention hold's export keeps every guest:
// TestRetentionKeepsWhatAHoldHoldsOverHTTP.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestCalDAVHidesTheGuestListFromGuests$' -v

import (
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestCalDAVHidesTheGuestListFromGuests(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	t.Setenv("JWT_SECRET", "caldav-v1327-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	t.Setenv("CSRF_DISABLED", "1")
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	// A second's settling, so a sync token's watermark passes the event's
	// last change after 1.1 s, not five minutes (caldav_report_test.go).
	t.Cleanup(calendarBusiness.SetSyncSettleForTest(time.Second))
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)

	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	cara := seedCalendarPerson(t, env.PG, dg, "Cara")
	anaID, benID, caraID := ana.UserDgraphInfo.Uuid, ben.UserDgraphInfo.Uuid, cara.UserDgraphInfo.Uuid
	// Each one's address as the event writes it (seedCalendarPerson's).
	at := func(name, id string) string { return name + "-" + id[:8] + "@example.test" }
	anaAt, benAt, caraAt := at("ana", anaID), at("ben", benID), at("cara", caraID)
	const doraAt = "dora-v1327@outside.test"

	events := calendarBusiness.Events
	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	end := start.Add(time.Hour)
	listShown := false
	ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Board prep v1327", Notify: "none",
		Start: calendarBusiness.When{At: &start, Zone: "UTC"}, End: calendarBusiness.When{At: &end, Zone: "UTC"},
		Attendees:          []calendarBusiness.GuestInput{{UUID: benID}, {UUID: caraID}, {Email: doraAt, Name: "Dora"}},
		GuestsCanSeeGuests: &listShown})
	if err != nil {
		t.Fatalf("Ana's event: %v", err)
	}

	routes := router.Routes()
	token := func(id uuid.UUID) string {
		t.Helper()
		tok, err := apiTokenBusiness.CreateToken(ctx, "v1327", []string{apiTokenBusiness.ScopeCalendarRead}, 30, id, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return tok.Plaintext
	}
	anaTok, benTok := token(ana.UserPostgresInfo.Id), token(ben.UserPostgresInfo.Id)
	dav := func(tok, method, path, depth, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("v1327", tok)
		if depth != "" {
			req.Header.Set("Depth", depth)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	web := func(id uuid.UUID, method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if id != uuid.Nil {
			s, err := helpers.SignSessionToken(id.String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(&http.Cookie{Name: "Authorization", Value: s})
			req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		}
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	// The event is on Ana's calendar. Ben lays it over his own (he sees it
	// as busy, but an event he's a guest of in full: hiddenFrom); a calendar
	// app reads it in his home, Ana's in hers.
	anaCal, err := events.PersonCalendar(ctx, ben, anaID)
	if err != nil {
		t.Fatal(err)
	}
	// found is the event as a calendar app finds it on Ana's calendar in
	// owner's home: a calendar-query REPORT over its hour answers with it.
	const ns = `xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"`
	query := `<c:calendar-query ` + ns + `><d:prop><d:getetag/><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="` +
		start.Add(-time.Hour).Format("20060102T150405Z") + `" end="` + end.Add(time.Hour).Format("20060102T150405Z") + `"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
	found := func(tok, owner string) (href, report string) {
		t.Helper()
		cal := "/caldav/calendars/" + owner + "/" + anaCal.String() + "/"
		code, out := dav(tok, "REPORT", cal, "1", query)
		if code != http.StatusMultiStatus || !strings.Contains(out, cal+ev.ID+".ics") {
			t.Fatalf("REPORT %s: %d, the event answered: %v", cal, code, strings.Contains(out, ev.ID))
		}
		return cal + ev.ID + ".ics", out
	}

	// lines is an iCalendar text's prop lines, unfolded (RFC 5545 3.1), out
	// of a CalDAV answer's XML, in lower case.
	lines := func(ics, prop string) []string {
		ics = strings.NewReplacer("\r\n ", "", "\r\n\t", "", "\n ", "", "\n\t", "").Replace(html.UnescapeString(ics))
		var out []string
		for _, l := range strings.Split(strings.ToLower(ics), "\n") {
			if l = strings.TrimRight(l, "\r"); strings.HasPrefix(l, prop+";") || strings.HasPrefix(l, prop+":") {
				out = append(out, l)
			}
		}
		return out
	}
	listed := func(attendees []string, addr string) bool {
		for _, l := range attendees {
			if strings.Contains(l, addr) {
				return true
			}
		}
		return false
	}
	// onlyBen: Ana organises, and Ben's own row, with his answer, is the one
	// guest listed.
	onlyBen := func(t *testing.T, what, ics string) {
		t.Helper()
		org, guests := lines(ics, "organizer"), lines(ics, "attendee")
		if len(org) != 1 || !strings.Contains(org[0], anaAt) {
			t.Errorf("%s: the organiser lines %q, want Ana's", what, org)
		}
		if len(guests) != 1 || !listed(guests, benAt) || listed(guests, caraAt) || listed(guests, doraAt) {
			t.Errorf("%s: a guest with the list hidden reads %d guest lines %q, want only his own", what, len(guests), guests)
		} else if !strings.Contains(guests[0], "partstat=") {
			t.Errorf("%s: Ben's own line %q carries no answer (PARTSTAT)", what, guests[0])
		}
	}
	everyone := func(t *testing.T, what, ics string) {
		t.Helper()
		org, guests := lines(ics, "organizer"), lines(ics, "attendee")
		if len(org) != 1 || !strings.Contains(org[0], anaAt) {
			t.Errorf("%s: the organiser lines %q, want Ana's", what, org)
		}
		for _, addr := range []string{benAt, caraAt, doraAt} {
			if !listed(guests, addr) {
				t.Errorf("%s: %s is not among the guests %q", what, addr, guests)
			}
		}
	}

	benHref, benReport := found(benTok, benID)
	t.Run("a guest with the list hidden reads only the organiser and himself over CalDAV", func(t *testing.T) {
		onlyBen(t, "Ben's REPORT", benReport)
		code, ics := dav(benTok, http.MethodGet, benHref, "", "")
		if code != http.StatusOK {
			t.Fatalf("Ben's GET %s: %d", benHref, code)
		}
		onlyBen(t, "Ben's GET", ics)
	})

	t.Run("a guest with the list hidden reads only the organiser and himself in his export and his feed", func(t *testing.T) {
		rec := web(ben.UserPostgresInfo.Id, http.MethodGet, "/calendar/events/export", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("Ben's export: %d", rec.Code)
		}
		onlyBen(t, "Ben's export", rec.Body.String())

		rec = web(ben.UserPostgresInfo.Id, http.MethodPut, "/calendar/calendars/workspace/feed", `{"scope":"full"}`)
		var made struct {
			Data struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &made); rec.Code != http.StatusOK || err != nil || !strings.HasSuffix(made.Data.URL, ".ics") {
			t.Fatalf("Ben's feed of everything: %d", rec.Code)
		}
		link, _ := url.Parse(made.Data.URL)
		rec = web(uuid.Nil, http.MethodGet, link.Path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("Ben's feed: %d", rec.Code)
		}
		onlyBen(t, "Ben's feed", rec.Body.String())
	})

	// etagOf is the getetag a calendar-query REPORT gives the event on Ana's
	// calendar in owner's home.
	etagOf := func(t *testing.T, tok, owner string) string {
		t.Helper()
		cal := "/caldav/calendars/" + owner + "/" + anaCal.String() + "/"
		code, out := dav(tok, "REPORT", cal, "1", query)
		for _, r := range regexp.MustCompile(`(?s)<d:response>.*?</d:response>`).FindAllString(out, -1) {
			if m := regexp.MustCompile(`<d:getetag>([^<]+)</d:getetag>`).FindStringSubmatch(r); m != nil && strings.Contains(r, cal+ev.ID+".ics") {
				return m[1]
			}
		}
		t.Fatalf("REPORT %s: %d, no getetag for the event", cal, code)
		return ""
	}
	// syncedSince is whether a sync-collection REPORT on Ana's calendar in
	// owner's home lists the event as changed since the token (all on ""),
	// and the token it gives back.
	syncedSince := func(t *testing.T, tok, owner, since string) (bool, string) {
		t.Helper()
		cal := "/caldav/calendars/" + owner + "/" + anaCal.String() + "/"
		code, out := dav(tok, "REPORT", cal, "1", `<d:sync-collection `+ns+`><d:sync-token>`+since+`</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`)
		m := regexp.MustCompile(`<d:sync-token>([^<]*)</d:sync-token></d:multistatus>`).FindStringSubmatch(out)
		if code != http.StatusMultiStatus || m == nil {
			t.Fatalf("sync-collection %s since %q: %d", cal, since, code)
		}
		return strings.Contains(out, cal+ev.ID+".ics"), m[1]
	}
	// bensToken is Ben's sync token once its watermark has passed every
	// change so far (the settling second), so only later ones are told.
	bensToken := func(t *testing.T) string {
		t.Helper()
		time.Sleep(1100 * time.Millisecond)
		_, since := syncedSince(t, benTok, benID, "")
		return since
	}
	// moves is that what Ben can see moved his getetag and lists the event
	// in his sync since the token he held before it.
	moves := func(t *testing.T, what string, change func()) {
		t.Helper()
		before, since := etagOf(t, benTok, benID), bensToken(t)
		change()
		if after := etagOf(t, benTok, benID); after == before {
			t.Errorf("%s: Ben's getetag stayed %s", what, after)
		}
		if listed, _ := syncedSince(t, benTok, benID, since); !listed {
			t.Errorf("%s: Ben's sync-collection does not list the event", what)
		}
	}

	t.Run("a hidden guest's answer moves neither a guest's getetag nor his sync, and moves the organiser's getetag", func(t *testing.T) {
		benTag, anaTag, since := etagOf(t, benTok, benID), etagOf(t, anaTok, anaID), bensToken(t)
		if _, err := events.Answer(ctx, cara, ev.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Accepted}); err != nil {
			t.Fatalf("Cara's answer: %v", err)
		}
		if got := etagOf(t, benTok, benID); got != benTag {
			t.Errorf("Ben's getetag moved from %s to %s when Cara, hidden from him, answered", benTag, got)
		}
		if got := etagOf(t, anaTok, anaID); got == anaTag {
			t.Errorf("Ana's getetag stayed %s when Cara answered her event", got)
		}
		if listed, _ := syncedSince(t, benTok, benID, since); listed {
			t.Error("Ben's sync-collection lists the event when only Cara, hidden from him, answered")
		}
	})

	t.Run("what a guest with the list hidden sees still moves his getetag and his sync: the organiser's edit, his own answer", func(t *testing.T) {
		moves(t, "Ana's edit", func() {
			seq, title := ev.Sequence, "Board prep v1327, room 2"
			edited, err := events.Update(ctx, ana, ev.ID, calendarBusiness.EventPatch{Sequence: &seq, Title: &title, Notify: "none"})
			if err != nil {
				t.Fatalf("Ana's edit: %v", err)
			}
			ev = edited
		})
		moves(t, "Ben's own answer", func() {
			if _, err := events.Answer(ctx, ben, ev.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Tentative}); err != nil {
				t.Fatalf("Ben's answer: %v", err)
			}
		})
	})

	t.Run("the organiser reads every guest; with the list shown, so does a guest", func(t *testing.T) {
		anaHref, anaReport := found(anaTok, anaID)
		everyone(t, "Ana's REPORT", anaReport)
		code, ics := dav(anaTok, http.MethodGet, anaHref, "", "")
		if code != http.StatusOK {
			t.Fatalf("Ana's GET %s: %d", anaHref, code)
		}
		everyone(t, "Ana's GET", ics)
		rec := web(ana.UserPostgresInfo.Id, http.MethodGet, "/calendar/events/export", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("Ana's export: %d", rec.Code)
		}
		everyone(t, "Ana's export", rec.Body.String())

		seq, shown := ev.Sequence, true
		if _, err := events.Update(ctx, ana, ev.ID, calendarBusiness.EventPatch{Sequence: &seq, GuestsCanSeeGuests: &shown, Notify: "none"}); err != nil {
			t.Fatalf("showing the list: %v", err)
		}
		code, ics = dav(benTok, http.MethodGet, benHref, "", "")
		if code != http.StatusOK {
			t.Fatalf("Ben's GET with the list shown: %d", code)
		}
		everyone(t, "Ben's GET with the list shown", ics)
	})

	t.Run("with the list shown, another guest's answer moves a guest's getetag and his sync", func(t *testing.T) {
		moves(t, "Cara's answer with the list shown", func() {
			if _, err := events.Answer(ctx, cara, ev.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Declined}); err != nil {
				t.Fatalf("Cara's answer: %v", err)
			}
		})
	})

	// A series writes one VEVENT for its rule (with its skipped dates as
	// EXDATE) and one per changed instance (RECURRENCE-ID): each lists the
	// guests the reader is shown, an instance as much as its series.
	t.Run("a series with the list hidden lists only the guest himself in every VEVENT, a changed instance's too", func(t *testing.T) {
		first := start.Add(26 * time.Hour)
		firstEnd := first.Add(time.Hour)
		weekly, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Weekly v1327", Notify: "none",
			Start: calendarBusiness.When{At: &first, Zone: "UTC"}, End: calendarBusiness.When{At: &firstEnd, Zone: "UTC"},
			Recurrence: &calendarBusiness.Recurrence{Rule: "FREQ=WEEKLY;COUNT=4"},
			Attendees:  []calendarBusiness.GuestInput{{UUID: benID}, {UUID: caraID}}, GuestsCanSeeGuests: &listShown})
		if err != nil {
			t.Fatalf("Ana's series: %v", err)
		}
		week := func(n int) string { return weekly.ID + "_" + first.AddDate(0, 0, 7*n).Format("20060102T150405Z") }
		seq, longer := weekly.Sequence, "Weekly v1327, the long one"
		if _, err := events.Update(ctx, ana, week(1), calendarBusiness.EventPatch{Scope: "this", Sequence: &seq, Title: &longer, Notify: "none"}); err != nil {
			t.Fatalf("changing the second week alone: %v", err)
		}
		if err := events.Delete(ctx, ana, week(2), "this", nil); err != nil {
			t.Fatalf("skipping the third week: %v", err)
		}

		cal := "/caldav/calendars/" + benID + "/" + anaCal.String() + "/"
		href := cal + weekly.ID + ".ics"
		weeks := `<c:calendar-query ` + ns + `><d:prop><d:getetag/><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range start="` +
			first.Add(-time.Hour).Format("20060102T150405Z") + `" end="` + first.AddDate(0, 0, 22).Format("20060102T150405Z") + `"/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`
		code, out := dav(benTok, "REPORT", cal, "1", weeks)
		var report string
		for _, r := range regexp.MustCompile(`(?s)<d:response>.*?</d:response>`).FindAllString(out, -1) {
			if strings.Contains(r, href) {
				report = r
			}
		}
		if code != http.StatusMultiStatus || report == "" {
			t.Fatalf("Ben's REPORT %s: %d, the series answered: %v", cal, code, report != "")
		}
		code, ics := dav(benTok, http.MethodGet, href, "", "")
		if code != http.StatusOK {
			t.Fatalf("Ben's GET %s: %d", href, code)
		}
		for _, read := range []struct{ what, ics string }{{"Ben's REPORT of the series", report}, {"Ben's GET of the series", ics}} {
			if skipped, changed := lines(read.ics, "exdate"), lines(read.ics, "recurrence-id"); len(skipped) == 0 || len(changed) != 1 {
				t.Errorf("%s: EXDATE %q and RECURRENCE-ID %q, want the skipped week and the one changed", read.what, skipped, changed)
			}
			if guests := lines(read.ics, "attendee"); len(guests) != 2 || !listed(guests[:1], benAt) || !listed(guests[1:], benAt) {
				t.Errorf("%s: a guest with the list hidden reads %d guest lines %q, want his own once in each of the two VEVENTs", read.what, len(guests), guests)
			}
		}
	})
}
