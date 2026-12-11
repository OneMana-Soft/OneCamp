//go:build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	calendarSyncBusiness "github.com/akashc777/OneCamp/business/CalendarSync"
	ICS "github.com/akashc777/OneCamp/business/ICS"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// googleWithAChange stands in for Google: its pull answers the change it is
// handed once, and it takes every push but Sam's own versions (it is down for
// them, a passing failure the outbox retries), so Google's change after one
// is a true conflict: Sam's never reached it.
type googleWithAChange struct {
	mu     sync.Mutex
	change *calendarSyncBusiness.Change
}

func (*googleWithAChange) Provider() string { return "google" }

func (*googleWithAChange) Calendars(_ context.Context, l calendarSyncBusiness.Link) ([]calendarSyncBusiness.Remote, error) {
	return []calendarSyncBusiness.Remote{{Link: l, ID: "primary", Name: "Sam", Primary: true}}, nil
}

func (g *googleWithAChange) Pull(context.Context, calendarSyncBusiness.Remote, string) ([]calendarSyncBusiness.Change, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.change == nil {
		return nil, "c", nil
	}
	ch := *g.change
	g.change = nil
	return []calendarSyncBusiness.Change{ch}, "c", nil
}

func (*googleWithAChange) Push(_ context.Context, op calendarSyncBusiness.Op) (calendarSyncBusiness.Ref, error) {
	if strings.Contains(op.Event.Summary, "Sam's") {
		return calendarSyncBusiness.Ref{}, errors.New("google: 503 backend error")
	}
	return calendarSyncBusiness.Ref{ExternalID: "g-board", ETag: "sent-" + op.Event.Summary}, nil
}

func (*googleWithAChange) Watch(context.Context, calendarSyncBusiness.Remote) (calendarSyncBusiness.Watch, error) {
	return calendarSyncBusiness.Watch{}, nil
}

func (*googleWithAChange) Stop(context.Context, calendarSyncBusiness.Watch) error { return nil }

type syncConflictRow struct {
	ID       string `json:"id"`
	Event    string `json:"event_uuid"`
	Provider string `json:"provider"`
	Losing   struct {
		Title string `json:"title"`
	} `json:"losing"`
}

// When both sides changed Sam's event and Google's change wins, Sam's losing
// version is kept: Sam lists it, Keep mine puts it back as Sam's own edit
// (which asks for its Google send) and resolves it, Dismiss resolves without
// an edit, and a newer conflict supersedes the open one. Maya (a member), Ada
// (an admin) and Gil (a guest) never see it or act on it; Ada's ledger counts
// it, nothing more.
func TestCalendarSyncConflictsKeepMine(t *testing.T) {
	t.Setenv("CALENDAR_STORE", "postgres")
	t.Setenv("JWT_SECRET", "sync-conflicts-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	t.Setenv("CSRF_DISABLED", "1")
	env, dg := calendarStores(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sam, maya, ada, gil := seedCalendarPerson(t, env.PG, dg, "Sam"), seedCalendarPerson(t, env.PG, dg, "Maya"), seedCalendarPerson(t, env.PG, dg, "Ada"), seedCalendarPerson(t, env.PG, dg, "Gil")
	// Lee is a guest of Sam's event who may change it (mayChange): the one
	// person besides Sam whom the event edit lets through.
	lee := seedCalendarPerson(t, env.PG, dg, "Lee")
	must(userBusiness.CreateAdminUser(ctx, ada.UserPostgresInfo.EmailID))
	_, err := env.PG.ExecContext(ctx, `UPDATE users SET is_external = TRUE WHERE id = $1`, gil.UserPostgresInfo.Id)
	must(err)
	google := &googleWithAChange{}
	t.Cleanup(calendarBusiness.SyncThroughForTest(google))

	// Sam's link, in step, with Sam's event at Google.
	link, _, err := models.StartMove(ctx, uuid.New(), sam.UserPostgresInfo.Id, "google", "sam@example.com", time.Hour)
	must(err)
	must(models.FinishMove(ctx, link.ID, models.SyncSynced, 0, 0, nil, ""))
	must(calendarBusiness.SyncLinkForTest(ctx, link, google))
	start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2).Add(9 * time.Hour)
	end := start.Add(time.Hour)
	guestsMay := true
	ev, err := calendarBusiness.Events.Create(ctx, sam, calendarBusiness.EventInput{Title: "Board prep",
		Start: calendarBusiness.When{At: &start, Zone: "UTC"}, End: calendarBusiness.When{At: &end, Zone: "UTC"}, Notify: "none",
		Attendees: []calendarBusiness.GuestInput{{UUID: lee.UserPostgresInfo.Id.String()}}, GuestsCanModify: &guestsMay})
	must(err)
	calendar, event := uuid.MustParse(ev.CalendarID), uuid.MustParse(ev.ID)
	must(models.KeepSyncCalendar(ctx, models.SyncCalendar{LinkID: link.ID, RemoteID: "primary", Name: "Sam", CalendarID: &calendar, Cursor: "c"}))
	must(models.KeepSyncRefs(ctx, []models.SyncRef{{LinkID: link.ID, RemoteID: "primary", ExternalID: "g-board", EventID: event, ETag: "at-google-1"}}))

	// Sam changes it here; Google changes it after: Google's wins.
	conflict := func(mine, theirs string, etag string) {
		t.Helper()
		time.Sleep(20 * time.Millisecond)
		cur, err := calendarBusiness.Events.Get(ctx, sam, ev.ID)
		must(err)
		seq := cur.Sequence
		_, err = calendarBusiness.Events.Update(ctx, sam, ev.ID, calendarBusiness.EventPatch{Title: &mine, Sequence: &seq})
		must(err)
		google.mu.Lock()
		google.change = &calendarSyncBusiness.Change{ExternalID: "g-board", ETag: etag, Event: ICS.Event{UID: "board@google.com", Summary: theirs,
			Start: start, End: end, Zone: "UTC", Stamp: time.Now().Add(time.Minute)}}
		google.mu.Unlock()
		must(calendarBusiness.SyncLinkForTest(ctx, link, google))
		if got := titleOf(t, sam, ev.ID); got != theirs {
			t.Fatalf("Google's later change didn't win: %q", got)
		}
	}
	conflict("Board prep, Sam's agenda", "Board prep at Google", "at-google-2")

	routes := router.Routes()
	session := func(who *userModels.UserInfo) string {
		s, err := helpers.SignSessionToken(who.UserPostgresInfo.Id.String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
		must(err)
		return s
	}
	call := func(cookie, method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, bytes.NewBufferString(""))
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: cookie})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	asSam, asMaya, asAda, asGil, asLee := session(sam), session(maya), session(ada), session(gil), session(lee)
	conflicts := func(cookie string) []syncConflictRow {
		t.Helper()
		rec := call(cookie, http.MethodGet, "/calendar/sync/conflicts")
		var out struct {
			Data struct {
				Conflicts []syncConflictRow `json:"conflicts"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("conflicts: HTTP %d %s", rec.Code, rec.Body.String())
		}
		return out.Data.Conflicts
	}
	openConflicts := func() int {
		t.Helper()
		rec := call(asAda, http.MethodGet, "/admin/calendar/sync")
		var out struct {
			Data struct {
				Links []syncLedgerRow `json:"links"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("Ada's ledger: HTTP %d %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "Sam's agenda") {
			t.Fatalf("the ledger shows a conflict's fields: %s", rec.Body.String())
		}
		for _, l := range out.Data.Links {
			if l.ID == link.ID.String() {
				return l.OpenConflicts
			}
		}
		t.Fatalf("Sam's link isn't in the ledger: %s", rec.Body.String())
		return 0
	}

	mine := conflicts(asSam)
	if len(mine) != 1 || mine[0].Event != ev.ID || mine[0].Provider != "google" || mine[0].Losing.Title != "Board prep, Sam's agenda" {
		t.Fatalf("Sam's conflicts %+v", mine)
	}
	id := mine[0].ID
	if n := openConflicts(); n != 1 {
		t.Fatalf("open conflicts %d, want 1", n)
	}

	// Nobody else sees or acts on it: not even Lee, who may change the
	// event itself.
	for who, cookie := range map[string]string{"Maya": asMaya, "Lee": asLee} {
		if got := conflicts(cookie); len(got) != 0 {
			t.Fatalf("%s sees %+v", who, got)
		}
	}
	for who, cookie := range map[string]string{"Maya": asMaya, "Ada": asAda, "Gil": asGil, "Lee": asLee} {
		for _, act := range []string{"keep", "dismiss"} {
			rec := call(cookie, http.MethodPost, "/calendar/sync/conflicts/"+id+"/"+act)
			refused := rec.Code == http.StatusNotFound || (who == "Gil" && (rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden))
			if !refused || strings.Contains(rec.Body.String(), "Sam's agenda") {
				t.Fatalf("%s's %s of Sam's conflict: HTTP %d %s", who, act, rec.Code, rec.Body.String())
			}
		}
	}
	if got := titleOf(t, sam, ev.ID); got != "Board prep at Google" {
		t.Fatalf("another's keep changed it: %q", got)
	}

	// Keep mine: Sam's version back, its Google send asked for, resolved.
	lastSend := func() (id int64) {
		t.Helper()
		must(env.PG.QueryRow(`SELECT COALESCE(max(id), 0) FROM outbox WHERE topic = 'calendar.sync' AND entities->>'event' = $1`, ev.ID).Scan(&id))
		return id
	}
	before := lastSend()
	if rec := call(asSam, http.MethodPost, "/calendar/sync/conflicts/"+id+"/keep"); rec.Code != http.StatusOK {
		t.Fatalf("Sam's keep: HTTP %d %s", rec.Code, rec.Body.String())
	}
	if got := titleOf(t, sam, ev.ID); got != "Board prep, Sam's agenda" {
		t.Fatalf("Keep mine left %q", got)
	}
	if after := lastSend(); after <= before {
		t.Fatalf("Keep mine asked for no Google send (%d, %d)", before, after)
	}
	if how := resolvedHow(t, env, id); how != "kept" {
		t.Fatalf("kept conflict resolved %q", how)
	}
	if got := conflicts(asSam); len(got) != 0 {
		t.Fatalf("a kept conflict is still open: %+v", got)
	}
	if n := openConflicts(); n != 0 {
		t.Fatalf("open conflicts %d, want 0", n)
	}
	if rec := call(asSam, http.MethodPost, "/calendar/sync/conflicts/"+id+"/keep"); rec.Code != http.StatusNotFound {
		t.Fatalf("a kept conflict kept again: HTTP %d", rec.Code)
	}

	// A newer conflict supersedes the open one; Dismiss leaves the event as
	// Google has it, with no edit.
	conflict("Board prep, Sam's second", "Board prep, Google's second", "at-google-3")
	first := conflicts(asSam)
	conflict("Board prep, Sam's third", "Board prep, Google's third", "at-google-4")
	open := conflicts(asSam)
	if len(first) != 1 || len(open) != 1 || open[0].Losing.Title != "Board prep, Sam's third" || resolvedHow(t, env, first[0].ID) != "superseded" {
		t.Fatalf("a newer conflict didn't supersede the open one: %+v then %+v", first, open)
	}
	before = lastSend()
	if rec := call(asSam, http.MethodPost, "/calendar/sync/conflicts/"+open[0].ID+"/dismiss"); rec.Code != http.StatusNoContent {
		t.Fatalf("Sam's dismiss: HTTP %d %s", rec.Code, rec.Body.String())
	}
	if got := titleOf(t, sam, ev.ID); got != "Board prep, Google's third" {
		t.Fatalf("dismiss changed it: %q", got)
	}
	if after := lastSend(); after != before {
		t.Fatalf("dismiss asked for a Google send (%d, %d)", before, after)
	}
	if how := resolvedHow(t, env, open[0].ID); how != "dismissed" {
		t.Fatalf("dismissed conflict resolved %q", how)
	}
	var rows int
	must(env.PG.QueryRow(`SELECT count(*) FROM calendar_sync_conflicts WHERE event_id = $1`, event).Scan(&rows))
	if rows != 3 {
		t.Fatalf("%d conflict rows, want all 3 kept", rows)
	}

	// Lee may change the event itself (so the refusals above are the
	// conflict routes' own, not the event edit's).
	cur, err := calendarBusiness.Events.Get(ctx, lee, ev.ID)
	must(err)
	leeTitle := "Board prep, Lee's"
	_, err = calendarBusiness.Events.Update(ctx, lee, ev.ID, calendarBusiness.EventPatch{Title: &leeTitle, Sequence: &cur.Sequence})
	must(err)

	// An event deleted since has no open conflict, in the owner's list or
	// the admin's count.
	conflict("Board prep, Sam's fifth", "Board prep, Google's fifth", "at-google-5")
	if n := openConflicts(); n != 1 {
		t.Fatalf("open conflicts %d, want 1", n)
	}
	cur, err = calendarBusiness.Events.Get(ctx, sam, ev.ID)
	must(err)
	must(calendarBusiness.Events.Delete(ctx, sam, ev.ID, "", &cur.Sequence))
	if got := conflicts(asSam); len(got) != 0 {
		t.Fatalf("a deleted event's conflict is listed: %+v", got)
	}
	if n := openConflicts(); n != 0 {
		t.Fatalf("open conflicts %d after the event was deleted, want 0", n)
	}
}

func titleOf(t *testing.T, who *userModels.UserInfo, id string) string {
	t.Helper()
	e, err := calendarBusiness.Events.Get(context.Background(), who, id)
	if err != nil {
		t.Fatal(err)
	}
	return e.Title
}

func resolvedHow(t *testing.T, env *integration.Env, id string) (how string) {
	t.Helper()
	if err := env.PG.QueryRow(`SELECT COALESCE(resolved_how, '') FROM calendar_sync_conflicts WHERE id = $1`, id).Scan(&how); err != nil {
		t.Fatal(err)
	}
	return how
}

// The conflicts table goes down and up again cleanly.
func TestCalendarSyncConflictsMigrationUpDownUp(t *testing.T) {
	up, down := migrationSQL(t, "calendar_sync_conflicts", "up"), migrationSQL(t, "calendar_sync_conflicts", "down")
	db := integration.SetupEnv(t).PG
	for i, q := range []string{down, up, up} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = 'calendar_sync_conflicts'`).Scan(&n); err != nil || n < 4 {
		t.Fatalf("indexes %d %v", n, err)
	}
}
