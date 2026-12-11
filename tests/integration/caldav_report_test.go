//go:build integration

package integration_test

// CalDAV reports (gcal-8 H5b) on the real database: with Ana's API token, a
// calendar app keeps in step with her calendar without re-reading every
// event. calendar-query picks what overlaps a range, a series included;
// calendar-multiget answers her shown events and 404s every other href with
// no fields; sync-collection tells exactly what changed and what left since
// its token, and refuses (403 valid-sync-token) a token whose delta it can't
// prove complete: an event that left without a tombstone, another calendar's
// token, another person's. An app's token is refused.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestCalDAVReportsKeepAnAppInStep$' -v

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	commandAdapter "github.com/akashc777/OneCamp/adapter/Command"
	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	appBusiness "github.com/akashc777/OneCamp/business/App"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	commandBusiness "github.com/akashc777/OneCamp/business/Command"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestCalDAVReportsKeepAnAppInStep(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	t.Setenv("JWT_SECRET", "caldav-h5b-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)
	// A second's settling, so the sync legs sleep 1.1 s, not five minutes.
	t.Cleanup(calendarBusiness.SetSyncSettleForTest(time.Second))

	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	anaID, benID := ana.UserDgraphInfo.Uuid, ben.UserDgraphInfo.Uuid
	events := calendarBusiness.Events
	start := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
	at := func(h int) calendarBusiness.When {
		x := start.Add(time.Duration(h) * time.Hour)
		return calendarBusiness.When{At: &x, Zone: "UTC"}
	}
	create := func(bens bool, in calendarBusiness.EventInput) *calendarBusiness.Event {
		t.Helper()
		person := ana
		if bens {
			person = ben
		}
		e, err := events.Create(ctx, person, in)
		if err != nil {
			t.Fatalf("%s: %v", in.Title, err)
		}
		return e
	}
	inRange := create(false, calendarBusiness.EventInput{Title: "Kickoff r5b", Start: at(0), End: at(1)})
	later := create(false, calendarBusiness.EventInput{Title: "Retro r5b", Start: at(30), End: at(31)})
	daily := create(false, calendarBusiness.EventInput{Title: "Daily r5b", Start: at(-72), End: at(-71), Recurrence: &calendarBusiness.Recurrence{Rule: "FREQ=DAILY"}})
	benOpen := create(true, calendarBusiness.EventInput{Title: "Ben secret r5b", Start: at(0), End: at(1)})
	anaCal, err := events.PersonCalendar(ctx, ana, anaID)
	if err != nil {
		t.Fatal(err)
	}
	benCal, err := events.PersonCalendar(ctx, ben, benID)
	if err != nil {
		t.Fatal(err)
	}
	token := func(who uuid.UUID) string {
		t.Helper()
		tok, err := apiTokenBusiness.CreateToken(ctx, "r5b", []string{apiTokenBusiness.ScopeCalendarRead}, 30, who, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return tok.Plaintext
	}
	anaTok, benTok := token(ana.UserPostgresInfo.Id), token(ben.UserPostgresInfo.Id)

	routes := router.Routes()
	dav := func(tok, method, path, depth, body string) (int, string, http.Header) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("r5b", tok)
		if depth != "" {
			req.Header.Set("Depth", depth)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), rec.Header()
	}
	home := "/caldav/calendars/" + anaID + "/"
	anaCalPath := home + anaCal.String() + "/"
	benCalPath := home + benCal.String() + "/"
	item := func(cal, id string) string { return cal + id + ".ics" }
	const ns = `xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"`
	responses := func(out string) []string {
		return regexp.MustCompile(`<d:response>.*?</d:response>`).FindAllString(out, -1)
	}
	syncOf := func(tok, path, since string) (int, string, string) {
		t.Helper()
		code, out, _ := dav(tok, "REPORT", path, "1", `<d:sync-collection `+ns+`><d:sync-token>`+since+`</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/><c:calendar-data/></d:prop></d:sync-collection>`)
		m := regexp.MustCompile(`<d:sync-token>([^<]*)</d:sync-token></d:multistatus>`).FindStringSubmatch(out)
		if m == nil {
			return code, out, ""
		}
		return code, out, m[1]
	}

	t.Run("OPTIONS and a calendar's PROPFIND name the reports", func(t *testing.T) {
		if code, _, h := dav("", http.MethodOptions, anaCalPath, "", ""); code >= 300 || !strings.Contains(h.Get("Allow"), "REPORT") {
			t.Errorf("OPTIONS: %d %q", code, h.Get("Allow"))
		}
		code, out, _ := dav(anaTok, "PROPFIND", anaCalPath, "0", `<d:propfind `+ns+`><d:prop><d:supported-report-set/><d:sync-token/></d:prop></d:propfind>`)
		for _, want := range []string{"<c:calendar-query/>", "<c:calendar-multiget/>", "<d:sync-collection/>", "<d:sync-token>urn:"} {
			if code != http.StatusMultiStatus || !strings.Contains(out, want) {
				t.Errorf("PROPFIND lacks %s: %d %s", want, code, out)
			}
		}
		if code, _, _ := dav(anaTok, "REPORT", home, "1", `<d:sync-collection `+ns+`><d:sync-token/></d:sync-collection>`); code != http.StatusMethodNotAllowed {
			t.Errorf("REPORT on the home: %d", code)
		}
	})

	t.Run("calendar-query picks what overlaps the range, a series included", func(t *testing.T) {
		rng := `start="` + start.Add(-time.Hour).Format("20060102T150405Z") + `" end="` + start.Add(2*time.Hour).Format("20060102T150405Z") + `"`
		code, out, _ := dav(anaTok, "REPORT", anaCalPath, "1", `<c:calendar-query `+ns+`><d:prop><d:getetag/><c:calendar-data/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:time-range `+rng+`/></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`)
		if code != http.StatusMultiStatus || len(responses(out)) != 2 || !strings.Contains(out, item(anaCalPath, inRange.ID)) || !strings.Contains(out, item(anaCalPath, daily.ID)) || strings.Contains(out, later.ID) {
			t.Fatalf("the range picked: %d %s", code, out)
		}
		// The same bytes and etag as GET.
		_, ics, h := dav(anaTok, http.MethodGet, item(anaCalPath, inRange.ID), "", "")
		data := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(inRange.ID) + `\.ics</d:href>.*?<c:calendar-data>(.*?)</c:calendar-data>`).FindStringSubmatch(out)
		if !strings.Contains(out, "<d:getetag>"+strings.ReplaceAll(h.Get("ETag"), `"`, "&#34;")+"</d:getetag>") || data == nil || html.UnescapeString(data[1]) != ics {
			t.Errorf("calendar-data differs from GET's")
		}
		code, out, _ = dav(anaTok, "REPORT", anaCalPath, "1", `<c:calendar-query `+ns+`><d:prop><d:getetag/></d:prop><c:filter><c:comp-filter name="VCALENDAR"><c:comp-filter name="VEVENT"><c:prop-filter name="SUMMARY"><c:text-match>Kickoff</c:text-match></c:prop-filter></c:comp-filter></c:comp-filter></c:filter></c:calendar-query>`)
		if code != http.StatusForbidden || !strings.Contains(out, "supported-filter") || strings.Contains(out, inRange.ID) {
			t.Errorf("a text-match: %d %s", code, out)
		}
	})

	t.Run("calendar-multiget answers her shown events and 404s every other href with no fields", func(t *testing.T) {
		hrefs := []string{item(anaCalPath, inRange.ID), item(anaCalPath, benOpen.ID), "/caldav/calendars/" + benID + "/" + benCal.String() + "/" + benOpen.ID + ".ics", item(anaCalPath, uuid.NewString())}
		body := `<c:calendar-multiget ` + ns + `><d:prop><d:getetag/><c:calendar-data/></d:prop>`
		for _, h := range hrefs {
			body += "<d:href>" + h + "</d:href>"
		}
		code, out, _ := dav(anaTok, "REPORT", anaCalPath, "1", body+`</c:calendar-multiget>`)
		rs := responses(out)
		if code != http.StatusMultiStatus || len(rs) != 4 || !strings.Contains(rs[0], "Kickoff r5b") || !strings.Contains(rs[0], "200 OK") {
			t.Fatalf("multiget: %d %s", code, out)
		}
		for _, r := range rs[1:] {
			if !strings.Contains(r, "<d:status>HTTP/1.1 404 Not Found</d:status>") || strings.Contains(r, "getetag") || strings.Contains(r, "BEGIN:") {
				t.Errorf("an href not hers answered: %s", r)
			}
		}
		if strings.Contains(out, "Ben secret") {
			t.Errorf("Ben's event leaked: %s", out)
		}

		// A body as full of absolute hrefs as the route's 64 KiB admits names
		// more than one multiget may: 507, never a 400 for its size.
		const tail = `</c:calendar-multiget>`
		var full strings.Builder
		full.WriteString(`<c:calendar-multiget ` + ns + `><d:prop><d:getetag/></d:prop>`)
		n := 0
		for {
			h := "\n  <d:href>" + item(anaCalPath, uuid.NewString()) + "</d:href>"
			if full.Len()+len(h)+len(tail) > 64<<10 {
				break
			}
			full.WriteString(h)
			n++
		}
		full.WriteString(tail)
		if code, out, _ := dav(anaTok, "REPORT", anaCalPath, "1", full.String()); code != http.StatusInsufficientStorage || !strings.Contains(out, "number-of-matches-within-limits") {
			t.Errorf("a full body of %d hrefs: %d, want 507", n, code)
		}
	})

	t.Run("sync-collection tells what changed and what left, and refuses what it can't prove", func(t *testing.T) {
		benGone := create(true, calendarBusiness.EventInput{Title: "Ben gone r5b", Start: at(2), End: at(3)})
		time.Sleep(1100 * time.Millisecond) // past the settling time
		code, out, first := syncOf(anaTok, anaCalPath, "")
		if code != http.StatusMultiStatus || first == "" || len(responses(out)) != 3 {
			t.Fatalf("the initial sync: %d %s", code, out)
		}
		added := create(false, calendarBusiness.EventInput{Title: "Added r5b", Start: at(5), End: at(6)})
		title := "Kickoff moved r5b"
		seq := inRange.Sequence
		if _, err := events.Update(ctx, ana, inRange.ID, calendarBusiness.EventPatch{Sequence: &seq, Title: &title}); err != nil {
			t.Fatal(err)
		}
		if err := events.Delete(ctx, ana, later.ID, "all", nil); err != nil {
			t.Fatal(err)
		}
		// A delete on another calendar is no part of hers.
		if err := events.Delete(ctx, ben, benGone.ID, "all", nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
		code, out, second := syncOf(anaTok, anaCalPath, first)
		rs := responses(out)
		if code != http.StatusMultiStatus || len(rs) != 3 || second == "" || second == first || strings.Contains(out, benGone.ID) {
			t.Fatalf("the delta: %d %d entries %s", code, len(rs), out)
		}
		for _, r := range rs {
			switch {
			case strings.Contains(r, added.ID), strings.Contains(r, inRange.ID):
				if !strings.Contains(r, "200 OK") || !strings.Contains(r, "BEGIN:VCALENDAR") {
					t.Errorf("a change: %s", r)
				}
			case strings.Contains(r, later.ID):
				if r != "<d:response><d:href>"+item(anaCalPath, later.ID)+"</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>" {
					t.Errorf("the deleted event: %s", r)
				}
			default:
				t.Errorf("an entry that didn't change: %s", r)
			}
		}
		if code, out, again := syncOf(anaTok, anaCalPath, second); code != http.StatusMultiStatus || len(responses(out)) != 0 || again != second {
			t.Errorf("an unchanged calendar: %d %s %q", code, out, again)
		}

		// A guest's answer moves the sync: Ben answers on Ana's event, and her
		// next sync tells exactly that event with a new etag, then nothing.
		etagOf := func(out string) string {
			if m := regexp.MustCompile(`<d:getetag>([^<]*)</d:getetag>`).FindStringSubmatch(out); m != nil {
				return m[1]
			}
			return ""
		}
		review := create(false, calendarBusiness.EventInput{Title: "Review r5b", Start: at(8), End: at(9),
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}}})
		time.Sleep(1100 * time.Millisecond)
		code, out, asked := syncOf(anaTok, anaCalPath, second)
		if rs := responses(out); code != http.StatusMultiStatus || len(rs) != 1 || !strings.Contains(rs[0], review.ID) || etagOf(out) == "" {
			t.Fatalf("the event Ben is asked to: %d %s", code, out)
		}
		before := etagOf(out)
		if err := events.Respond(ctx, ben, review.ID, calendarBusiness.Accepted); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
		code, out, answered := syncOf(anaTok, anaCalPath, asked)
		if rs := responses(out); code != http.StatusMultiStatus || len(rs) != 1 || !strings.Contains(rs[0], review.ID) || !strings.Contains(rs[0], "200 OK") || etagOf(out) == before {
			t.Errorf("Ben's answer: %d %s", code, out)
		}
		if code, out, again := syncOf(anaTok, anaCalPath, answered); code != http.StatusMultiStatus || len(responses(out)) != 0 || again != answered {
			t.Errorf("after Ben's answer, an unchanged calendar: %d %s %q", code, out, again)
		}

		// Another calendar's token, and another person's on the same calendar.
		_, _, bens := syncOf(anaTok, benCalPath, "")
		if code, out, _ := syncOf(anaTok, anaCalPath, bens); code != http.StatusForbidden || !strings.Contains(out, "valid-sync-token") {
			t.Errorf("another calendar's token: %d %s", code, out)
		}
		_, _, bensOwn := syncOf(benTok, "/caldav/calendars/"+benID+"/"+benCal.String()+"/", "")
		if bensOwn == "" {
			t.Fatal("Ben's own sync gave no token")
		}
		if code, out, _ := syncOf(anaTok, benCalPath, bensOwn); code != http.StatusForbidden || !strings.Contains(out, "valid-sync-token") || strings.Contains(out, "Ben secret") {
			t.Errorf("Ben's token used by Ana: %d %s", code, out)
		}
		for _, junk := range []string{"urn:onecamp:caldav:sync:1:00", "http://example.test/x"} {
			if code, _, _ := syncOf(anaTok, anaCalPath, junk); code != http.StatusForbidden {
				t.Errorf("token %q: %d", junk, code)
			}
		}

		// An event leaves without a tombstone (moved off her calendar): the
		// delta can't be proven, so the app is sent to a full resync.
		if _, err := env.PG.Exec(`UPDATE events SET calendar_id = $1 WHERE id = $2`, benCal, added.ID); err != nil {
			t.Fatal(err)
		}
		if code, out, _ := syncOf(anaTok, anaCalPath, second); code != http.StatusForbidden || !strings.Contains(out, "<d:valid-sync-token/>") {
			t.Errorf("a leave without a tombstone: %d %s", code, out)
		}

		// An event sent while younger than the settling time, then moved off
		// without a tombstone: a full resync (403) or a 404 for it, never a
		// 207 that keeps it on the phone.
		young := create(false, calendarBusiness.EventInput{Title: "Young r5b", Start: at(12), End: at(13)})
		code, out, fresh := syncOf(anaTok, anaCalPath, "")
		if code != http.StatusMultiStatus || fresh == "" || !strings.Contains(out, young.ID) {
			t.Fatalf("a sync just after a create: %d %s", code, out)
		}
		if _, err := env.PG.Exec(`UPDATE events SET calendar_id = $1 WHERE id = $2`, benCal, young.ID); err != nil {
			t.Fatal(err)
		}
		code, out, _ = syncOf(anaTok, anaCalPath, fresh)
		if code != http.StatusForbidden && !strings.Contains(out, item(anaCalPath, young.ID)+"</d:href><d:status>HTTP/1.1 404 Not Found") {
			t.Errorf("an event sent young left without a tombstone: %d %s", code, out)
		}
	})

	t.Run("an app's token is refused on REPORT", func(t *testing.T) {
		view, err := commandBusiness.CreateApp(ctx, commandAdapter.CreateAppRequest{Slug: "r5b-app", Name: "R5B app", Kind: "external"}, ana.UserPostgresInfo.Id)
		if err != nil {
			t.Fatal(err)
		}
		appID := uuid.MustParse(view.ID)
		if _, err := appBusiness.SetAccess(ctx, appID, []string{apiTokenBusiness.ScopeCalendarRead}, appBusiness.Audience{}, ""); err != nil {
			t.Fatal(err)
		}
		made, err := appBusiness.MintToken(ctx, appID, "r5b", []string{apiTokenBusiness.ScopeCalendarRead}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if code, out, _ := syncOf(made.Plaintext, anaCalPath, ""); code != http.StatusForbidden || !strings.Contains(out, "not_for_apps") {
			t.Errorf("an app's token: %d %s", code, out)
		}
	})
}
