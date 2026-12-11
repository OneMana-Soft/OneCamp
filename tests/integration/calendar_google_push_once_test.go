//go:build integration

package integration_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	adapter "github.com/akashc777/OneCamp/adapter/Calendar"
	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	calendarSyncBusiness "github.com/akashc777/OneCamp/business/CalendarSync"
	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	calendarDomain "github.com/akashc777/OneCamp/domain/Calendar"
	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// googleCopies stands in for one person's Google Calendar on both of the
// ways OneCamp writes there: two-way sync (an adapter, pushOne) and the
// one-event copy "Add to Google Calendar too" asks for. It counts every
// event made at Google per OneCamp event, whichever way made it, and what
// each update was sent to. The one-event copy holds a while before it is
// made, as Google's round trip does, so the sync's own send of the same
// change can come first, as it can on a real install.
type googleCopies struct {
	mu      sync.Mutex
	made    map[uuid.UUID]int
	updated map[uuid.UUID][]string
	holds   time.Duration
}

func (*googleCopies) Provider() string { return "google" }

func (*googleCopies) Calendars(context.Context, calendarSyncBusiness.Link) ([]calendarSyncBusiness.Remote, error) {
	return []calendarSyncBusiness.Remote{{ID: "primary", Name: "Olu", Primary: true}}, nil
}

func (*googleCopies) Pull(context.Context, calendarSyncBusiness.Remote, string) ([]calendarSyncBusiness.Change, string, error) {
	return nil, "c1", nil
}

func (g *googleCopies) Push(_ context.Context, op calendarSyncBusiness.Op) (calendarSyncBusiness.Ref, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch op.Kind {
	case "create":
		g.made[op.EventUUID]++
		return calendarSyncBusiness.Ref{ExternalID: "synced-" + op.EventUUID.String(), ETag: "1"}, nil
	case "update":
		g.updated[op.EventUUID] = append(g.updated[op.EventUUID], op.ExternalID)
	}
	return calendarSyncBusiness.Ref{ExternalID: op.ExternalID, ETag: "2"}, nil
}

func (*googleCopies) Watch(context.Context, calendarSyncBusiness.Remote) (calendarSyncBusiness.Watch, error) {
	return calendarSyncBusiness.Watch{}, nil
}

func (*googleCopies) Stop(context.Context, calendarSyncBusiness.Watch) error { return nil }

// copied is the one-event copy as the real one makes it: an event made at
// Google, its id kept on the event (events.google_event_id).
func (g *googleCopies) copied(ctx context.Context, id uuid.UUID, _ adapter.CreateOrUpdateEventInput, _ *userModels.UserInfo, _ bool) error {
	time.Sleep(g.holds)
	g.mu.Lock()
	g.made[id]++
	g.mu.Unlock()
	return calendarDomain.SetEventGoogleID(ctx, id, "copied-"+id.String())
}

func (g *googleCopies) madeOf(id uuid.UUID) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.made[id]
}

func (g *googleCopies) updatesOf(id uuid.UUID) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.updated[id]...)
}

// An event is made at Google once, however it gets there (F2): for a person
// with two-way sync, "Add to Google Calendar too" and the sync together make
// one Google event, and an event copied the old way before the person linked
// Google is taken over by the sync (its Google id kept), not made again.
// Each is then edited, and the edit goes to that one Google event.
func TestCalendarEventIsMadeAtGoogleOnce(t *testing.T) {
	w := newRefsWorld(t)
	integration.MarkCalendarMoved(t, w.env.PG)
	google := &googleCopies{made: map[uuid.UUID]int{}, updated: map[uuid.UUID][]string{}, holds: 700 * time.Millisecond}
	t.Cleanup(calendarBusiness.SyncThroughForTest(google))
	t.Cleanup(calendarBusiness.SwapGoogleEventCopyForTest(google.copied))
	ctx := context.Background()
	u := w.as("olu").Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	olu := &u
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	create := func(title string, hours int) *calendarBusiness.Event {
		t.Helper()
		start := time.Now().UTC().Add(time.Duration(hours) * time.Hour).Truncate(time.Hour)
		end := start.Add(time.Hour)
		e, err := calendarBusiness.Events.Create(w.as("olu"), olu, calendarBusiness.EventInput{Title: title, SyncToGoogle: true,
			Start: calendarBusiness.When{At: &start, Zone: "UTC"}, End: calendarBusiness.When{At: &end, Zone: "UTC"}})
		must(err)
		return e
	}
	googleIDOf := func(id uuid.UUID) (gid string) {
		t.Helper()
		must(w.env.PG.QueryRow(`SELECT COALESCE(google_event_id, '') FROM events WHERE id = $1`, id).Scan(&gid))
		return gid
	}
	// settle delivers every sync entry, sweeps the link once, and gives a
	// copy made in the background time to land (a second Google event, if
	// one is made, is made within it).
	settle := func(link *models.SyncLink, ids ...uuid.UUID) {
		t.Helper()
		for until := time.Now().Add(3 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
			_ = outboxBusiness.Drain(ctx)
			made := 0
			for _, id := range ids {
				made += google.madeOf(id)
			}
			if made > len(ids) {
				break
			}
		}
		must(outboxBusiness.Drain(ctx))
		if link != nil {
			must(calendarBusiness.SyncLinkForTest(ctx, link, google))
		}
	}

	// Before Google is linked: the old one-event copy, its id on the event.
	old := create("Copied before the link", 48)
	oldID := uuid.MustParse(old.ID)
	for until := time.Now().Add(10 * time.Second); googleIDOf(oldID) == ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("the one-event copy never kept its Google id")
		}
	}

	// Two-way sync: the link, synced, its primary calendar olu's own.
	link, _, err := models.StartMove(ctx, uuid.New(), w.people["olu"], "google", "olu@example.com", time.Hour)
	must(err)
	must(models.FinishMove(ctx, link.ID, models.SyncSynced, 0, 0, nil, ""))
	calendar := uuid.MustParse(old.CalendarID)
	must(models.KeepSyncCalendar(ctx, models.SyncCalendar{LinkID: link.ID, RemoteID: "primary", Name: "Olu", Primary: true, CalendarID: &calendar, Cursor: "c1"}))
	must(calendarBusiness.SyncLinkForTest(ctx, link, google))

	// With the link: an event made with "Add to Google Calendar too".
	both := create("Made with two-way sync on", 72)
	bothID := uuid.MustParse(both.ID)
	settle(link, oldID, bothID)

	// Each is edited, and sent again.
	for _, e := range []*calendarBusiness.Event{old, both} {
		notes, seq := "Edited after the link", e.Sequence
		_, err := calendarBusiness.Events.Update(w.as("olu"), olu, e.ID, calendarBusiness.EventPatch{Notes: &notes, Sequence: &seq})
		must(err)
	}
	settle(link, oldID, bothID)

	if n := google.madeOf(bothID); n != 1 {
		t.Errorf("an event made with \"Add to Google Calendar too\" by a person with two-way sync was made at Google %d times, want once", n)
	}
	if n := google.madeOf(oldID); n != 1 {
		t.Errorf("an event copied to Google before the link was made at Google %d times, want once (the sync takes the copy over)", n)
	}
	for _, to := range google.updatesOf(oldID) {
		if to != "copied-"+old.ID {
			t.Errorf("the copied event's edit went to Google event %q, want its copy %q", to, "copied-"+old.ID)
		}
	}
	if len(google.updatesOf(oldID)) == 0 {
		t.Error("the copied event's edit never reached its Google copy")
	}
}
