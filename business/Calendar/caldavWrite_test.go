package Calendar

import (
	"context"
	"errors"
	"testing"
	"time"

	ICS "github.com/akashc777/OneCamp/business/ICS"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// An event's href is the name the app gave it, else its id: one helper for
// every href OneCamp writes.
func TestAnEventsHrefIsTheAppsNameElseItsID(t *testing.T) {
	id := uuid.New()
	if got := davHref(&models.Event{ID: id}); got != id.String() {
		t.Errorf("made in OneCamp: %s", got)
	}
	if got := davHref(&models.Event{ID: id, DAVName: "6F1E2D3C-4B5A-4978-8695-A4B3C2D1E0F9"}); got != "6F1E2D3C-4B5A-4978-8695-A4B3C2D1E0F9" {
		t.Errorf("made by an app: %s", got)
	}
}

// A guest's PUT may change their own answer and nothing else.
func TestAGuestsPutChangesOnlyTheirAnswer(t *testing.T) {
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	served := ICS.Event{
		UID: "ev-1", Summary: "Planning", Start: start, End: start.Add(time.Hour),
		Attendees: []ICS.Attendee{
			{Address: ICS.Address{Email: "gus@x.test"}, PartStat: "NEEDS-ACTION"},
			{Address: ICS.Address{Email: "ola@x.test"}, PartStat: "ACCEPTED"},
		},
	}
	cur, why := importedRow(served, "UTC")
	if why != "" {
		t.Fatal(why)
	}
	cur.ID, cur.ICalUID = uuid.New(), "ev-1"
	mine := func(email string) bool { return email == "gus@x.test" }
	put := func(change func(*ICS.Event)) ICS.Event {
		ev := served
		ev.Attendees = append([]ICS.Attendee(nil), served.Attendees...)
		change(&ev)
		return ev
	}

	got, err := davGuestAnswer(cur, served, put(func(ev *ICS.Event) { ev.Attendees[0].PartStat = "ACCEPTED" }), mine)
	if err != nil || got != "ACCEPTED" {
		t.Errorf("their own answer: %q %v", got, err)
	}
	got, err = davGuestAnswer(cur, served, put(func(*ICS.Event) {}), mine)
	if err != nil || got != "NEEDS-ACTION" {
		t.Errorf("nothing changed: %q %v", got, err)
	}
	for name, change := range map[string]func(*ICS.Event){
		"the title":         func(ev *ICS.Event) { ev.Summary = "Hijacked" },
		"the time":          func(ev *ICS.Event) { ev.Start, ev.End = ev.Start.Add(time.Hour), ev.End.Add(time.Hour) },
		"another guest's":   func(ev *ICS.Event) { ev.Attendees[1].PartStat = "DECLINED" },
		"a guest taken off": func(ev *ICS.Event) { ev.Attendees = ev.Attendees[:1] },
		"a guest added": func(ev *ICS.Event) {
			ev.Attendees = append(ev.Attendees, ICS.Attendee{Address: ICS.Address{Email: "new@x.test"}})
		},
		"a repeat":            func(ev *ICS.Event) { ev.RRule = "FREQ=DAILY" },
		"their own and title": func(ev *ICS.Event) { ev.Attendees[0].PartStat = "ACCEPTED"; ev.Summary = "x" },
	} {
		if _, err := davGuestAnswer(cur, served, put(change), mine); !errors.Is(err, ErrDAVNeedPrivileges) {
			t.Errorf("%s: %v, want ErrDAVNeedPrivileges", name, err)
		}
	}
}

// An edit keeps its event's UID; a create may not take a UID already on the
// calendar under another href.
func TestAnEventKeepsItsUIDAndAUIDHasOneHref(t *testing.T) {
	ana := &models.Event{ID: uuid.New(), ICalUID: "abc~" + uuid.NewString()}
	if !davUIDKept(ana, "abc") {
		t.Error("an imported event's UID is the one it was imported with")
	}
	if davUIDKept(ana, "other") {
		t.Error("a different UID passes")
	}
	app := &models.Event{ID: uuid.New(), ICalUID: "zed", DAVName: "ZED-NAME"}
	found := []*models.Event{ana, app}
	if href, taken := davUIDTaken(found, "NEW-NAME", "zed"); !taken || href != "ZED-NAME" {
		t.Errorf("a UID under another href: %q %v", href, taken)
	}
	if _, taken := davUIDTaken(found, "ZED-NAME", "zed"); taken {
		t.Error("the same href is an edit, not a conflict")
	}
	if _, taken := davUIDTaken(found, "NEW-NAME", "fresh"); taken {
		t.Error("a new UID is taken")
	}
}

// Two apps that create the same name at once: the second insert meets the
// name's unique index (612), and that PUT is answered 412 (the name is
// taken, as If-None-Match: * says), never a refusal of its body or a 500.
func TestTwoCreatesOfOneNameAnswerTheSecond412(t *testing.T) {
	h := newHarness(t)
	ana := h.member("ana")
	ctx := context.Background()
	list, err := h.s.Calendars(ctx, ana)
	if err != nil || len(list) == 0 {
		t.Fatalf("ana's calendars: %v %v", list, err)
	}
	body := []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//t//EN\r\nBEGIN:VEVENT\r\nUID:race-1\r\nDTSTAMP:20261201T080000Z\r\n" +
		"DTSTART:20261201T090000Z\r\nDTEND:20261201T100000Z\r\nSUMMARY:Race\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	h.store.failNext = map[string]error{"apply": &pgconn.PgError{Code: "23505", ConstraintName: "events_calendar_dav_name_key"}}
	if _, err := h.s.DAVPut(ctx, ana, list[0].ID, "RACE-NAME", body, "", "*"); !errors.Is(err, ErrDAVPrecondition) {
		t.Errorf("the losing create: %v, want ErrDAVPrecondition", err)
	}
	if _, err := h.s.DAVPut(ctx, ana, list[0].ID, "RACE-NAME", body, "", "*"); err != nil {
		t.Errorf("the create once the name is free: %v", err)
	}
}

// A UID whose copy imported to this calendar lives on after it moved to
// another calendar: the create is refused (no-uid-conflict) naming no href,
// never a path on a calendar the PUT didn't name (CR-499 NBb).
func TestAUIDHeldOnAnotherCalendarNamesNoHref(t *testing.T) {
	h := newHarness(t)
	ana := h.member("ana")
	ctx := context.Background()
	here := h.ownCalendar(ana)
	other, err := h.store.importedCalendar(ctx, personOf(ana), "Holidays", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	h.store.events[h.onCalendar(other, ana, "The app's", at, "").ID].ICalUID = "moved-1"
	moved := h.store.events[h.onCalendar(other, ana, "Moved off", at, "").ID]
	moved.ICalUID, moved.DAVName = importedUID("moved-1", here), "MOVED-NAME"
	_, err = h.s.DAVPut(ctx, ana, here.String(), "NEW-NAME", davBody("moved-1", "Again"), "", "*")
	var conflict *DAVUIDConflictError
	if !errors.As(err, &conflict) || conflict.Href != "" {
		t.Errorf("a UID held on another calendar: %v, want no-uid-conflict with no href", err)
	}
}

// davBody is an app's one-event PUT body with uid and title.
func davBody(uid, title string) []byte {
	return []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//t//t//EN\r\nBEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20261201T080000Z\r\n" +
		"DTSTART:20261201T090000Z\r\nDTEND:20261201T100000Z\r\nSUMMARY:" + title + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
}

// An If-Match holds at the write: an edit that another write overtook
// between its read and its write answers 412 and writes nothing.
func TestAnEditOvertakenAfterItsReadAnswers412(t *testing.T) {
	h := newHarness(t)
	ana := h.member("ana")
	ctx := context.Background()
	list, err := h.s.Calendars(ctx, ana)
	if err != nil || len(list) == 0 {
		t.Fatalf("ana's calendars: %v %v", list, err)
	}
	made, err := h.s.DAVPut(ctx, ana, list[0].ID, "RACE-EDIT", davBody("race-edit", "First"), "", "*")
	if err != nil || made.ETag == "" {
		t.Fatalf("create: %+v %v", made, err)
	}
	var id uuid.UUID
	for _, e := range h.store.events {
		if davNamedAs(e, "RACE-EDIT") {
			id = e.ID
		}
	}
	h.store.beforeUpdate = func() {
		web, seq := "Web", h.store.events[id].Sequence
		if _, err := h.s.Update(ctx, ana, id.String(), EventPatch{Sequence: &seq, Title: &web}); err != nil {
			t.Errorf("the web's edit: %v", err)
		}
	}
	if _, err := h.s.DAVPut(ctx, ana, list[0].ID, "RACE-EDIT", davBody("race-edit", "App"), made.ETag, ""); !errors.Is(err, ErrDAVPrecondition) {
		t.Errorf("an overtaken edit: %v, want ErrDAVPrecondition", err)
	}
	if title := h.store.events[id].Title; title != "Web" {
		t.Errorf("after an overtaken edit: %q, want the web's", title)
	}
}

// PROPFIND's privileges are the web's whole add rule (writableCalendar): a
// calendar see-only at its provider offers no write, and takes no PUT.
func TestACalendarSeeOnlyAtItsProviderOffersAppsNoWrite(t *testing.T) {
	h := newHarness(t)
	sam := h.member("Sam")
	ctx := context.Background()
	_, seeOnly, writable, _ := movedCalendars(t, h, sam)
	cals, err := h.s.DAVCalendars(ctx, sam)
	if err != nil {
		t.Fatal(err)
	}
	mayAdd := map[string]bool{}
	for _, c := range cals {
		mayAdd[c.ID] = c.MayAdd
	}
	if mayAdd[seeOnly.String()] || !mayAdd[writable.String()] {
		t.Errorf("the calendar list's MayAdd: see-only %v, writable %v", mayAdd[seeOnly.String()], mayAdd[writable.String()])
	}
	for cal, want := range map[uuid.UUID]bool{seeOnly: false, writable: true} {
		if l, err := h.s.DAVItems(ctx, sam, cal.String(), false); err != nil || l.MayAdd != want {
			t.Errorf("DAVItems(%s).MayAdd: %v %v, want %v", cal, l.MayAdd, err, want)
		}
	}
	if _, err := h.s.DAVPut(ctx, sam, seeOnly.String(), "SEE-ONLY", davBody("see-only", "No"), "", "*"); !errors.Is(err, ErrDAVNeedPrivileges) {
		t.Errorf("a PUT on a see-only calendar: %v", err)
	}
}

// A write never answers success with an empty ETag: an event that isn't
// there to read back after its write is an error.
func TestAWriteReadsItsEventBackOrFails(t *testing.T) {
	h := newHarness(t)
	ana := h.member("ana")
	ctx := context.Background()
	list, err := h.s.Calendars(ctx, ana)
	if err != nil || len(list) == 0 {
		t.Fatalf("ana's calendars: %v %v", list, err)
	}
	on, _, _, err := h.s.davResolved(ctx, ana, list[0].ID, "NOT-THERE", nil)
	if err != nil {
		t.Fatal(err)
	}
	if after, _, err := h.s.davAfter(ctx, ana, on, "NOT-THERE"); err == nil {
		t.Errorf("read back of nothing: %v, want an error", after)
	}
}
