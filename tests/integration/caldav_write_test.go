//go:build integration

package integration_test

// CalDAV write (gcal-8 H6): a calendar app adds, edits and deletes OneCamp
// events with PUT and DELETE, on the real database, through the router.

import (
	"context"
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
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestCalDAVWritesKeepTheAppAndOneCampInStep(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	t.Setenv("JWT_SECRET", "caldav-h6-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)

	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	ben := seedCalendarPerson(t, env.PG, dg, "Ben")
	anaID, benID := ana.UserDgraphInfo.Uuid, ben.UserDgraphInfo.Uuid
	events := calendarBusiness.Events
	start := time.Now().UTC().Add(96 * time.Hour).Truncate(time.Hour)
	stamp := func(h int) string { return start.Add(time.Duration(h) * time.Hour).Format("20060102T150405Z") }
	anaCal, err := events.PersonCalendar(ctx, ana, anaID)
	if err != nil {
		t.Fatal(err)
	}
	benCal, err := events.PersonCalendar(ctx, ben, benID)
	if err != nil {
		t.Fatal(err)
	}
	token := func(who uuid.UUID, scopes ...string) string {
		t.Helper()
		tok, err := apiTokenBusiness.CreateToken(ctx, "w6", scopes, 30, who, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		return tok.Plaintext
	}
	rw := []string{apiTokenBusiness.ScopeCalendarRead, apiTokenBusiness.ScopeCalendarWrite}
	anaTok, benTok := token(ana.UserPostgresInfo.Id, rw...), token(ben.UserPostgresInfo.Id, rw...)
	anaRead := token(ana.UserPostgresInfo.Id, apiTokenBusiness.ScopeCalendarRead)

	routes := router.Routes()
	dav := func(tok, method, path, body string, h map[string]string) (int, string, http.Header) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetBasicAuth("w6", tok)
		for k, v := range h {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), rec.Header()
	}
	const ns = `xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"`
	vevent := func(uid, title string, h int, extra ...string) string {
		return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//w6//EN\r\nBEGIN:VEVENT\r\nUID:" + uid +
			"\r\nDTSTAMP:" + stamp(0) + "\r\nDTSTART:" + stamp(h) + "\r\nDTEND:" + stamp(h+1) +
			"\r\nSUMMARY:" + title + "\r\n" + strings.Join(extra, "") + "END:VEVENT\r\nEND:VCALENDAR\r\n"
	}
	anaHome := "/caldav/calendars/" + anaID + "/"
	anaCalPath := anaHome + anaCal.String() + "/"
	benHome := "/caldav/calendars/" + benID + "/"
	row := func(id uuid.UUID) (title string, deleted bool) {
		t.Helper()
		var del *time.Time
		if err := env.PG.QueryRow(`SELECT title, deleted_at FROM events WHERE id = $1`, id).Scan(&title, &del); err != nil {
			t.Fatal(err)
		}
		return title, del != nil
	}
	searchQueued := func() (n int) {
		t.Helper()
		// The entries are asked for by the events' sink (announce), which
		// runs in the background: settled first.
		if running := helpers.SettleBackground(30 * time.Second); len(running) > 0 {
			t.Fatalf("still running: %v", running)
		}
		if err := env.PG.QueryRow(`SELECT count(*) FROM outbox WHERE topic = 'calendar.search'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	syncOf := func(tok, path, since string) (string, string) {
		t.Helper()
		_, out, _ := dav(tok, "REPORT", path, `<d:sync-collection `+ns+`><d:sync-token>`+since+`</d:sync-token><d:sync-level>1</d:sync-level><d:prop><d:getetag/></d:prop></d:sync-collection>`, map[string]string{"Depth": "1"})
		m := regexp.MustCompile(`<d:sync-token>([^<]*)</d:sync-token></d:multistatus>`).FindStringSubmatch(out)
		if m == nil {
			return out, ""
		}
		return out, m[1]
	}

	// The app's own name: Apple's upper-case UUID.
	name := strings.ToUpper(uuid.NewString())
	href := anaCalPath + name + ".ics"
	var made uuid.UUID
	var etag string

	t.Run("a PUT creates at the app's href, served there and never under its id", func(t *testing.T) {
		code, out, h := dav(anaTok, http.MethodPut, href, vevent("w6-standup@app", "Standup w6", 0), map[string]string{"If-None-Match": "*", "Content-Type": "text/calendar"})
		etag = h.Get("ETag")
		if code != http.StatusCreated || etag == "" {
			t.Fatalf("PUT create: %d %q %s", code, etag, out)
		}
		if err := env.PG.QueryRow(`SELECT id FROM events WHERE dav_name = $1 AND deleted_at IS NULL`, name).Scan(&made); err != nil {
			t.Fatalf("no row named %s: %v", name, err)
		}
		code, ics, gh := dav(anaTok, http.MethodGet, href, "", nil)
		if code != http.StatusOK || !strings.Contains(ics, "SUMMARY:Standup w6") || !strings.Contains(ics, "UID:w6-standup@app") || gh.Get("ETag") != etag {
			t.Errorf("GET at the app's href: %d %q %.300s", code, gh.Get("ETag"), ics)
		}
		_, listing, _ := dav(anaTok, "PROPFIND", anaCalPath, `<d:propfind `+ns+`><d:prop><d:getetag/></d:prop></d:propfind>`, map[string]string{"Depth": "1"})
		if strings.Count(listing, name+".ics") != 1 || strings.Contains(listing, made.String()) {
			t.Errorf("PROPFIND lists the app's href once and never the id: %.600s", listing)
		}
		synced, _ := syncOf(anaTok, anaCalPath, "")
		if strings.Count(synced, name+".ics") != 1 || strings.Contains(synced, made.String()) {
			t.Errorf("sync-collection lists the app's href once and never the id: %.600s", synced)
		}
		if code, _, _ := dav(anaTok, http.MethodPut, href, vevent("w6-standup@app", "Again", 0), map[string]string{"If-None-Match": "*"}); code != http.StatusPreconditionFailed {
			t.Errorf("If-None-Match: * on an existing href: %d", code)
		}
		if title, _ := row(made); title != "Standup w6" {
			t.Errorf("a 412 wrote: %q", title)
		}
	})

	t.Run("a PUT edit needs the current etag and writes the outbox", func(t *testing.T) {
		if made == uuid.Nil {
			t.Skip("no create")
		}
		before := searchQueued()
		code, out, h := dav(anaTok, http.MethodPut, href, vevent("w6-standup@app", "Standup moved w6", 2), map[string]string{"If-Match": etag})
		if code != http.StatusNoContent || h.Get("ETag") == "" || h.Get("ETag") == etag {
			t.Fatalf("PUT edit: %d %q %s", code, h.Get("ETag"), out)
		}
		if title, _ := row(made); title != "Standup moved w6" {
			t.Errorf("the row after an edit: %q", title)
		}
		if after := searchQueued(); after <= before {
			t.Errorf("no search outbox entry for the edit: %d -> %d", before, after)
		}
		if code, _, _ := dav(anaTok, http.MethodPut, href, vevent("w6-standup@app", "Stale w6", 3), map[string]string{"If-Match": etag}); code != http.StatusPreconditionFailed {
			t.Errorf("a stale If-Match: %d", code)
		}
		if title, _ := row(made); title != "Standup moved w6" {
			t.Errorf("a 412 wrote: %q", title)
		}
		if code, out, _ := dav(anaTok, http.MethodPut, href, vevent("another-uid", "Other w6", 2), nil); code != http.StatusForbidden || !strings.Contains(out, "no-uid-conflict") {
			t.Errorf("an edit with another UID: %d %s", code, out)
		}
		if code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+"SECOND.ics", vevent("w6-standup@app", "Twin w6", 2), nil); code != http.StatusForbidden || !strings.Contains(out, "no-uid-conflict") || !strings.Contains(out, name) {
			t.Errorf("a create with a UID under another href: %d %s", code, out)
		}
		if code, _, _ := dav(anaTok, http.MethodPut, anaCalPath+"two.ics", strings.Replace(vevent("a", "A", 0), "END:VCALENDAR", strings.TrimPrefix(strings.TrimSuffix(vevent("b", "B", 0), "END:VCALENDAR\r\n"), "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//w6//EN\r\n")+"END:VCALENDAR", 1), nil); code != http.StatusForbidden {
			t.Errorf("two UIDs in one PUT: %d", code)
		}
		if code, _, _ := dav(anaTok, http.MethodPut, anaCalPath+strings.Repeat("x", 256)+".ics", vevent("long", "Long", 0), nil); code != http.StatusBadRequest {
			t.Errorf("a name over 255 bytes: %d", code)
		}
	})

	t.Run("a guest's PUT changes their answer and nothing else", func(t *testing.T) {
		review, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Review w6",
			Start: calendarBusiness.When{At: ptrTime(start.Add(5 * time.Hour)), Zone: "UTC"}, End: calendarBusiness.When{At: ptrTime(start.Add(6 * time.Hour)), Zone: "UTC"},
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}}})
		if err != nil {
			t.Fatal(err)
		}
		at := benHome + anaCal.String() + "/" + review.ID + ".ics"
		code, ics, h := dav(benTok, http.MethodGet, at, "", nil)
		if code != http.StatusOK || !strings.Contains(ics, "PARTSTAT=NEEDS-ACTION") {
			t.Fatalf("the guest's GET: %d %.400s", code, ics)
		}
		answered := regexp.MustCompile(`(ATTENDEE[^\r\n]*?)PARTSTAT=NEEDS-ACTION`).ReplaceAllString(ics, "${1}PARTSTAT=ACCEPTED")
		retitled := strings.Replace(ics, "SUMMARY:Review w6", "SUMMARY:Hijacked w6", 1)
		if code, out, _ := dav(benTok, http.MethodPut, at, retitled, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusForbidden || !strings.Contains(out, "need-privileges") {
			t.Errorf("a guest's retitle: %d %s", code, out)
		}
		if title, _ := row(uuid.MustParse(review.ID)); title != "Review w6" {
			t.Errorf("a guest's retitle wrote: %q", title)
		}
		if code, out, _ := dav(benTok, http.MethodPut, at, answered, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Errorf("a guest's answer: %d %s", code, out)
		}
		var response string
		if err := env.PG.QueryRow(`SELECT response FROM event_attendees WHERE event_id = $1 AND user_id = $2`, review.ID, ben.UserPostgresInfo.Id).Scan(&response); err != nil || response != string(calendarBusiness.Accepted) {
			t.Errorf("the guest's answer recorded: %q %v", response, err)
		}
	})

	t.Run("an organiser's PUT adds and removes guests, told once", func(t *testing.T) {
		cara := seedCalendarPerson(t, env.PG, dg, "Cara")
		plan, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Plan w6",
			Start: calendarBusiness.When{At: ptrTime(start.Add(7 * time.Hour)), Zone: "UTC"}, End: calendarBusiness.When{At: ptrTime(start.Add(8 * time.Hour)), Zone: "UTC"},
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}}})
		if err != nil {
			t.Fatal(err)
		}
		at := anaCalPath + plan.ID + ".ics"
		code, ics, h := dav(anaTok, http.MethodGet, at, "", nil)
		if code != http.StatusOK || !strings.Contains(ics, "ATTENDEE") {
			t.Fatalf("the organiser's GET: %d %.400s", code, ics)
		}
		if running := helpers.SettleBackground(30 * time.Second); len(running) > 0 {
			t.Fatalf("still running: %v", running)
		}
		since := time.Now()
		// Ben off (every ATTENDEE, folded lines and all), Cara on by address.
		swapped := regexp.MustCompile(`\r\nATTENDEE[^\r\n]*(?:\r\n [^\r\n]*)*`).ReplaceAllString(ics, "")
		swapped = strings.Replace(swapped, "END:VEVENT", "ATTENDEE;CN=Cara:mailto:"+cara.UserPostgresInfo.EmailID+"\r\nEND:VEVENT", 1)
		if code, out, _ := dav(anaTok, http.MethodPut, at, swapped, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("the organiser's guest change: %d %s", code, out)
		}
		var onBen, onCara, all int
		if err := env.PG.QueryRow(`SELECT count(*) FILTER (WHERE user_id = $2), count(*) FILTER (WHERE user_id = $3), count(*) FROM event_attendees WHERE event_id = $1`,
			plan.ID, ben.UserPostgresInfo.Id, cara.UserPostgresInfo.Id).Scan(&onBen, &onCara, &all); err != nil || onBen != 0 || onCara != 1 || all != 1 {
			t.Errorf("the guests stored: ben %d cara %d all %d %v", onBen, onCara, all, err)
		}
		if running := helpers.SettleBackground(30 * time.Second); len(running) > 0 {
			t.Fatalf("still running: %v", running)
		}
		// One tell: Cara invited once, Ben told once he's off it.
		rows, err := env.PG.Query(`SELECT user_uuid::text, count(*) FROM resource_notices WHERE resource_uuid = $1 AND created_at >= $2 GROUP BY 1`, plan.ID, since)
		if err != nil {
			t.Fatal(err)
		}
		told := map[string]int{}
		for rows.Next() {
			var who string
			var n int
			if err := rows.Scan(&who, &n); err != nil {
				t.Fatal(err)
			}
			told[who] = n
		}
		_ = rows.Close()
		if told[cara.UserDgraphInfo.Uuid] != 1 || told[benID] != 1 || len(told) != 2 {
			t.Errorf("told: %v", told)
		}
		var invites int
		if err := env.PG.QueryRow(`SELECT count(*) FROM notification_email_queue WHERE user_id = $1 AND event_type = 'calendar.invited'`, cara.UserPostgresInfo.Id).Scan(&invites); err != nil || invites > 1 {
			t.Errorf("Cara's invitations emailed: %d %v", invites, err)
		}
	})

	t.Run("a read token may not write, and an app's token is refused", func(t *testing.T) {
		if code, _, _ := dav(anaRead, http.MethodPut, anaCalPath+"READ.ics", vevent("read-w6", "Read w6", 0), nil); code != http.StatusForbidden {
			t.Errorf("a read token's PUT: %d", code)
		}
		if code, _, _ := dav(anaRead, http.MethodDelete, href, "", nil); code != http.StatusForbidden {
			t.Errorf("a read token's DELETE: %d", code)
		}
		privileges := func(tok string) string {
			_, out, _ := dav(tok, "PROPFIND", anaCalPath, `<d:propfind `+ns+`><d:prop><d:current-user-privilege-set/></d:prop></d:propfind>`, map[string]string{"Depth": "0"})
			return out
		}
		if out := privileges(anaRead); !strings.Contains(out, "<d:read/>") || strings.Contains(out, "write-content") {
			t.Errorf("a read token's privileges: %.400s", out)
		}
		if out := privileges(anaTok); !strings.Contains(out, "<d:write-content/>") || !strings.Contains(out, "<d:bind/>") {
			t.Errorf("a write token's privileges: %.400s", out)
		}
		view, err := commandBusiness.CreateApp(ctx, commandAdapter.CreateAppRequest{Slug: "w6-app", Name: "W6 app", Kind: "external"}, ana.UserPostgresInfo.Id)
		if err != nil {
			t.Fatal(err)
		}
		appID := uuid.MustParse(view.ID)
		if _, err := appBusiness.SetAccess(ctx, appID, rw, appBusiness.Audience{}, ""); err != nil {
			t.Fatal(err)
		}
		minted, err := appBusiness.MintToken(ctx, appID, "w6", rw, 0)
		if err != nil {
			t.Fatal(err)
		}
		if code, out, _ := dav(minted.Plaintext, http.MethodPut, anaCalPath+"APP.ics", vevent("app-w6", "App w6", 0), nil); code != http.StatusForbidden || !strings.Contains(out, "not_for_apps") {
			t.Errorf("an app's PUT: %d %s", code, out)
		}
		code, _, h := dav("", http.MethodOptions, anaCalPath, "", nil)
		if code >= 300 || !strings.Contains(h.Get("Allow"), "PUT") || !strings.Contains(h.Get("Allow"), "DELETE") || strings.Contains(h.Get("DAV"), "auto-schedule") {
			t.Errorf("OPTIONS: %d %q %q", code, h.Get("Allow"), h.Get("DAV"))
		}
	})

	t.Run("another person's href is refused and nothing changes", func(t *testing.T) {
		secret, err := events.Create(ctx, ben, calendarBusiness.EventInput{Title: "Ben secret w6",
			Start: calendarBusiness.When{At: ptrTime(start.Add(7 * time.Hour)), Zone: "UTC"}, End: calendarBusiness.When{At: ptrTime(start.Add(8 * time.Hour)), Zone: "UTC"}})
		if err != nil {
			t.Fatal(err)
		}
		at := anaHome + benCal.String() + "/" + secret.ID + ".ics"
		if code, out, _ := dav(anaTok, http.MethodPut, at, vevent(secret.ID, "Taken w6", 7), nil); code != http.StatusForbidden && code != http.StatusNotFound || strings.Contains(out, "Ben secret") {
			t.Errorf("a PUT on another person's event: %d %s", code, out)
		}
		if code, out, _ := dav(anaTok, http.MethodDelete, at, "", nil); code != http.StatusForbidden && code != http.StatusNotFound || strings.Contains(out, "Ben secret") {
			t.Errorf("a DELETE of another person's event: %d %s", code, out)
		}
		if title, deleted := row(uuid.MustParse(secret.ID)); title != "Ben secret w6" || deleted {
			t.Errorf("another person's event changed: %q %v", title, deleted)
		}
	})

	t.Run("a DELETE soft-deletes and the next sync gives its 404", func(t *testing.T) {
		if made == uuid.Nil {
			t.Skip("no create")
		}
		_, token := syncOf(anaTok, anaCalPath, "")
		_, _, h := dav(anaTok, http.MethodGet, href, "", nil)
		if code, _, _ := dav(anaTok, http.MethodDelete, href, "", map[string]string{"If-Match": `"stale"`}); code != http.StatusPreconditionFailed {
			t.Errorf("a stale If-Match on DELETE: %d", code)
		}
		if code, out, _ := dav(anaTok, http.MethodDelete, href, "", map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("DELETE: %d %s", code, out)
		}
		if _, deleted := row(made); !deleted {
			t.Error("the row isn't soft-deleted (deleted_at set, row kept)")
		}
		delta, _ := syncOf(anaTok, anaCalPath, token)
		if !regexp.MustCompile(regexp.QuoteMeta(name+".ics") + `</d:href>\s*<d:status>HTTP/1.1 404`).MatchString(delta) {
			t.Errorf("the next sync lacks the 404 for the app's href: %.600s", delta)
		}
		if code, _, _ := dav(anaTok, http.MethodDelete, href, "", nil); code != http.StatusNotFound {
			t.Errorf("a DELETE of an href that isn't there: %d", code)
		}
	})

	// Review round (CR-500 F1-F8, V-1327).
	unfold := func(ics string) string { return strings.ReplaceAll(ics, "\r\n ", "") }
	settle := func() {
		t.Helper()
		if running := helpers.SettleBackground(30 * time.Second); len(running) > 0 {
			t.Fatalf("still running: %v", running)
		}
	}
	named := func(davName string) (id string) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT id::text FROM events WHERE dav_name = $1 AND deleted_at IS NULL`, davName).Scan(&id); err != nil {
			t.Fatalf("no live row named %s: %v", davName, err)
		}
		return id
	}
	answerOf := func(eventID string, userID any) (response string) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT response FROM event_attendees WHERE event_id = $1 AND user_id = $2`, eventID, userID).Scan(&response); err != nil {
			t.Fatalf("no guest row: %v", err)
		}
		return response
	}
	at := func(h int) calendarBusiness.When {
		return calendarBusiness.When{At: ptrTime(start.Add(time.Duration(h) * time.Hour)), Zone: "UTC"}
	}
	yes, no := true, false

	t.Run("a UID held by a deleted row is stored again, at its name or a new one", func(t *testing.T) {
		code, out, h := dav(anaTok, http.MethodPut, href, vevent("w6-standup@app", "Standup back w6", 0), map[string]string{"If-None-Match": "*"})
		if code != http.StatusCreated {
			t.Fatalf("a re-create at the same name: %d %s", code, out)
		}
		if code, out, _ := dav(anaTok, http.MethodDelete, href, "", map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("DELETE again: %d %s", code, out)
		}
		// The UID and its imported twin are both held by deleted rows now.
		again := anaCalPath + "AGAIN-w6.ics"
		code, out, h = dav(anaTok, http.MethodPut, again, vevent("w6-standup@app", "Standup third w6", 0), nil)
		if code != http.StatusCreated {
			t.Fatalf("a re-create at a new name: %d %s", code, out)
		}
		if code, ics, _ := dav(anaTok, http.MethodGet, again, "", nil); code != http.StatusOK || !strings.Contains(ics, "UID:w6-standup@app\r\n") {
			t.Errorf("the re-created event keeps the app's UID: %d %.300s", code, ics)
		}
		if code, out, _ := dav(anaTok, http.MethodPut, again, vevent("w6-standup@app", "Standup edited w6", 1), map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Errorf("an edit of the re-created event: %d %s", code, out)
		}
	})

	t.Run("two members store one outside invitation, and an attendee's copy tells no one", func(t *testing.T) {
		since := time.Now()
		invitation := "ORGANIZER;CN=Boss:mailto:boss-w6@example.com\r\nATTENDEE;CN=Boss;PARTSTAT=ACCEPTED:mailto:boss-w6@example.com\r\n" +
			"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:other-w6@example.com\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:" + ben.UserPostgresInfo.EmailID + "\r\n" +
			"ATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:" + ana.UserPostgresInfo.EmailID + "\r\n"
		body := vevent("w6-outside@example.com", "Outside w6", 12, invitation)
		// Ben's app stores it, then Ana's (as a move between calendars would).
		if code, out, _ := dav(benTok, http.MethodPut, benHome+benCal.String()+"/OUTSIDE-w6.ics", body, nil); code != http.StatusCreated {
			t.Fatalf("Ben stores the invitation: %d %s", code, out)
		}
		if code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+"OUTSIDE-w6.ics", body, nil); code != http.StatusCreated {
			t.Errorf("Ana stores the same invitation: %d %s", code, out)
		}
		quiet := func(step string) {
			t.Helper()
			settle()
			var asked, told int
			if err := env.PG.QueryRow(`SELECT count(*) FROM event_attendees a JOIN events e ON e.id = a.event_id
				WHERE e.dav_name = 'OUTSIDE-w6' AND a.invite_state IN ('sent', 'not_sent', 'failed')`).Scan(&asked); err != nil || asked != 0 {
				t.Errorf("%s: guests of an attendee's copy invited: %d %v", step, asked, err)
			}
			if err := env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE created_at >= $1
				AND resource_uuid::text IN (SELECT id::text FROM events WHERE dav_name = 'OUTSIDE-w6')`, since).Scan(&told); err != nil || told != 0 {
				t.Errorf("%s: people told of an attendee's copy: %d %v", step, told, err)
			}
		}
		quiet("stored")
		// The organiser moves it: Ben's app stores the new copy over his.
		moved := vevent("w6-outside@example.com", "Outside w6", 13, invitation)
		if code, out, _ := dav(benTok, http.MethodPut, benHome+benCal.String()+"/OUTSIDE-w6.ics", moved, nil); code != http.StatusNoContent {
			t.Errorf("Ben's app stores the moved copy: %d %s", code, out)
		}
		quiet("moved")
	})

	t.Run("the web restores an app's deleted event whose name was taken again, at its id", func(t *testing.T) {
		path := anaCalPath + "UNDO-w6.ics"
		body := vevent("w6-undo@app", "Undo w6", 14)
		if code, out, _ := dav(anaTok, http.MethodPut, path, body, map[string]string{"If-None-Match": "*"}); code != http.StatusCreated {
			t.Fatalf("PUT the first: %d %s", code, out)
		}
		first := named("UNDO-w6")
		if code, out, _ := dav(anaTok, http.MethodDelete, path, "", nil); code != http.StatusNoContent {
			t.Fatalf("DELETE the first: %d %s", code, out)
		}
		// Apple's undo of a delete stores the same UID at the same name.
		if code, out, _ := dav(anaTok, http.MethodPut, path, body, map[string]string{"If-None-Match": "*"}); code != http.StatusCreated {
			t.Fatalf("PUT it again: %d %s", code, out)
		}
		second := named("UNDO-w6")
		if _, err := events.Restore(ctx, ana, first); err != nil {
			t.Fatalf("the web restores the first: %v", err)
		}
		if code, out, _ := dav(anaTok, http.MethodGet, anaCalPath+first+".ics", "", nil); code != http.StatusOK || !strings.Contains(out, "Undo w6") {
			t.Errorf("the restored event at its id: %d %.200s", code, out)
		}
		if at := named("UNDO-w6"); at != second {
			t.Errorf("the name serves %s, want the second %s", at, second)
		}
	})

	t.Run("an organiser's create links members and tells each once", func(t *testing.T) {
		since := time.Now()
		body := vevent("w6-mine@app", "Mine w6", 14, "ORGANIZER:mailto:"+ana.UserPostgresInfo.EmailID+"\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:"+ben.UserPostgresInfo.EmailID+"\r\n")
		if code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+"MINE-w6.ics", body, nil); code != http.StatusCreated {
			t.Fatalf("an organiser's create: %d %s", code, out)
		}
		settle()
		id := named("MINE-w6")
		var asBen, byAddress, told int
		if err := env.PG.QueryRow(`SELECT count(*) FILTER (WHERE user_id = $2), count(*) FILTER (WHERE user_id IS NULL) FROM event_attendees WHERE event_id = $1`,
			id, ben.UserPostgresInfo.Id).Scan(&asBen, &byAddress); err != nil || asBen != 1 || byAddress != 0 {
			t.Errorf("Ben as a member %d, address-only guests %d %v", asBen, byAddress, err)
		}
		if err := env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE resource_uuid::text = $1 AND user_uuid::text = $2 AND created_at >= $3`,
			id, benID, since).Scan(&told); err != nil || told != 1 {
			t.Errorf("Ben told: %d %v", told, err)
		}
	})

	t.Run("a guest who may modify keeps their answer, and their DELETE declines", func(t *testing.T) {
		ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Modify w6", Start: at(16), End: at(17),
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}}, GuestsCanModify: &yes})
		if err != nil {
			t.Fatal(err)
		}
		path := benHome + anaCal.String() + "/" + ev.ID + ".ics"
		_, ics, h := dav(benTok, http.MethodGet, path, "", nil)
		answered := regexp.MustCompile(`(ATTENDEE[^\r\n]*?)PARTSTAT=NEEDS-ACTION`).ReplaceAllString(ics, "${1}PARTSTAT=ACCEPTED")
		if code, out, _ := dav(benTok, http.MethodPut, path, answered, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Errorf("the guest's answer: %d %s", code, out)
		}
		if got := answerOf(ev.ID, ben.UserPostgresInfo.Id); got != string(calendarBusiness.Accepted) {
			t.Errorf("the answer of a guest who may modify: %q", got)
		}
		if code, out, _ := dav(benTok, http.MethodDelete, path, "", nil); code != http.StatusNoContent {
			t.Errorf("the guest's DELETE: %d %s", code, out)
		}
		if _, deleted := row(uuid.MustParse(ev.ID)); deleted {
			t.Error("a guest's DELETE deleted the organiser's event")
		}
		if got := answerOf(ev.ID, ben.UserPostgresInfo.Id); got != string(calendarBusiness.Declined) {
			t.Errorf("a guest's DELETE: %q, want declined", got)
		}
	})

	// V-816 on CalDAV: a guest who may modify moves the event from their
	// app, as the web's move, keeps their own answer; every other guest is
	// asked again. Both reads say so: the web's and the app's next GET.
	t.Run("a guest who moves the event from their app keeps their answer, and the others are asked again", func(t *testing.T) {
		cy := seedCalendarPerson(t, env.PG, dg, "Cy")
		ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Moved w6", Start: at(20), End: at(21),
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}, {UUID: cy.UserDgraphInfo.Uuid}}, GuestsCanModify: &yes})
		if err != nil {
			t.Fatal(err)
		}
		for _, who := range []*userModels.UserInfo{ben, cy} {
			if _, err := events.Answer(ctx, who, ev.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Accepted}); err != nil {
				t.Fatal(err)
			}
		}
		path := benHome + anaCal.String() + "/" + ev.ID + ".ics"
		_, ics, h := dav(benTok, http.MethodGet, path, "", nil)
		moved := regexp.MustCompile(`DTSTART[^:\r\n]*:[^\r\n]*`).ReplaceAllString(ics, "DTSTART:"+stamp(22))
		moved = regexp.MustCompile(`DTEND[^:\r\n]*:[^\r\n]*`).ReplaceAllString(moved, "DTEND:"+stamp(23))
		if code, out, _ := dav(benTok, http.MethodPut, path, moved, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("the guest's move: %d %s", code, out)
		}
		var web *calendarBusiness.Event
		for _, e := range apiList(t, ana, start.Format(time.RFC3339), start.Add(48*time.Hour).Format(time.RFC3339)) {
			if e.ID == ev.ID {
				web = &e
			}
		}
		if web == nil || web.Start.At == nil || !web.Start.At.Equal(start.Add(22*time.Hour)) {
			t.Fatalf("the web's read of the moved event: %+v", web)
		}
		if g := guestOf(*web, "Ben"); g == nil || g.Response != string(calendarBusiness.Accepted) {
			t.Errorf("the mover's answer on the web: %+v, want accepted", g)
		}
		if g := guestOf(*web, "Cy"); g == nil || g.Response != "needs_action" {
			t.Errorf("another guest's answer on the web: %+v, want needs_action", g)
		}
		_, served, _ := dav(anaTok, http.MethodGet, anaCalPath+ev.ID+".ics", "", nil)
		partStat := func(email string) string {
			for _, line := range strings.Split(strings.ReplaceAll(served, "\r\n ", ""), "\r\n") {
				if strings.HasPrefix(line, "ATTENDEE") && strings.Contains(strings.ToLower(line), "mailto:"+strings.ToLower(email)) {
					if m := regexp.MustCompile(`PARTSTAT=([A-Z-]+)`).FindStringSubmatch(line); m != nil {
						return m[1]
					}
				}
			}
			return ""
		}
		if got := partStat(ben.UserPostgresInfo.EmailID); got != "ACCEPTED" {
			t.Errorf("the mover's PARTSTAT on the next GET: %q, want ACCEPTED", got)
		}
		if got := partStat(cy.UserPostgresInfo.EmailID); got != "NEEDS-ACTION" {
			t.Errorf("another guest's PARTSTAT on the next GET: %q, want NEEDS-ACTION", got)
		}
	})

	// V-816 on CalDAV for one occurrence (CR-618 F3): a guest who may modify
	// moves one occurrence of a series from their app and keeps their own
	// answer on it.
	t.Run("a guest who moves one occurrence from their app keeps their answer on it", func(t *testing.T) {
		ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Daily w6", Start: at(30), End: at(31),
			Recurrence: &calendarBusiness.Recurrence{Rule: "FREQ=DAILY;COUNT=3"},
			Attendees:  []calendarBusiness.GuestInput{{UUID: benID}}, GuestsCanModify: &yes})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := events.Answer(ctx, ben, ev.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Accepted}); err != nil {
			t.Fatal(err)
		}
		path := benHome + anaCal.String() + "/" + ev.ID + ".ics"
		_, ics, h := dav(benTok, http.MethodGet, path, "", nil)
		ics = strings.ReplaceAll(ics, "\r\n ", "")
		i, j := strings.Index(ics, "BEGIN:VEVENT"), strings.Index(ics, "END:VEVENT\r\n")
		if i < 0 || j < i {
			t.Fatalf("the series' GET: %s", ics)
		}
		j += len("END:VEVENT\r\n")
		one := regexp.MustCompile(`(?m)^RRULE:[^\r\n]*\r\n`).ReplaceAllString(ics[i:j], "")
		one = regexp.MustCompile(`DTSTART[^:\r\n]*:[^\r\n]*`).ReplaceAllString(one, "RECURRENCE-ID:"+stamp(54)+"\r\nDTSTART:"+stamp(56))
		one = regexp.MustCompile(`DTEND[^:\r\n]*:[^\r\n]*`).ReplaceAllString(one, "DTEND:"+stamp(57))
		if code, out, _ := dav(benTok, http.MethodPut, path, ics[:j]+one+ics[j:], map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("the guest's move of one occurrence: %d %s", code, out)
		}
		var moved *calendarBusiness.Event
		for _, e := range apiList(t, ana, start.Format(time.RFC3339), start.Add(96*time.Hour).Format(time.RFC3339)) {
			if e.ID == ev.ID+"_"+stamp(54) {
				moved = &e
			}
		}
		if moved == nil || moved.Start.At == nil || !moved.Start.At.Equal(start.Add(56*time.Hour)) {
			t.Fatalf("the web's read of the moved occurrence: %+v", moved)
		}
		if g := guestOf(*moved, "Ben"); g == nil || g.Response != string(calendarBusiness.Accepted) {
			t.Errorf("the mover's answer on the occurrence they moved: %+v, want accepted", g)
		}
	})

	// A guest who may modify answers again from their app after the
	// organiser moved the event: their earlier answer is read as the GET
	// served it, awaiting (davGuestEdit), so the answer put back is taken.
	t.Run("a guest who may modify answers again from their app after a move", func(t *testing.T) {
		ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Again w6", Start: at(24), End: at(25),
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}}, GuestsCanModify: &yes})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := events.Answer(ctx, ben, ev.ID, calendarBusiness.AnswerInput{Answer: calendarBusiness.Accepted}); err != nil {
			t.Fatal(err)
		}
		seq, later, laterEnd := ev.Sequence, at(26), at(27)
		if _, err := events.Update(ctx, ana, ev.ID, calendarBusiness.EventPatch{Sequence: &seq, Start: &later, End: &laterEnd}); err != nil {
			t.Fatal(err)
		}
		path := benHome + anaCal.String() + "/" + ev.ID + ".ics"
		_, ics, h := dav(benTok, http.MethodGet, path, "", nil)
		ics = strings.ReplaceAll(ics, "\r\n ", "")
		if strings.Count(ics, "PARTSTAT=NEEDS-ACTION") != 1 {
			t.Fatalf("the GET after the move serves the guest's answer awaiting: %s", ics)
		}
		again := strings.Replace(ics, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1)
		if code, out, _ := dav(benTok, http.MethodPut, path, again, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("the guest's answer again: %d %s", code, out)
		}
		var web *calendarBusiness.Event
		for _, e := range apiList(t, ana, start.Format(time.RFC3339), start.Add(48*time.Hour).Format(time.RFC3339)) {
			if e.ID == ev.ID {
				web = &e
			}
		}
		if web == nil {
			t.Fatal("the web doesn't read the event")
		}
		if g := guestOf(*web, "Ben"); g == nil || g.Response != string(calendarBusiness.Accepted) {
			t.Errorf("the answer put back after the move: %+v, want accepted", g)
		}
	})

	t.Run("a guest sees other guests only when the organiser lets them", func(t *testing.T) {
		ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Hidden w6", Start: at(18), End: at(19),
			Attendees: []calendarBusiness.GuestInput{{UUID: benID}, {Email: "hidden-w6@example.com"}}, GuestsCanSeeGuests: &no, GuestsCanModify: &yes})
		if err != nil {
			t.Fatal(err)
		}
		path := benHome + anaCal.String() + "/" + ev.ID + ".ics"
		code, served, h := dav(benTok, http.MethodGet, path, "", nil)
		if ics := unfold(served); code != http.StatusOK || strings.Contains(ics, "hidden-w6@example.com") || !strings.Contains(ics, "ORGANIZER") || !strings.Contains(ics, ben.UserPostgresInfo.EmailID) {
			t.Errorf("a guest's GET with the list hidden: %d %.600s", code, ics)
		}
		if _, ics, _ := dav(anaTok, http.MethodGet, anaCalPath+ev.ID+".ics", "", nil); !strings.Contains(unfold(ics), "hidden-w6@example.com") {
			t.Errorf("the organiser's GET lacks a guest: %.600s", ics)
		}
		// A guest who may modify puts back what they were shown: the guest
		// they never saw stays on the event.
		retitled := strings.Replace(served, "SUMMARY:Hidden w6", "SUMMARY:Hidden retitled w6", 1)
		if code, out, _ := dav(benTok, http.MethodPut, path, retitled, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Errorf("the modifying guest's edit: %d %s", code, out)
		}
		var kept int
		if err := env.PG.QueryRow(`SELECT count(*) FROM event_attendees WHERE event_id = $1 AND lower(email) = 'hidden-w6@example.com'`, ev.ID).Scan(&kept); err != nil || kept != 1 {
			t.Errorf("the hidden guest after a guest's edit: %d %v", kept, err)
		}
	})

	// CR-507 NB4 = CR-508 NB2: a guest the list is hidden from PUTs back what
	// their GET served (their own ATTENDEE alone): their answer, or with
	// guests_can_modify their edit, lands; a guest they never saw stays and is
	// told of nothing; the PUT's etag is the one their next GET serves.
	t.Run("a guest the list is hidden from puts back what they were shown, and no unseen guest is dropped", func(t *testing.T) {
		cora := seedCalendarPerson(t, env.PG, dg, "Cora")
		for i, modify := range []bool{false, true} {
			ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Unseen w6", Start: at(20 + 2*i), End: at(21 + 2*i),
				Attendees: []calendarBusiness.GuestInput{{UUID: benID}, {UUID: cora.UserDgraphInfo.Uuid}}, GuestsCanSeeGuests: &no, GuestsCanModify: &modify})
			if err != nil {
				t.Fatal(err)
			}
			settle()
			path := benHome + anaCal.String() + "/" + ev.ID + ".ics"
			code, served, h := dav(benTok, http.MethodGet, path, "", nil)
			if ics := unfold(served); code != http.StatusOK || strings.Count(ics, "ATTENDEE") != 1 || strings.Contains(ics, cora.UserPostgresInfo.EmailID) {
				t.Fatalf("Ben's GET with the list hidden (modify %v): %d %.600s", modify, code, ics)
			}
			put := regexp.MustCompile(`(ATTENDEE[^\r\n]*?)PARTSTAT=NEEDS-ACTION`).ReplaceAllString(served, "${1}PARTSTAT=ACCEPTED")
			if modify {
				put = strings.Replace(put, "SUMMARY:Unseen w6", "SUMMARY:Unseen retitled w6", 1)
			}
			since := time.Now()
			code, out, ph := dav(benTok, http.MethodPut, path, put, map[string]string{"If-Match": h.Get("ETag")})
			if code != http.StatusNoContent {
				t.Fatalf("Ben's PUT of what he was shown (modify %v): %d %s", modify, code, out)
			}
			settle()
			if _, _, gh := dav(benTok, http.MethodGet, path, "", nil); ph.Get("ETag") == "" || gh.Get("ETag") != ph.Get("ETag") {
				t.Errorf("the PUT's etag %q, Ben's next GET %q (modify %v)", ph.Get("ETag"), gh.Get("ETag"), modify)
			}
			if got := answerOf(ev.ID, ben.UserPostgresInfo.Id); got != string(calendarBusiness.Accepted) {
				t.Errorf("Ben's answer (modify %v): %q", modify, got)
			}
			var onCora, toldCora int
			if err := env.PG.QueryRow(`SELECT count(*) FROM event_attendees WHERE event_id = $1 AND user_id = $2`, ev.ID, cora.UserPostgresInfo.Id).Scan(&onCora); err != nil || onCora != 1 {
				t.Errorf("Cora after Ben's PUT (modify %v): %d %v", modify, onCora, err)
			}
			if _, ics, _ := dav(anaTok, http.MethodGet, anaCalPath+ev.ID+".ics", "", nil); !strings.Contains(unfold(ics), cora.UserPostgresInfo.EmailID) {
				t.Errorf("Ana's GET lacks Cora (modify %v): %.600s", modify, ics)
			}
			if err := env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE resource_uuid = $1 AND user_uuid::text = $2 AND created_at >= $3`, ev.ID, cora.UserDgraphInfo.Uuid, since).Scan(&toldCora); err != nil || !modify && toldCora != 0 {
				t.Errorf("Cora told of Ben's answer: %d %v", toldCora, err)
			}
			// An edit tells her of the change; nothing tells her she's off it
			// (a removal is told as an event.uninvited notice, with no email).
			var offIt int
			if err := env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE user_uuid = $1 AND kind = 'event.uninvited' AND created_at >= $2`, cora.UserPostgresInfo.Id, since).Scan(&offIt); err != nil || offIt != 0 {
				t.Errorf("Cora told she's off the event (modify %v): %d %v", modify, offIt, err)
			}
			if title, _ := row(uuid.MustParse(ev.ID)); modify && title != "Unseen retitled w6" || !modify && title != "Unseen w6" {
				t.Errorf("the title after Ben's PUT (modify %v): %q", modify, title)
			}
		}
	})

	t.Run("an edit OneCamp can't take is refused and writes nothing", func(t *testing.T) {
		path := anaCalPath + "FORTNIGHT-w6.ics"
		code, out, h := dav(anaTok, http.MethodPut, path, vevent("w6-fortnight@app", "Fortnight w6", 20), map[string]string{"If-None-Match": "*"})
		if code != http.StatusCreated {
			t.Fatalf("create: %d %s", code, out)
		}
		code, out, h2 := dav(anaTok, http.MethodPut, path, vevent("w6-fortnight@app", "Every other w6", 20, "RRULE:FREQ=FORTNIGHTLY\r\n"), map[string]string{"If-Match": h.Get("ETag")})
		if code != http.StatusForbidden || !strings.Contains(out, "valid-calendar-data") || h2.Get("ETag") != "" {
			t.Errorf("an edit OneCamp can't read: %d %q %s", code, h2.Get("ETag"), out)
		}
		if title, _ := row(uuid.MustParse(named("FORTNIGHT-w6"))); title != "Fortnight w6" {
			t.Errorf("a refused edit wrote: %q", title)
		}
	})

	t.Run("a PUT of the GET keeps rich notes, and new text is stored as text", func(t *testing.T) {
		const rich = "<p>One <strong>bold</strong></p><p>Two</p>"
		ev, err := events.Create(ctx, ana, calendarBusiness.EventInput{Title: "Notes w6", Start: at(22), End: at(23), Notes: rich, NotesFormat: "html"})
		if err != nil {
			t.Fatal(err)
		}
		path := anaCalPath + ev.ID + ".ics"
		notes := func() (n, format string) {
			t.Helper()
			if err := env.PG.QueryRow(`SELECT notes, notes_format FROM events WHERE id = $1`, ev.ID).Scan(&n, &format); err != nil {
				t.Fatal(err)
			}
			return n, format
		}
		_, ics, h := dav(anaTok, http.MethodGet, path, "", nil)
		if code, out, _ := dav(anaTok, http.MethodPut, path, ics, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("the GET put back: %d %s", code, out)
		}
		if n, format := notes(); n != rich || format != "html" {
			t.Errorf("rich notes after the GET put back: %q %q", n, format)
		}
		_, ics, h = dav(anaTok, http.MethodGet, path, "", nil)
		plain := regexp.MustCompile(`\r\nDESCRIPTION[^\r\n]*(?:\r\n [^\r\n]*)*`).ReplaceAllString(ics, "\r\nDESCRIPTION:Plain w6")
		if code, out, _ := dav(anaTok, http.MethodPut, path, plain, map[string]string{"If-Match": h.Get("ETag")}); code != http.StatusNoContent {
			t.Fatalf("new notes: %d %s", code, out)
		}
		if n, format := notes(); n != "Plain w6" || format != "text" {
			t.Errorf("new notes stored: %q %q", n, format)
		}
	})

	t.Run("the web edits one instance, and this and following, of a series an app made", func(t *testing.T) {
		code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+"WEEKLY-w6.ics", vevent("w6-weekly@app", "Weekly w6", 10, "RRULE:FREQ=WEEKLY;COUNT=4\r\n"), map[string]string{"If-None-Match": "*"})
		if code != http.StatusCreated {
			t.Fatalf("PUT a series: %d %s", code, out)
		}
		id := named("WEEKLY-w6")
		ref := func(week int) string {
			return id + "_" + start.Add(10*time.Hour).AddDate(0, 0, 7*week).Format("20060102T150405Z")
		}
		// An instance not changed on its own reads at its series' sequence.
		seq := func() *int {
			t.Helper()
			var n int
			if err := env.PG.QueryRow(`SELECT sequence FROM events WHERE id = $1`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return &n
		}
		one, rest := "One instance w6", "Following w6"
		if _, err := events.Update(ctx, ana, ref(1), calendarBusiness.EventPatch{Sequence: seq(), Title: &one, Scope: calendarBusiness.ScopeThis}); err != nil {
			t.Errorf("the web's edit of one instance: %v", err)
		}
		if _, err := events.Update(ctx, ana, ref(2), calendarBusiness.EventPatch{Sequence: seq(), Title: &rest, Scope: calendarBusiness.ScopeFollowing}); err != nil {
			t.Errorf("the web's edit of this and following: %v", err)
		}
		if got := named("WEEKLY-w6"); got != id {
			t.Errorf("the app's name moved off its series: %s, want %s", got, id)
		}
	})

	t.Run("a name that isn't text is refused before any read", func(t *testing.T) {
		for _, bad := range []string{"%00.ics", "%FF.ics", "a%0Ab.ics"} {
			if code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+bad, vevent("w6-bad@app", "Bad w6", 0), nil); code != http.StatusBadRequest {
				t.Errorf("PUT at %s: %d %.200s", bad, code, out)
			}
			if code, out, _ := dav(anaTok, http.MethodDelete, anaCalPath+bad, "", nil); code != http.StatusBadRequest {
				t.Errorf("DELETE at %s: %d %.200s", bad, code, out)
			}
		}
	})

	t.Run("calendar-multiget finds a name its href escapes, as GET does", func(t *testing.T) {
		const esc = "with%20space%3Bw6.ics"
		if code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+esc, vevent("w6-escaped@app", "Escaped w6", 44), map[string]string{"If-None-Match": "*"}); code != http.StatusCreated {
			t.Fatalf("create at an escaped name: %d %s", code, out)
		}
		_, got, _ := dav(anaTok, "REPORT", anaCalPath, `<c:calendar-multiget `+ns+`><d:prop><d:getetag/><c:calendar-data/></d:prop><d:href>`+anaCalPath+esc+`</d:href></c:calendar-multiget>`, map[string]string{"Depth": "1"})
		if !strings.Contains(got, "SUMMARY:Escaped w6") {
			t.Errorf("multiget of an escaped href: %.400s", got)
		}
	})

	t.Run("a body that isn't iCalendar names valid-calendar-data", func(t *testing.T) {
		code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+"JUNK-w6.ics", "this is not a calendar\r\n", nil)
		if code != http.StatusBadRequest && (code != http.StatusForbidden || !strings.Contains(out, "valid-calendar-data")) || strings.Contains(out, "valid-calendar-object-resource") {
			t.Errorf("a body that isn't iCalendar: %d %.300s", code, out)
		}
	})

	t.Run("a calendar Ana may only read or see busy takes no event, says so, and gives no UID away", func(t *testing.T) {
		if code, out, _ := dav(benTok, http.MethodPut, benHome+benCal.String()+"/BEN-UID-w6.ics", vevent("w6-ben-uid@app", "Ben uid w6", 46), map[string]string{"If-None-Match": "*"}); code != http.StatusCreated {
			t.Fatalf("Ben's create: %d %s", code, out)
		}
		benEvent := named("BEN-UID-w6")
		shared := anaHome + benCal.String() + "/"
		for _, level := range []string{"details", ""} {
			if err := events.Share(ctx, ben, benCal.String(), anaID, level); err != nil {
				t.Fatal(err)
			}
			_, props, _ := dav(anaTok, "PROPFIND", shared, `<d:propfind `+ns+`><d:prop><d:current-user-privilege-set/></d:prop></d:propfind>`, map[string]string{"Depth": "0"})
			if strings.Contains(props, "write-content") || strings.Contains(props, "<d:bind/>") {
				t.Errorf("%q: PROPFIND offers a write: %.400s", level, props)
			}
			if code, out, _ := dav(anaTok, http.MethodPut, shared+"ANA-NEW-w6.ics", vevent("w6-ana-new@app", "Ana new w6", 47), nil); code != http.StatusForbidden && code != http.StatusNotFound {
				t.Errorf("%q: a create on a calendar Ana may only read: %d %.300s", level, code, out)
			}
			if code, out, _ := dav(anaTok, http.MethodPut, shared+"GUESS-w6.ics", vevent("w6-ben-uid@app", "Guess w6", 47), nil); code != http.StatusForbidden && code != http.StatusNotFound ||
				strings.Contains(out, "BEN-UID-w6") || strings.Contains(out, benEvent) || strings.Contains(out, "no-uid-conflict") {
				t.Errorf("%q: a guessed UID: %d %.300s", level, code, out)
			}
			var made int
			if err := env.PG.QueryRow(`SELECT count(*) FROM events WHERE dav_name IN ('ANA-NEW-w6', 'GUESS-w6')`).Scan(&made); err != nil || made != 0 {
				t.Errorf("%q: rows written: %d %v", level, made, err)
			}
		}
	})

	t.Run("a UID whose imported copy another calendar holds is refused, naming no href", func(t *testing.T) {
		const uid = "w6-held@app"
		for name, u := range map[string]string{"UIDPLAIN-w6": uid, "UIDHELD-w6": "w6-holder@app"} {
			if code, out, _ := dav(benTok, http.MethodPut, benHome+benCal.String()+"/"+name+".ics", vevent(u, name, 48), map[string]string{"If-None-Match": "*"}); code != http.StatusCreated {
				t.Fatalf("Ben's %s: %d %s", name, code, out)
			}
		}
		// Ben's UIDHELD-w6 holds the copy Ana's calendar would store (an
		// imported event moved off it); UIDPLAIN-w6 holds the app's UID.
		holder := named("UIDHELD-w6")
		if _, err := env.PG.Exec(`UPDATE events SET ical_uid = $1 WHERE id = $2`, uid+"~"+anaCal.String(), holder); err != nil {
			t.Fatal(err)
		}
		code, out, _ := dav(anaTok, http.MethodPut, anaCalPath+"UIDNEW-w6.ics", vevent(uid, "Uid new w6", 49), map[string]string{"If-None-Match": "*"})
		if code != http.StatusForbidden || !strings.Contains(out, "no-uid-conflict") || strings.Contains(out, "<d:href>") ||
			strings.Contains(out, holder) || strings.Contains(out, "UIDHELD-w6") {
			t.Errorf("a UID held on another calendar: %d %.300s", code, out)
		}
		var made int
		if err := env.PG.QueryRow(`SELECT count(*) FROM events WHERE dav_name = 'UIDNEW-w6'`).Scan(&made); err != nil || made != 0 {
			t.Errorf("rows written: %d %v", made, err)
		}
	})

	t.Run("a series PUT moves one instance and skips two in one write, told once; a refused instance writes nothing; DELETE takes the series", func(t *testing.T) {
		path := anaCalPath + "SERIES-w6.ics"
		people := "ORGANIZER:mailto:" + ana.UserPostgresInfo.EmailID + "\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:" + ben.UserPostgresInfo.EmailID + "\r\n"
		ics := func(t time.Time) string { return t.Format("20060102T150405Z") }
		week := func(n int) time.Time { return start.Add(40*time.Hour).AddDate(0, 0, 7*n) }
		instance := func(n int, title string, from time.Time, extra string) string {
			return "BEGIN:VEVENT\r\nUID:w6-series@app\r\nDTSTAMP:" + stamp(0) + "\r\nRECURRENCE-ID:" + ics(week(n)) + "\r\nDTSTART:" + ics(from) +
				"\r\nDTEND:" + ics(from.Add(time.Hour)) + "\r\nSUMMARY:" + title + "\r\n" + people + extra + "END:VEVENT\r\n"
		}
		series := func(title string, overrides ...string) string {
			return strings.Replace(vevent("w6-series@app", title, 40, people+"RRULE:FREQ=WEEKLY;COUNT=5\r\n"), "END:VCALENDAR", strings.Join(overrides, "")+"END:VCALENDAR", 1)
		}
		code, out, h := dav(anaTok, http.MethodPut, path, series("Series w6"), map[string]string{"If-None-Match": "*"})
		if code != http.StatusCreated {
			t.Fatalf("PUT a series: %d %s", code, out)
		}
		id := named("SERIES-w6")
		settle()
		since := time.Now()
		edit := series("Series w6", instance(1, "Moved w6", week(1).Add(2*time.Hour), ""),
			instance(2, "Series w6", week(2), "STATUS:CANCELLED\r\n"), instance(3, "Series w6", week(3), "STATUS:CANCELLED\r\n"))
		code, out, h2 := dav(anaTok, http.MethodPut, path, edit, map[string]string{"If-Match": h.Get("ETag")})
		if code != http.StatusNoContent || h2.Get("ETag") == "" || h2.Get("ETag") == h.Get("ETag") {
			t.Fatalf("the series PUT: %d %q %s", code, h2.Get("ETag"), out)
		}
		settle()
		var skipped, moved int
		if err := env.PG.QueryRow(`SELECT cardinality(exdates) FROM events WHERE id = $1`, id).Scan(&skipped); err != nil || skipped != 2 {
			t.Errorf("EXDATEs kept: %d, want 2 %v", skipped, err)
		}
		if err := env.PG.QueryRow(`SELECT count(*) FROM events WHERE series_id = $1 AND deleted_at IS NULL AND title = 'Moved w6' AND start_at = $2`, id, week(1).Add(2*time.Hour)).Scan(&moved); err != nil || moved != 1 {
			t.Errorf("the moved instance stored: %d %v", moved, err)
		}
		_, got, gh := dav(anaTok, http.MethodGet, path, "", nil)
		if !strings.Contains(got, "RECURRENCE-ID") || !strings.Contains(got, "EXDATE") || !strings.Contains(got, "Moved w6") || gh.Get("ETag") != h2.Get("ETag") {
			t.Errorf("GET after the series PUT: %q %.600s", gh.Get("ETag"), got)
		}
		var told int
		// The series or its instance: any notice to Ben since this PUT.
		if err := env.PG.QueryRow(`SELECT count(*) FROM resource_notices WHERE user_uuid::text = $1 AND created_at >= $2`, benID, since).Scan(&told); err != nil || told != 1 {
			t.Errorf("Ben told of the moved instance: %d, want 1 %v", told, err)
		}
		allDay := strings.Replace(instance(4, "All day w6", week(4), ""), "DTSTART:"+ics(week(4))+"\r\nDTEND:"+ics(week(4).Add(time.Hour)), "DTSTART;VALUE=DATE:"+week(4).Format("20060102")+"\r\nDTEND;VALUE=DATE:"+week(4).AddDate(0, 0, 1).Format("20060102"), 1)
		code, out, h3 := dav(anaTok, http.MethodPut, path, series("Renamed w6", allDay), map[string]string{"If-Match": h2.Get("ETag")})
		if code != http.StatusForbidden || !strings.Contains(out, "valid-calendar-data") || h3.Get("ETag") != "" {
			t.Errorf("an instance OneCamp can't take: %d %q %.300s", code, h3.Get("ETag"), out)
		}
		if title, _ := row(uuid.MustParse(id)); title != "Series w6" {
			t.Errorf("a refused instance wrote the series: %q", title)
		}
		// One instance deleted on its own first stays in the trash when the
		// series it was in comes back (CR-515 F2).
		alone := id + "_" + ics(week(4))
		if err := events.Delete(ctx, ana, alone, calendarBusiness.ScopeThis, nil); err != nil {
			t.Fatalf("the web deletes one instance: %v", err)
		}
		if code, out, _ := dav(anaTok, http.MethodDelete, path, "", nil); code != http.StatusNoContent {
			t.Fatalf("DELETE the series: %d %s", code, out)
		}
		liveRows := func() (n int, rows string) {
			t.Helper()
			if err := env.PG.QueryRow(`SELECT count(*), COALESCE(string_agg(title || CASE WHEN series_id IS NULL THEN ' (series)' ELSE ' (instance)' END, ', '), '')
				FROM events WHERE (id = $1 OR series_id = $1) AND deleted_at IS NULL`, id).Scan(&n, &rows); err != nil {
				t.Fatal(err)
			}
			return n, rows
		}
		if n, rows := liveRows(); n != 0 {
			t.Errorf("live rows of a deleted series: %d %s", n, rows)
		}
		// The web's restore brings the series back with the instance it moved,
		// and the trash lists the series alone.
		trash, err := events.Trash(ctx, ana, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range trash {
			if e.SeriesID == id {
				t.Errorf("the trash lists an instance of the deleted series: %s", e.ID)
			}
		}
		if _, err := events.Restore(ctx, ana, id); err != nil {
			t.Fatalf("the web restores the series: %v", err)
		}
		if n, rows := liveRows(); n != 2 {
			t.Errorf("restored rows: %d %s, want the series and its moved instance", n, rows)
		}
		var trashed int
		if err := env.PG.QueryRow(`SELECT count(*) FROM events WHERE series_id = $1 AND deleted_at IS NOT NULL`, id).Scan(&trashed); err != nil || trashed != 1 {
			t.Errorf("instances still trashed after the restore: %d, want the one deleted alone %v", trashed, err)
		}
		if trash, err = events.Trash(ctx, ana, nil); err != nil {
			t.Fatal(err)
		}
		var listed []string
		for _, e := range trash {
			if e.SeriesID == id {
				listed = append(listed, e.ID)
			}
		}
		if len(listed) != 1 || listed[0] != alone {
			t.Errorf("the trash after the restore lists %v of the series, want %s alone", listed, alone)
		}
	})
}

func ptrTime(t time.Time) *time.Time { return &t }
