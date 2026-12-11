//go:build integration
// +build integration

package integration_test

// V-1705 H1 (basecamp-37 C2): an admin sets someone's time off. Migration 632
// gives events set_by, the admin who set a person's time off for them; the
// route is POST /admin/calendar/people/{userId}/time-off.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	eventController "github.com/akashc777/OneCamp/controllers/Calendar"
	"github.com/akashc777/OneCamp/helpers"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	calendarModels "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func setByMigration(t *testing.T, dir string) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(here), "..", "..", "migrations", "*_events_set_by."+dir+".sql"))
	if len(matches) != 1 {
		t.Fatalf("want one events_set_by %s migration, found %v", dir, matches)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The migration goes up, down and up again on Postgres 12; every event
// before it has no set_by (NULL: the person set it themselves).
func TestCalendarSetByMigrationUpDownUp(t *testing.T) {
	up, down := setByMigration(t, "up"), setByMigration(t, "down")
	if strings.Contains(strings.ToUpper(up), "DEFAULT") || strings.Contains(strings.ToUpper(up), "UPDATE ") {
		t.Fatal("no default and no back-fill: NULL means the person set it")
	}
	env := integration.SetupEnv(t)
	for i, step := range []struct {
		sql  string
		want bool
	}{{"", true}, {down, false}, {up, true}, {down, false}, {up, true}, {up, true}} {
		if step.sql != "" {
			if _, err := env.PG.Exec(step.sql); err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
		}
		if got := columnExists(t, env, "events", "set_by"); got != step.want {
			t.Fatalf("step %d: events.set_by exists = %v", i, got)
		}
	}
	var nullable, kind string
	if err := env.PG.QueryRow(`SELECT is_nullable, data_type FROM information_schema.columns WHERE table_name = 'events' AND column_name = 'set_by'`).Scan(&nullable, &kind); err != nil || nullable != "YES" || kind != "uuid" {
		t.Fatalf("set_by nullable = %q, type %q (%v)", nullable, kind, err)
	}
}

// An admin sets someone's time off over HTTP, on the real database, through
// the /admin gate: the event is the person's own with set_by the admin, and
// their away read holds it; a member, an admin's token and an agent are
// refused (403); a guest, a bot and someone deactivated can't be given it
// (422); 367 days are refused (422); an overlap with their time off names its
// dates (409); an ordinary meeting in the range is neither an overlap nor in
// the answer; the audit row names the admin; the person's own edit clears
// set_by. Their weekly time off is time off: a range over its third instance
// is refused naming it (409); a range between two instances, over one they
// took off it, or after its UNTIL stands (201). Someone else's time off in
// the range is not theirs (201). Dates come from the clock.
func TestAnAdminSetsSomeonesTimeOff(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	env, dg := calendarStores(t)
	ctx := context.Background()
	ana := seedCalendarPerson(t, env.PG, dg, "Ana")
	sam := seedCalendarPerson(t, env.PG, dg, "Sam")
	jo := seedCalendarPerson(t, env.PG, dg, "Jo")
	if _, err := env.PG.Exec(`UPDATE users SET is_admin = true WHERE id = $1`, ana.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	ana.UserPostgresInfo.IsAdmin = true

	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 3)
	date := func(n int) string { return day.AddDate(0, 0, n).Format("2006-01-02") }
	days := func(from, n int) string {
		return `{"start":{"date":"` + date(from) + `"},"end":{"date":"` + date(from+n) + `"}}`
	}
	gate := func(extra func(context.Context) context.Context) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			customMiddleware.VerifyAdminAuthOnlyPostgres(http.HandlerFunc(eventController.SetTimeOffFor)).ServeHTTP(w, r.WithContext(extra(r.Context())))
		}
	}
	plain := func(c context.Context) context.Context { return c }
	set := func(h http.HandlerFunc, who *userModels.UserInfo, person, body string) (int, map[string]json.RawMessage) {
		t.Helper()
		rec := call(t, h, http.MethodPost, "/admin/calendar/people/"+person+"/time-off", who, body, map[string]string{"userId": person})
		var out map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	samID := sam.UserDgraphInfo.Uuid

	// Sam has a meeting inside the range; it is neither an overlap nor read.
	code, body := v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
		`{"title":"Secret board review","notes":"Terms","start":{"at":"`+day.AddDate(0, 0, 1).Add(10*time.Hour).Format(time.RFC3339)+`","zone":"UTC"},"end":{"at":"`+day.AddDate(0, 0, 1).Add(11*time.Hour).Format(time.RFC3339)+`"}}`, "")
	if code != http.StatusCreated {
		t.Fatalf("Sam's meeting: %d %v", code, body)
	}
	meeting := dataEvent(t, body)

	// Ana sets Sam's time off: 201, Sam's own event, set_by Ana.
	code, body = set(gate(plain), ana, samID, days(0, 3))
	if code != http.StatusCreated {
		t.Fatalf("Ana sets Sam's time off: %d %v", code, body)
	}
	got := dataEvent(t, body)
	if got.ID == meeting.ID || strings.Contains(string(body["data"]), "Secret board") || got.SetBy == nil || got.SetBy.UUID != ana.UserDgraphInfo.Uuid {
		t.Fatalf("the answer is the one event written, set by Ana: %s", body["data"])
	}
	var createdBy, kind string
	var setBy *string
	if err := env.PG.QueryRow(`SELECT created_by::text, set_by::text, kind FROM events WHERE id = $1`, got.ID).Scan(&createdBy, &setBy, &kind); err != nil ||
		createdBy != samID || setBy == nil || *setBy != ana.UserDgraphInfo.Uuid || kind != "out_of_office" {
		t.Fatalf("the row: created_by %s set_by %v kind %s (%v)", createdBy, setBy, kind, err)
	}
	from := day.Add(-24 * time.Hour)
	w := calendarModels.Window{From: from, To: from.AddDate(0, 0, 10), FromDate: from.Format("2006-01-02"), ToDate: from.AddDate(0, 0, 10).Format("2006-01-02")}
	if away, err := calendarModels.AwayOf(ctx, env.PG, []uuid.UUID{sam.UserPostgresInfo.Id}, w, 10); err != nil || len(away) != 1 || away[0].ID.String() != got.ID {
		t.Fatalf("Sam's away read holds it: %v %v", away, err)
	}
	var actor, meta string
	if err := env.PG.QueryRow(`SELECT COALESCE(actor_id::text, ''), COALESCE(metadata, '{}') FROM admin_audit_log WHERE action = 'calendar.time_off_set_for' ORDER BY seq DESC LIMIT 1`).Scan(&actor, &meta); err != nil ||
		actor != ana.UserDgraphInfo.Uuid || !strings.Contains(meta, got.ID) || strings.Contains(meta, "title") {
		t.Fatalf("the audit row names Ana and the event: %s %s (%v)", actor, meta, err)
	}

	// An overlap with Sam's time off names its dates: 409.
	code, body = set(gate(plain), ana, samID, days(2, 3))
	var overlap struct {
		Start string `json:"start"`
		End   string `json:"end"`
	}
	if code != http.StatusConflict || json.Unmarshal(body["data"], &overlap) != nil || overlap.Start != date(0) || overlap.End != date(3) {
		t.Fatalf("409 naming %s to %s: %d %v", date(0), date(3), code, body)
	}

	// Who may not: a member, an admin's token, an agent (403).
	for name, c := range map[string]struct {
		who   *userModels.UserInfo
		extra func(context.Context) context.Context
	}{
		"a member": {jo, plain},
		"an admin's token": {ana, func(c context.Context) context.Context {
			return context.WithValue(c, helpers.ApiTokenIDContextKey, "token-1")
		}},
		"an agent": {ana, helpers.WithAgentWrite},
	} {
		if code, body := set(gate(c.extra), c.who, samID, days(20, 2)); code != http.StatusForbidden {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}

	// For whom it can't be: a guest, a bot, someone deactivated (422); over 366 days (422).
	for name, mark := range map[string]string{
		"a guest":             `UPDATE users SET is_external = true WHERE id = $1`,
		"a bot":               `UPDATE users SET is_bot = true WHERE id = $1`,
		"someone deactivated": `UPDATE users SET deleted_at = NOW() WHERE id = $1`,
	} {
		p := seedCalendarPerson(t, env.PG, dg, "Pat")
		if _, err := env.PG.Exec(mark, p.UserPostgresInfo.Id); err != nil {
			t.Fatal(err)
		}
		if code, body := set(gate(plain), ana, p.UserDgraphInfo.Uuid, days(0, 2)); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}
	if code, body := set(gate(plain), ana, jo.UserDgraphInfo.Uuid, days(0, 367)); code != http.StatusUnprocessableEntity {
		t.Errorf("367 days: %d %v", code, body)
	}

	// Sam's own change makes it his alone, on every door (V-1705, 801-F1):
	// set_by goes.
	t.Run("door 1, v2 PATCH: Sam's own change makes it his alone", func(t *testing.T) {
		code, body := v2(t, eventController.UpdateCalendarEvent, http.MethodPatch, "/calendar/events/"+got.ID, sam,
			`{"sequence":`+jsonInt(got.Sequence)+`,"title":"Away: Lisbon"}`, got.ID)
		if code != http.StatusOK {
			t.Fatalf("Sam changes it: %d %v", code, body)
		}
		if err := env.PG.QueryRow(`SELECT set_by::text FROM events WHERE id = $1`, got.ID).Scan(&setBy); err != nil || setBy != nil {
			t.Fatalf("set_by after Sam's own change: %v (%v)", setBy, err)
		}
	})

	// Sam's weekly time off, from day 28 (instances on days 28, 35, 42, 49,
	// ...). Time off can't repeat through the app's own form yet, so Sam
	// makes the first day and its rule is written to the row.
	code, body = v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", sam,
		`{"kind":"out_of_office","title":"Gym mornings","start":{"date":"`+date(28)+`"},"end":{"date":"`+date(29)+`"}}`, "")
	if code != http.StatusCreated {
		t.Fatalf("Sam's weekly time off: %d %v", code, body)
	}
	series := dataEvent(t, body)
	if _, err := env.PG.Exec(`UPDATE events SET rrule = 'FREQ=WEEKLY' WHERE id = $1`, series.ID); err != nil {
		t.Fatal(err)
	}
	// Over its third instance: 409 naming that instance's dates.
	code, body = set(gate(plain), ana, samID, days(41, 3))
	if code != http.StatusConflict || json.Unmarshal(body["data"], &overlap) != nil || overlap.Start != date(42) || overlap.End != date(43) {
		t.Fatalf("409 naming its third instance, %s to %s: %d %v", date(42), date(43), code, body)
	}
	// It names dates and times only: the 409 read takes no title or notes.
	if raw, _ := json.Marshal(body); strings.Contains(string(raw), "Gym") {
		t.Fatalf("the 409 names Sam's title: %s", raw)
	}
	// Between its second and third instances: 201.
	if code, body = set(gate(plain), ana, samID, days(36, 5)); code != http.StatusCreated {
		t.Fatalf("between two instances: %d %v", code, body)
	}
	// Sam takes its fourth instance off the series (a cancelled override);
	// over that instance only: 201.
	fourth := series.ID + "_" + day.AddDate(0, 0, 49).Format("20060102")
	if code, body = v2(t, eventController.DeleteCalendarEvent, http.MethodDelete, "/calendar/events/"+fourth+"?scope=this", sam, "", fourth); code != http.StatusOK {
		t.Fatalf("Sam takes the fourth instance off: %d %v", code, body)
	}
	var cancelled int
	if err := env.PG.QueryRow(`SELECT count(*) FROM events WHERE series_id = $1 AND status = 'cancelled'`, series.ID).Scan(&cancelled); err != nil || cancelled != 1 {
		t.Fatalf("one cancelled override: %d (%v)", cancelled, err)
	}
	if code, body = set(gate(plain), ana, samID, days(48, 3)); code != http.StatusCreated {
		t.Fatalf("over the instance taken off: %d %v", code, body)
	}
	// Its rule ends at its fifth instance (UNTIL, as the app writes until_at:
	// the last instance's start); over the day its sixth would have been: 201.
	if _, err := env.PG.Exec(`UPDATE events SET rrule = 'FREQ=WEEKLY;UNTIL=' || $2::text, until_at = $3 WHERE id = $1`,
		series.ID, day.AddDate(0, 0, 56).Format("20060102"), day.AddDate(0, 0, 56)); err != nil {
		t.Fatal(err)
	}
	if code, body = set(gate(plain), ana, samID, days(62, 3)); code != http.StatusCreated {
		t.Fatalf("after its UNTIL: %d %v", code, body)
	}

	// Jo's time off inside Sam's range is not Sam's: 201.
	if code, body = v2(t, eventController.CreateCalendarEvent, http.MethodPost, "/calendar/events", jo,
		`{"kind":"out_of_office","title":"Away","start":{"date":"`+date(72)+`"},"end":{"date":"`+date(74)+`"}}`, ""); code != http.StatusCreated {
		t.Fatalf("Jo's time off: %d %v", code, body)
	}
	if code, body = set(gate(plain), ana, samID, days(71, 4)); code != http.StatusCreated {
		t.Fatalf("Jo's time off in Sam's range: %d %v", code, body)
	}

	// The other doors, each on its own days of Sam's, after all the above.
	setForSam := func(t *testing.T, from int) calendarBusiness.Event {
		t.Helper()
		code, body := set(gate(plain), ana, samID, days(from, 2))
		if code != http.StatusCreated {
			t.Fatalf("Ana sets Sam's time off: %d %v", code, body)
		}
		return dataEvent(t, body)
	}
	setByOf := func(t *testing.T, id string) (by *string, title string) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT set_by::text, title FROM events WHERE id = $1`, id).Scan(&by, &title); err != nil {
			t.Fatal(err)
		}
		return by, title
	}
	oldRoute := func(t *testing.T, who *userModels.UserInfo, id string, from int) int {
		t.Helper()
		return call(t, eventController.UpdateEventController, http.MethodPost, "/event/updateEvent/"+id, who,
			`{"title":"Away in Lisbon","startTime":"`+date(from)+`T00:00:00Z","endTime":"`+date(from+2)+`T00:00:00Z"}`, map[string]string{"eventId": id}).Code
	}
	t.Run("door 2, the old route: Sam's own change makes it his alone", func(t *testing.T) {
		e := setForSam(t, 90)
		if code := oldRoute(t, sam, e.ID, 90); code != http.StatusOK {
			t.Fatalf("Sam changes it on the old route: %d", code)
		}
		if by, title := setByOf(t, e.ID); by != nil || title != "Away in Lisbon" {
			t.Fatalf("set_by after Sam's own change: %v (title %q)", by, title)
		}
	})
	t.Run("keeps: Ana, an admin, can't change it on the old route, so set_by stays", func(t *testing.T) {
		e := setForSam(t, 95)
		if code := oldRoute(t, ana, e.ID, 95); code == http.StatusOK {
			t.Fatal("Ana changed Sam's time off on the old route")
		}
		if by, title := setByOf(t, e.ID); by == nil || *by != ana.UserDgraphInfo.Uuid || title == "Away in Lisbon" {
			t.Fatalf("set_by still names Ana, the row unchanged: %v (title %q)", by, title)
		}
	})
	t.Run("door 3, CalDAV: Sam's own PUT, by his token, makes it his alone", func(t *testing.T) {
		e := setForSam(t, 100)
		events := calendarBusiness.Events
		cal, err := events.PersonCalendar(ctx, sam, samID)
		if err != nil {
			t.Fatal(err)
		}
		asToken := helpers.WithActsThroughToken(ctx)
		ics, tag, err := events.DAVEvent(asToken, sam, cal.String(), e.ID)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(ics), "\r\n")
		for i, l := range lines {
			if strings.HasPrefix(l, "SUMMARY:") {
				lines[i] = "SUMMARY:Away in Lisbon"
			}
		}
		if _, err := events.DAVPut(asToken, sam, cal.String(), e.ID, []byte(strings.Join(lines, "\r\n")), tag, ""); err != nil {
			t.Fatal(err)
		}
		if by, title := setByOf(t, e.ID); by != nil || title != "Away in Lisbon" {
			t.Fatalf("set_by after Sam's own PUT: %v (title %q)", by, title)
		}
	})
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
