//go:build integration

package integration_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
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

// googleAccount stands in for one person's Google account on every way
// OneCamp writes there: two-way sync (an adapter, pushOne) and the one-event
// copy "Add to Google Calendar too" makes, with that copy's later edit,
// delete and a guest leaving it. It holds the events there now, by calendar,
// and every write each OneCamp event caused, in order, so a test can say
// each change reached Google once and Google holds one event for it.
type googleAccount struct {
	mu     sync.Mutex
	at     map[string]string      // a Google event's id -> its calendar
	writes map[uuid.UUID][]string // "<way> <kind> <calendar>/<id>"
}

func (*googleAccount) Provider() string { return "google" }

func (*googleAccount) Calendars(context.Context, calendarSyncBusiness.Link) ([]calendarSyncBusiness.Remote, error) {
	return nil, nil
}

func (*googleAccount) Pull(context.Context, calendarSyncBusiness.Remote, string) ([]calendarSyncBusiness.Change, string, error) {
	return nil, "c1", nil
}

func (*googleAccount) Watch(context.Context, calendarSyncBusiness.Remote) (calendarSyncBusiness.Watch, error) {
	return calendarSyncBusiness.Watch{}, nil
}

func (*googleAccount) Stop(context.Context, calendarSyncBusiness.Watch) error { return nil }

// Push is two-way sync's write. Google answers an update of an event it
// hasn't on that calendar with a 404, as the adapter says it (ErrGone), and
// takes a delete of one it hasn't as done.
func (g *googleAccount) Push(_ context.Context, op calendarSyncBusiness.Op) (calendarSyncBusiness.Ref, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := op.ExternalID
	if op.Kind == "create" {
		id = synced(op.EventUUID)
	}
	g.writes[op.EventUUID] = append(g.writes[op.EventUUID], "sync "+op.Kind+" "+op.Remote.ID+"/"+id)
	switch op.Kind {
	case "create":
		g.at[id] = op.Remote.ID
		return calendarSyncBusiness.Ref{ExternalID: id, ETag: "1"}, nil
	case "update":
		if g.at[id] != op.Remote.ID {
			return calendarSyncBusiness.Ref{}, fmt.Errorf("%w: googleapi: Error 404: Not Found", calendarSyncBusiness.ErrGone)
		}
	case "delete":
		if g.at[id] == op.Remote.ID {
			delete(g.at, id)
		}
	}
	return calendarSyncBusiness.Ref{ExternalID: id, ETag: "2"}, nil
}

// copyWrite is one of the one-event copy's writes, always to the person's
// primary calendar.
func (g *googleAccount) copyWrite(kind, gid string) {
	id := uuid.MustParse(strings.TrimPrefix(gid, "copied-"))
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writes[id] = append(g.writes[id], "copy "+kind+" primary/"+gid)
	switch {
	case kind == "create":
		g.at[gid] = "primary"
	case kind == "delete" && g.at[gid] == "primary":
		delete(g.at, gid)
	}
}

func (g *googleAccount) copied(ctx context.Context, id uuid.UUID, _ adapter.CreateOrUpdateEventInput, _ *userModels.UserInfo, _ bool) error {
	g.copyWrite("create", copied(id))
	return calendarDomain.SetEventGoogleID(ctx, id, copied(id))
}

func (g *googleAccount) changed(_ context.Context, gid string, _ adapter.CreateOrUpdateEventInput, _ *userModels.UserInfo, _ bool) error {
	g.copyWrite("update", gid)
	return nil
}

func (g *googleAccount) deleted(_ context.Context, gid string, _ *userModels.UserInfo) error {
	g.copyWrite("delete", gid)
	return nil
}

func (g *googleAccount) left(_ context.Context, gid, _ string, _ *userModels.UserInfo) error {
	g.copyWrite("leave", gid)
	return nil
}

// deletedThere is the person deleting a Google event at Google themselves.
func (g *googleAccount) deletedThere(gid string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.at, gid)
}

func (g *googleAccount) writesOf(id uuid.UUID) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.writes[id]...)
}

func (g *googleAccount) count() (n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, w := range g.writes {
		n += len(w)
	}
	return n
}

// there is what Google holds of the OneCamp event id: "<calendar>/<id>".
func (g *googleAccount) there(id uuid.UUID) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for gid, cal := range g.at {
		if strings.HasSuffix(gid, id.String()) {
			out = append(out, cal+"/"+gid)
		}
	}
	slices.Sort(out)
	return out
}

func copied(id uuid.UUID) string { return "copied-" + id.String() }
func synced(id uuid.UUID) string { return "synced-" + id.String() }

// googleWorld is olu, whose writes to Google all go to one googleAccount,
// with mia, a guest of olu's events.
type googleWorld struct {
	t      *testing.T
	w      *refsWorld
	g      *googleAccount
	ctx    context.Context
	olu    *userModels.UserInfo
	mia    *userModels.UserInfo
	link   *models.SyncLink
	seen   map[uuid.UUID]int
	events map[uuid.UUID]*calendarBusiness.Event
}

func newGoogleWorld(t *testing.T) *googleWorld {
	w := newRefsWorld(t)
	integration.MarkCalendarMoved(t, w.env.PG)
	g := &googleAccount{at: map[string]string{}, writes: map[uuid.UUID][]string{}}
	t.Cleanup(calendarBusiness.SyncThroughForTest(g))
	t.Cleanup(calendarBusiness.SwapGoogleEventCopyForTest(g.copied))
	t.Cleanup(calendarBusiness.SwapGoogleCopyWritesForTest(g.changed, g.deleted, g.left))
	olu := w.as("olu").Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	mia := w.as("mia").Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	return &googleWorld{t: t, w: w, g: g, ctx: context.Background(), olu: &olu, mia: &mia,
		seen: map[uuid.UUID]int{}, events: map[uuid.UUID]*calendarBusiness.Event{}}
}

func (gw *googleWorld) must(err error) {
	gw.t.Helper()
	if err != nil {
		gw.t.Fatal(err)
	}
}

func (gw *googleWorld) googleIDOf(id uuid.UUID) (gid string) {
	gw.t.Helper()
	gw.must(gw.w.env.PG.QueryRow(`SELECT COALESCE(google_event_id, '') FROM events WHERE id = $1`, id).Scan(&gid))
	return gid
}

// create makes an event in olu's own calendar with "Add to Google Calendar
// too" ticked and mia its guest; copies says the one-event copy is made, and
// it waits for that copy's id on the event.
func (gw *googleWorld) create(title string, copies bool) uuid.UUID {
	gw.t.Helper()
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	end := start.Add(time.Hour)
	e, err := calendarBusiness.Events.Create(gw.w.as("olu"), gw.olu, calendarBusiness.EventInput{Title: title, SyncToGoogle: true,
		Start: calendarBusiness.When{At: &start, Zone: "UTC"}, End: calendarBusiness.When{At: &end, Zone: "UTC"},
		Attendees: []calendarBusiness.GuestInput{{UUID: gw.w.people["mia"].String()}}})
	gw.must(err)
	id := uuid.MustParse(e.ID)
	gw.events[id] = e
	for until := time.Now().Add(10 * time.Second); copies && gw.googleIDOf(id) == ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(until) {
			gw.t.Fatal("the one-event copy never kept its Google id")
		}
	}
	return id
}

// linkTo gives olu a synced Google link with one calendar there, remote,
// that carries carried (nil: no OneCamp calendar). sweep runs the link once.
func (gw *googleWorld) linkTo(remote string, primary bool, carried *uuid.UUID, sweep bool) {
	gw.t.Helper()
	link, _, err := models.StartMove(gw.ctx, uuid.New(), gw.w.people["olu"], "google", "olu@example.com", time.Hour)
	gw.must(err)
	gw.must(models.FinishMove(gw.ctx, link.ID, models.SyncSynced, 0, 0, nil, ""))
	gw.must(models.KeepSyncCalendar(gw.ctx, models.SyncCalendar{LinkID: link.ID, RemoteID: remote, Name: remote, Primary: primary, CalendarID: carried, Cursor: "c1"}))
	gw.link = link
	if sweep {
		gw.must(calendarBusiness.SyncLinkForTest(gw.ctx, link, gw.g))
	}
}

func (gw *googleWorld) own(id uuid.UUID) *uuid.UUID {
	c := uuid.MustParse(gw.events[id].CalendarID)
	return &c
}

// settle delivers every sync entry, sweeps the link once, and waits until
// the writes made in the background stop.
func (gw *googleWorld) settle() {
	gw.t.Helper()
	gw.must(outboxBusiness.Drain(gw.ctx))
	if gw.link != nil {
		gw.must(calendarBusiness.SyncLinkForTest(gw.ctx, gw.link, gw.g))
	}
	gw.must(outboxBusiness.Drain(gw.ctx))
	n, still := gw.g.count(), time.Now()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until) && time.Since(still) < 600*time.Millisecond; time.Sleep(50 * time.Millisecond) {
		if m := gw.g.count(); m != n {
			n, still = m, time.Now()
		}
	}
}

func (gw *googleWorld) edit(id uuid.UUID) {
	gw.t.Helper()
	e := gw.events[id]
	notes, seq := "Edited "+time.Now().Format(time.RFC3339Nano), e.Sequence
	next, err := calendarBusiness.Events.Update(gw.w.as("olu"), gw.olu, e.ID, calendarBusiness.EventPatch{Notes: &notes, Sequence: &seq})
	gw.must(err)
	gw.events[id] = next
}

func (gw *googleWorld) leave(id uuid.UUID) {
	gw.t.Helper()
	gw.must(calendarBusiness.LeaveEvent(gw.w.as("mia"), id, gw.mia))
}

func (gw *googleWorld) remove(id uuid.UUID) {
	gw.t.Helper()
	gw.must(calendarBusiness.Events.Delete(gw.w.as("olu"), gw.olu, gw.events[id].ID, "", nil))
}

// heard says what Google heard of the event since the last heard: exactly
// want, each change once, by one way.
func (gw *googleWorld) heard(id uuid.UUID, what string, want ...string) {
	gw.t.Helper()
	all := gw.g.writesOf(id)
	got := all[gw.seen[id]:]
	gw.seen[id] = len(all)
	if !slices.Equal(got, want) {
		gw.t.Errorf("%s: Google heard %q, want %q", what, got, want)
	}
}

// holds says what Google holds of the event now.
func (gw *googleWorld) holds(id uuid.UUID, what string, want ...string) {
	gw.t.Helper()
	if got := gw.g.there(id); !slices.Equal(got, want) {
		gw.t.Errorf("%s: Google holds %q of it, want %q", what, got, want)
	}
}

// A person without two-way sync: "Add to Google Calendar too" makes the
// copy, and the copy itself follows the event's edit, a guest leaving and its
// delete, each once (CR-782 T2: E4, L2, D3).
func TestCalendarGoogleCopyWithoutSyncFollowsEveryChange(t *testing.T) {
	gw := newGoogleWorld(t)
	id := gw.create("No two-way sync", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.edit(id)
	gw.settle()
	gw.heard(id, "edited", "copy update primary/"+copied(id))
	gw.leave(id)
	gw.settle()
	gw.heard(id, "a guest left", "copy leave primary/"+copied(id))
	gw.remove(id)
	gw.settle()
	gw.heard(id, "deleted", "copy delete primary/"+copied(id))
	gw.holds(id, "deleted")
}

// Two-way sync on, but its link carries none of olu's calendars: the box
// makes the copy once, and the copy follows the event (CR-782 T1: C6).
func TestCalendarGoogleBoxOnACalendarTheSyncDoesNotSendCopiesOnce(t *testing.T) {
	gw := newGoogleWorld(t)
	gw.linkTo("work", false, nil, true)
	id := gw.create("On a calendar the link doesn't carry", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.holds(id, "made", "primary/"+copied(id))
	gw.edit(id)
	gw.settle()
	gw.heard(id, "edited", "copy update primary/"+copied(id))
	gw.remove(id)
	gw.settle()
	gw.heard(id, "deleted", "copy delete primary/"+copied(id))
}

// A copy made before the link, taken over by the sync on the primary
// calendar: a guest leaving and the delete reach that one Google event, by
// the sync alone (CR-782 T3: L3, D4).
func TestCalendarGoogleAdoptedCopyIsLeftAndDeletedOnce(t *testing.T) {
	gw := newGoogleWorld(t)
	id := gw.create("Copied, then taken over", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.linkTo("primary", true, gw.own(id), false)
	gw.settle()
	gw.heard(id, "taken over", "sync update primary/"+copied(id))
	gw.leave(id)
	gw.settle()
	gw.heard(id, "a guest left", "sync update primary/"+copied(id))
	gw.remove(id)
	gw.settle()
	gw.heard(id, "deleted", "sync delete primary/"+copied(id))
	gw.holds(id, "deleted")
}

// A copy made before the link that the person since deleted at Google (or
// made in an account they replaced): the sync's take-over finds it gone,
// forgets it and makes the event there once, and keeps where it is (CR-782
// F1: E8).
func TestCalendarGoogleCopyGoneThereIsMadeAgainOnce(t *testing.T) {
	gw := newGoogleWorld(t)
	id := gw.create("Copied, then deleted at Google", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.g.deletedThere(copied(id))
	gw.linkTo("primary", true, gw.own(id), false)
	gw.settle()
	gw.heard(id, "taken over", "sync update primary/"+copied(id), "sync create primary/"+synced(id))
	gw.holds(id, "taken over", "primary/"+synced(id))
	if gid := gw.googleIDOf(id); gid != "" {
		t.Errorf("the gone copy's id %q is still on the event, want it forgotten", gid)
	}
	var refs, refusals int
	gw.must(gw.w.env.PG.QueryRow(`SELECT count(*) FROM calendar_sync_refs WHERE event_id = $1 AND external_id = $2`, id, synced(id)).Scan(&refs))
	gw.must(gw.w.env.PG.QueryRow(`SELECT count(*) FROM calendar_sync_refusals WHERE event_id = $1`, id).Scan(&refusals))
	if refs != 1 || refusals != 0 {
		t.Errorf("the sync keeps %d refs to the new Google event and %d refusals, want 1 and 0", refs, refusals)
	}
	gw.edit(id)
	gw.settle()
	gw.heard(id, "edited", "sync update primary/"+synced(id))
}

// A copy made before the link, deleted before the sync took it over: the
// copy is deleted at Google once (CR-782 F2: D5).
func TestCalendarGoogleCopyDeletedBeforeTheSyncTakesItOver(t *testing.T) {
	gw := newGoogleWorld(t)
	id := gw.create("Copied, deleted before the sweep", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.linkTo("primary", true, gw.own(id), false)
	gw.remove(id)
	gw.settle()
	gw.heard(id, "deleted", "copy delete primary/"+copied(id))
	gw.holds(id, "deleted")
}

// A copy made before the link, whose calendar the link sends to a Google
// calendar that isn't the primary one, where the copy is: the sync makes it
// there and deletes the copy once, so Google holds one event, and every
// later change reaches that one event once (CR-782 F3: E7, D6).
func TestCalendarGoogleCopyOnAnotherCalendarIsOneGoogleEvent(t *testing.T) {
	gw := newGoogleWorld(t)
	id := gw.create("Copied, sent to the work calendar", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.linkTo("work", false, gw.own(id), false)
	gw.settle()
	gw.heard(id, "linked", "sync create work/"+synced(id), "sync delete primary/"+copied(id))
	gw.holds(id, "linked", "work/"+synced(id))
	if gid := gw.googleIDOf(id); gid != "" {
		t.Errorf("the deleted copy's id %q is still on the event, want it forgotten", gid)
	}
	gw.edit(id)
	gw.settle()
	gw.heard(id, "edited", "sync update work/"+synced(id))
	gw.remove(id)
	gw.settle()
	gw.heard(id, "deleted", "sync delete work/"+synced(id))
	gw.holds(id, "deleted")
}

// An event the sync itself made at Google, since deleted there: its next
// edit is refused once and the sync keeps its ref; it is never forgotten and
// never made again, as only a taken-over copy is (CR-784 FIX-1: E9).
func TestCalendarGoogleSyncMadeEventGoneThereIsRefusedNotMadeAgain(t *testing.T) {
	gw := newGoogleWorld(t)
	id := gw.create("Made by the sync, then deleted at Google", true)
	gw.settle()
	gw.heard(id, "made", "copy create primary/"+copied(id))
	gw.linkTo("work", false, gw.own(id), false)
	gw.settle()
	gw.heard(id, "linked", "sync create work/"+synced(id), "sync delete primary/"+copied(id))
	gw.g.deletedThere(synced(id))
	gw.edit(id)
	gw.settle()
	gw.heard(id, "edited after it was deleted at Google", "sync update work/"+synced(id))
	gw.holds(id, "edited after it was deleted at Google")
	var refs, kept, refusals int
	gw.must(gw.w.env.PG.QueryRow(`SELECT count(*) FROM calendar_sync_refs WHERE event_id = $1`, id).Scan(&refs))
	gw.must(gw.w.env.PG.QueryRow(`SELECT count(*) FROM calendar_sync_refs WHERE event_id = $1 AND external_id = $2`, id, synced(id)).Scan(&kept))
	gw.must(gw.w.env.PG.QueryRow(`SELECT count(*) FROM calendar_sync_refusals WHERE event_id = $1`, id).Scan(&refusals))
	if refs != 1 || kept != 1 || refusals != 1 {
		t.Errorf("the sync keeps %d refs (%d to its Google event) and %d refusals, want 1 (1) and 1", refs, kept, refusals)
	}
}
