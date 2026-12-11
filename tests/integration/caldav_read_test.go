//go:build integration

package integration_test

// gcal-8 H5a: CalDAV read, against real Postgres 12, Dgraph and Redis over
// the real router. A calendar app signs in with Basic (any user name, an API
// token as the password) and sees what the token's member's calendar shows
// them: Ana's token lists her calendars and events and reads each event as
// iCalendar; Ben's calendar, which Ana sees only as busy, answers busy
// blocks with no title, notes or place; Ben's private event never appears;
// Ben's paths are 404 to her; a revoked or wrong token is 401 with a Basic
// challenge, a killed agent's too; a token without calendar:read is 403; a
// deleted event is 404; and the user name reaches no span and no log line.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestCalDAVReadActsAsTheTokensMember$' -v

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	commandAdapter "github.com/akashc777/OneCamp/adapter/Command"
	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	appBusiness "github.com/akashc777/OneCamp/business/App"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	commandBusiness "github.com/akashc777/OneCamp/business/Command"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	"github.com/akashc777/OneCamp/helpers"
	calendarModel "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestCalDAVReadActsAsTheTokensMember(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	t.Setenv("JWT_SECRET", "caldav-h5a-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)

	// Every span and log line the requests make, to find the user name in.
	recorder := tracetest.NewSpanRecorder()
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	var logged bytes.Buffer
	previousLogger := helpers.Logger
	helpers.Logger = slog.New(slog.NewJSONHandler(&logged, nil))
	t.Cleanup(func() { helpers.Logger = previousLogger })

	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	anaID, benID := ana.UserDgraphInfo.Uuid, ben.UserDgraphInfo.Uuid

	events := calendarBusiness.Events
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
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
	const benNotes = "ben salary notes cd8"
	anaOpen := create(false, calendarBusiness.EventInput{Title: "Roadmap cd8", Notes: "ana notes cd8", Start: at(0), End: at(1)})
	anaGone := create(false, calendarBusiness.EventInput{Title: "Dropped cd8", Start: at(2), End: at(3)})
	benOpen := create(true, calendarBusiness.EventInput{Title: "Ben standup cd8", Notes: benNotes, Location: "Room 9 cd8", Start: at(4), End: at(5)})
	benPrivate := create(true, calendarBusiness.EventInput{Title: "Ben dentist cd8", Notes: benNotes, Location: "Clinic cd8", Start: at(6), End: at(7), Visibility: "private"})
	anaCal, err := events.PersonCalendar(ctx, ana, anaID)
	if err != nil {
		t.Fatal(err)
	}
	benCal, err := events.PersonCalendar(ctx, ben, benID)
	if err != nil {
		t.Fatal(err)
	}

	token := func(agent *uuid.UUID, scopes ...string) string {
		t.Helper()
		tok, err := apiTokenBusiness.CreateToken(ctx, "cd8", scopes, 30, ana.UserPostgresInfo.Id, agent, false)
		if err != nil {
			t.Fatalf("a token with %v: %v", scopes, err)
		}
		return tok.Plaintext
	}
	read := apiTokenBusiness.ScopeCalendarRead
	anaTok := token(nil, read)
	noScope := token(nil, apiTokenBusiness.ScopeTasksRead)
	revokedTok, err := apiTokenBusiness.CreateToken(ctx, "cd8", []string{read}, 30, ana.UserPostgresInfo.Id, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := apiTokenBusiness.RevokeToken(ctx, revokedTok.Token.Id, ana.UserPostgresInfo.Id); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	agent := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO ai_agents (id, name, created_by, trigger_type, dm_able, ambient) VALUES ($1, 'Agent', $2, 'mention', true, true)`, agent, ana.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	agentTok := token(&agent, read)

	const user = "ana-cd8-signin@example.test"
	routes := router.Routes()
	dav := func(tok, method, path, depth string) (int, string, http.Header) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(""))
		if tok != "" {
			req.SetBasicAuth(user, tok)
		}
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
	etagIn := func(listing, id string) string {
		m := regexp.MustCompile(regexp.QuoteMeta(id) + `\.ics</d:href>.*?<d:getetag>([^<]+)</d:getetag>`).FindStringSubmatch(listing)
		if m == nil {
			return ""
		}
		return strings.ReplaceAll(m[1], "&#34;", `"`)
	}

	t.Run("discovery: well-known, OPTIONS, root, principal and home", func(t *testing.T) {
		for _, method := range []string{http.MethodGet, "PROPFIND"} {
			if code, _, h := dav("", method, "/.well-known/caldav", ""); code != http.StatusMovedPermanently || h.Get("Location") != "/caldav/" {
				t.Errorf("%s /.well-known/caldav: %d %q", method, code, h.Get("Location"))
			}
		}
		if code, _, h := dav("", http.MethodOptions, "/caldav/", ""); code >= 300 || !strings.Contains(h.Get("DAV"), "calendar-access") {
			t.Errorf("OPTIONS: %d DAV=%q", code, h.Get("DAV"))
		}
		code, out, _ := dav(anaTok, "PROPFIND", "/caldav/", "0")
		if code != http.StatusMultiStatus || !strings.Contains(out, "/caldav/principals/"+anaID+"/") || !strings.Contains(out, `xmlns:d="DAV:"`) {
			t.Fatalf("root: %d %s", code, out)
		}
		code, out, _ = dav(anaTok, "PROPFIND", "/caldav/principals/"+anaID+"/", "0")
		if code != http.StatusMultiStatus || !strings.Contains(out, "<c:calendar-home-set><d:href>"+home+"</d:href>") {
			t.Fatalf("principal: %d %s", code, out)
		}
		code, out, _ = dav(anaTok, "PROPFIND", home, "1")
		if code != http.StatusMultiStatus || !strings.Contains(out, "<d:href>"+anaCalPath+"</d:href>") || !strings.Contains(out, "<c:calendar/>") ||
			!strings.Contains(out, "getctag") || strings.Contains(out, "<d:write") {
			t.Fatalf("home: %d %s", code, out)
		}
	})

	t.Run("Depth 0 and 1 are served, a missing one is 1; infinity is 403 finite-depth, junk is 400", func(t *testing.T) {
		if code, out, _ := dav(anaTok, "PROPFIND", home, ""); code != http.StatusMultiStatus || !strings.Contains(out, "<d:href>"+anaCalPath+"</d:href>") {
			t.Errorf("no Depth: %d %s", code, out)
		}
		if code, out, _ := dav(anaTok, "PROPFIND", home, "infinity"); code != http.StatusForbidden || !strings.Contains(out, "propfind-finite-depth") {
			t.Errorf("Depth infinity: %d %s", code, out)
		}
		for _, junk := range []string{"2", "x"} {
			if code, out, _ := dav(anaTok, "PROPFIND", home, junk); code != http.StatusBadRequest || strings.Contains(out, "Roadmap") {
				t.Errorf("Depth %q: %d %s", junk, code, out)
			}
		}
	})

	t.Run("a calendar Ana subscribes to is not in her home", func(t *testing.T) {
		// As events.Subscribe writes one, without reaching its address.
		link, err := calendarModel.EnsureSyncLink(ctx, uuid.New(), ana.UserPostgresInfo.Id, "ics")
		if err != nil {
			t.Fatal(err)
		}
		sub := uuid.New()
		if err := calendarModel.SubscribedCalendar(ctx, sub, ana.UserPostgresInfo.Id, "Holidays cd8", "", "UTC"); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if added, err := calendarModel.AddSubscription(ctx, calendarModel.Subscription{
			SyncCalendar: calendarModel.SyncCalendar{LinkID: link.ID, RemoteID: "holidays-cd8", Name: "Holidays cd8", CalendarID: &sub},
			PersonID:     ana.UserPostgresInfo.Id, SourceSealed: "sealed", ReadAt: &now}); err != nil || !added {
			t.Fatalf("Ana subscribes: added %v, %v", added, err)
		}
		if listed, err := events.Calendars(ctx, ana); err != nil || !slices.ContainsFunc(listed, func(c calendarBusiness.CalendarView) bool { return c.ID == sub.String() }) {
			t.Fatalf("her calendar list doesn't hold the subscription: %v", err)
		}
		code, out, _ := dav(anaTok, "PROPFIND", home, "1")
		if code != http.StatusMultiStatus || strings.Contains(out, sub.String()) || strings.Contains(out, "Holidays cd8") {
			t.Errorf("the home lists a subscribed calendar: %d %s", code, out)
		}
	})

	t.Run("ctags and etags follow what the iCalendar says", func(t *testing.T) {
		ctagRe := regexp.MustCompile(`getctag>([^<]+)<`)
		ctag := func(step string) string {
			t.Helper()
			_, own, _ := dav(anaTok, "PROPFIND", anaCalPath, "0")
			m := ctagRe.FindStringSubmatch(own)
			_, listing, _ := dav(anaTok, "PROPFIND", home, "1")
			h := regexp.MustCompile(`(?s)<d:href>` + regexp.QuoteMeta(anaCalPath) + `</d:href>.*?getctag>([^<]+)<`).FindStringSubmatch(listing)
			if m == nil || h == nil || m[1] != h[1] {
				t.Fatalf("%s: the calendar's own ctag %v, the home's %v", step, m, h)
			}
			return m[1]
		}
		c0 := ctag("start")
		if again := ctag("again"); again != c0 {
			t.Errorf("nothing changed, the ctag moved: %s -> %s", c0, again)
		}
		review := create(false, calendarBusiness.EventInput{Title: "Review cd8", Start: at(8), End: at(9),
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}}})
		c1 := ctag("add")
		if c1 == c0 {
			t.Error("an added event keeps the ctag")
		}
		_, listing, _ := dav(anaTok, "PROPFIND", anaCalPath, "1")
		e1 := etagIn(listing, review.ID)
		if err := events.Respond(ctx, ben, review.ID, calendarBusiness.Accepted); err != nil {
			t.Fatal(err)
		}
		c2 := ctag("answer")
		_, listing, _ = dav(anaTok, "PROPFIND", anaCalPath, "1")
		e2 := etagIn(listing, review.ID)
		if e1 == "" || e2 == e1 || c2 == c1 {
			t.Errorf("a guest's answer keeps the etag %q -> %q or the ctag %s -> %s", e1, e2, c1, c2)
		}
		code, ics, h := dav(anaTok, http.MethodGet, anaCalPath+review.ID+".ics", "")
		if code != 200 || !strings.Contains(ics, "PARTSTAT=ACCEPTED") || h.Get("ETag") != e2 || strings.Contains(ics, "VALARM") {
			t.Errorf("GET after the answer: %d etag %q (listing %q) %s", code, h.Get("ETag"), e2, ics)
		}
		time.Sleep(1100 * time.Millisecond)
		if _, again, h2 := dav(anaTok, http.MethodGet, anaCalPath+review.ID+".ics", ""); again != ics || h2.Get("ETag") != e2 {
			t.Errorf("one strong etag serves other bytes a second later:\n%s\n%s", ics, again)
		}
		title := "Review moved cd8"
		seq := review.Sequence
		if _, err := events.Update(ctx, ana, review.ID, calendarBusiness.EventPatch{Sequence: &seq, Title: &title}); err != nil {
			t.Fatal(err)
		}
		c3 := ctag("edit")
		if c3 == c2 {
			t.Error("an edit keeps the ctag")
		}
		if err := events.Delete(ctx, ana, review.ID, "all", nil); err != nil {
			t.Fatal(err)
		}
		if c4 := ctag("delete"); c4 == c3 {
			t.Error("a deleted event keeps the ctag")
		}
	})

	t.Run("an app's token is refused on /caldav as /v1 calendar reads refuse it", func(t *testing.T) {
		view, err := commandBusiness.CreateApp(ctx, commandAdapter.CreateAppRequest{Slug: "cd8-app", Name: "CD8 app", Kind: "external"}, ana.UserPostgresInfo.Id)
		if err != nil {
			t.Fatal(err)
		}
		appID := uuid.MustParse(view.ID)
		if _, err := appBusiness.SetAccess(ctx, appID, []string{read}, appBusiness.Audience{}, ""); err != nil {
			t.Fatal(err)
		}
		made, err := appBusiness.MintToken(ctx, appID, "cd8", []string{read}, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{home, anaCalPath, "/caldav/"} {
			if code, out, _ := dav(made.Plaintext, "PROPFIND", p, "1"); code != http.StatusForbidden || !strings.Contains(out, "not_for_apps") {
				t.Errorf("an app's token on %s: %d %s", p, code, out)
			}
		}
	})

	t.Run("Ana's calendar lists her events and each reads as iCalendar with its etag", func(t *testing.T) {
		code, out, _ := dav(anaTok, "PROPFIND", anaCalPath, "1")
		if code != http.StatusMultiStatus || !strings.Contains(out, anaOpen.ID+".ics") || !strings.Contains(out, "text/calendar") {
			t.Fatalf("listing: %d %s", code, out)
		}
		listed := etagIn(out, anaOpen.ID)
		code, ics, h := dav(anaTok, http.MethodGet, anaCalPath+anaOpen.ID+".ics", "")
		if code != 200 || !strings.Contains(ics, "BEGIN:VCALENDAR") || !strings.Contains(ics, "SUMMARY:Roadmap cd8") || !strings.HasPrefix(h.Get("Content-Type"), "text/calendar") {
			t.Fatalf("GET: %d %s", code, ics)
		}
		if h.Get("ETag") == "" || h.Get("ETag") != listed {
			t.Errorf("GET etag %q, listing %q", h.Get("ETag"), listed)
		}
	})

	t.Run("Ben's calendar is busy blocks to Ana, his private event among them, as her grid shows it", func(t *testing.T) {
		code, out, _ := dav(anaTok, "PROPFIND", benCalPath, "1")
		if code != http.StatusMultiStatus || !strings.Contains(out, benOpen.ID+".ics") || !strings.Contains(out, benPrivate.ID+".ics") {
			t.Fatalf("Ben's calendar to Ana: %d %s", code, out)
		}
		code, ics, _ := dav(anaTok, http.MethodGet, benCalPath+benOpen.ID+".ics", "")
		if code != 200 || !strings.Contains(ics, "BEGIN:VEVENT") {
			t.Fatalf("Ben's busy event: %d %s", code, ics)
		}
		code, private, _ := dav(anaTok, http.MethodGet, benCalPath+benPrivate.ID+".ics", "")
		if code != 200 || !strings.Contains(private, "SUMMARY:Busy") || strings.Contains(private, "ATTENDEE") {
			t.Errorf("Ben's private event is a Busy block: %d %s", code, private)
		}
		for _, secret := range []string{"Ben standup cd8", "Ben dentist cd8", benNotes, "Room 9 cd8", "Clinic cd8"} {
			if strings.Contains(out, secret) || strings.Contains(ics, secret) || strings.Contains(private, secret) {
				t.Errorf("Ana's view of Ben's calendar carries %q", secret)
			}
		}
	})

	t.Run("Ben's paths are 404 to Ana, never his names", func(t *testing.T) {
		for _, p := range []string{"/caldav/principals/" + benID + "/", "/caldav/calendars/" + benID + "/",
			"/caldav/calendars/" + benID + "/" + benCal.String() + "/", "/caldav/calendars/" + benID + "/" + benCal.String() + "/" + benOpen.ID + ".ics"} {
			for _, method := range []string{"PROPFIND", http.MethodGet} {
				code, out, _ := dav(anaTok, method, p, "1")
				if code != http.StatusNotFound || strings.Contains(out, "Ben") {
					t.Errorf("%s %s: %d %s", method, p, code, out)
				}
			}
		}
	})

	t.Run("a revoked, wrong or killed agent's token is 401 with a Basic challenge; no calendar:read is 403", func(t *testing.T) {
		if _, err := env.PG.Exec(`UPDATE ai_agents SET is_active = false WHERE id = $1`, agent); err != nil {
			t.Fatal(err)
		}
		for name, tok := range map[string]string{"none": "", "revoked": revokedTok.Plaintext, "wrong": "oc_notatoken", "killed agent": agentTok} {
			code, out, h := dav(tok, "PROPFIND", home, "1")
			if code != http.StatusUnauthorized || h.Get("WWW-Authenticate") != `Basic realm="OneCamp"` || strings.Contains(out, "Roadmap") {
				t.Errorf("%s: %d %q %s", name, code, h.Get("WWW-Authenticate"), out)
			}
		}
		if code, out, _ := dav(noScope, "PROPFIND", home, "1"); code != http.StatusForbidden || strings.Contains(out, "Roadmap") {
			t.Errorf("no calendar:read: %d %s", code, out)
		}
	})

	t.Run("a deleted event is 404 and leaves the listing", func(t *testing.T) {
		if err := events.Delete(ctx, ana, anaGone.ID, "all", nil); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := dav(anaTok, http.MethodGet, anaCalPath+anaGone.ID+".ics", ""); code != http.StatusNotFound {
			t.Errorf("deleted event: %d", code)
		}
		if _, out, _ := dav(anaTok, "PROPFIND", anaCalPath, "1"); strings.Contains(out, anaGone.ID) {
			t.Errorf("the listing keeps a deleted event: %s", out)
		}
	})

	t.Run("the user name and the token reach no span and no log line", func(t *testing.T) {
		for _, s := range recorder.Ended() {
			seen := s.Name() + fmt.Sprint(s.Attributes()) + fmt.Sprint(s.Events()) + s.Status().Description
			for _, secret := range []string{user, anaTok, revokedTok.Plaintext} {
				if strings.Contains(seen, secret) {
					t.Errorf("span %q carries %q", s.Name(), secret)
				}
			}
		}
		for _, secret := range []string{user, anaTok} {
			if strings.Contains(logged.String(), secret) {
				t.Errorf("a log line carries %q", secret)
			}
		}
		if len(recorder.Ended()) == 0 {
			t.Error("no span was recorded: the check saw nothing")
		}
	})
}
