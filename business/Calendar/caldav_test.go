package Calendar

import (
	"context"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
)

// An event's CalDAV etag moves when the event, an instance of it, how much
// of it the reader may see or its guests' answers change, and only then.
func TestDAVETagMovesWithTheEventAndWhatTheReaderSees(t *testing.T) {
	id, other := uuid.New(), uuid.New()
	at := time.Date(2026, 11, 19, 9, 0, 0, 123456789, time.UTC)
	base := davETag(id, at, davFull, "")
	if !strings.HasPrefix(base, `"`) || !strings.HasSuffix(base, `"`) || len(base) < 10 {
		t.Fatalf("an etag is a quoted string: %q", base)
	}
	if davETag(id, at, davFull, "") != base || davETag(id, at.In(time.FixedZone("IST", 19800)), davFull, "") != base {
		t.Error("the same event and view: the same etag")
	}
	for name, moved := range map[string]string{
		"a nanosecond later": davETag(id, at.Add(time.Nanosecond), davFull, ""),
		"another event":      davETag(other, at, davFull, ""),
		"seen only as busy":  davETag(id, at, davBusy, ""),
		"seen, not changed":  davETag(id, at, davView, ""),
		"a guest answered":   davETag(id, at, davFull, "ben=accepted"),
	} {
		if moved == base {
			t.Errorf("%s keeps the etag", name)
		}
	}
}

// An event's guests' answers, as its etag reads them: the same guests and
// answers in any order are one; an answer changed, a guest added or gone,
// another.
func TestDAVAnswersAreTheGuestsAndWhatEachSaid(t *testing.T) {
	ben := uuid.New()
	a := models.Attendee{UserID: &ben, Response: "needsAction"}
	b := models.Attendee{Email: "cy@example.test", Response: "accepted"}
	base := davAnswers([]models.Attendee{a, b})
	if davAnswers([]models.Attendee{b, a}) != base {
		t.Error("the same answers in another order are another")
	}
	answered := a
	answered.Response = "declined"
	for name, moved := range map[string]string{
		"an answer changed": davAnswers([]models.Attendee{answered, b}),
		"a guest gone":      davAnswers([]models.Attendee{b}),
		"no guests":         davAnswers(nil),
	} {
		if moved == base {
			t.Errorf("%s keeps the answers", name)
		}
	}
}

// A calendar's ctag is what is on it: the same etags in any order keep it;
// an etag moved, added or taken away moves it.
func TestDAVCTagIsWhatIsOnTheCalendar(t *testing.T) {
	base := davCTag(davFull, []string{`"a"`, `"b"`})
	if davCTag(davFull, []string{`"b"`, `"a"`}) != base {
		t.Error("the same etags in another order: another ctag")
	}
	for name, moved := range map[string]string{
		"an etag moved":  davCTag(davFull, []string{`"a"`, `"c"`}),
		"an event added": davCTag(davFull, []string{`"a"`, `"b"`, `"c"`}),
		"an event gone":  davCTag(davFull, []string{`"a"`}),
		"nothing on it":  davCTag(davFull, nil),
	} {
		if moved == base {
			t.Errorf("%s keeps the ctag", name)
		}
	}
}

// How much of a calendar's events a reader may see, as the grid shows them.
func TestDAVViewOfADecision(t *testing.T) {
	cases := []struct {
		d    accessBusiness.Decision
		want string
	}{
		{accessBusiness.Decision{Level: accessBusiness.LevelView, Reasons: []string{reasonFreeBusy}}, davBusy},
		{accessBusiness.Decision{Level: accessBusiness.LevelView, Reasons: []string{"shared"}}, davView},
		{accessBusiness.Decision{Level: accessBusiness.LevelEdit}, davFull},
		{accessBusiness.Decision{Level: accessBusiness.LevelFull, Owner: true}, davFull},
	}
	for _, c := range cases {
		if got := davViewOf(c.d); got != c.want {
			t.Errorf("%+v: %q, want %q", c.d, got, c.want)
		}
	}
}

// A calendar's ctag in the home's list (DAVCalendars) is the one its own
// listing (DAVItems) gives it, however full the calendars listed beside it:
// each is capped on its own. Maya's calendar holds maxExportEvents events,
// all before the one on her Holidays; a cap over them all together would cut
// Holidays' event and list it with an empty calendar's ctag.
func TestDAVHomeCapsEachCalendarOnItsOwn(t *testing.T) {
	h := newHarness(t)
	maya := h.member("Maya")
	ctx := context.Background()
	own, err := h.s.PersonCalendar(ctx, maya, personOf(maya).String())
	if err != nil {
		t.Fatal(err)
	}
	holidays, err := h.store.importedCalendar(ctx, personOf(maya), "Holidays", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	empty, err := h.store.importedCalendar(ctx, personOf(maya), "Empty", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	start := h.clock.Add(24 * time.Hour)
	for i := range maxExportEvents {
		h.onCalendar(own, maya, "Busy", start.Add(time.Duration(i)*time.Minute), "")
	}
	h.onCalendar(holidays, maya, "Holiday", start.Add(time.Duration(maxExportEvents+60)*time.Minute), "")

	home, err := h.s.DAVCalendars(ctx, maya)
	if err != nil {
		t.Fatal(err)
	}
	ctags := map[string]string{}
	for _, c := range home {
		ctags[c.ID] = c.CTag
	}
	for name, id := range map[string]uuid.UUID{"own": own, "Holidays": holidays, "Empty": empty} {
		if _, ok := ctags[id.String()]; !ok {
			t.Fatalf("the home does not list Maya's %s calendar", name)
		}
	}
	listing, err := h.s.DAVItems(ctx, maya, holidays.String(), false)
	if err != nil {
		t.Fatal(err)
	}
	items, ctag := listing.Items, listing.CTag
	if len(items) != 1 {
		t.Fatalf("Holidays lists %d events, want its one", len(items))
	}
	if got := ctags[holidays.String()]; got != ctag {
		t.Errorf("Holidays' ctag in the home is %q, its own listing's %q", got, ctag)
	}
	if ctags[holidays.String()] == ctags[empty.String()] {
		t.Error("Holidays has an empty calendar's ctag in the home: its event was cut by the calendar beside it")
	}
	if ownListing, err := h.s.DAVItems(ctx, maya, own.String(), false); err != nil || ctags[own.String()] != ownListing.CTag {
		t.Errorf("Maya's own calendar's ctag in the home is %q, its own listing's %q (%v)", ctags[own.String()], ownListing.CTag, err)
	}
}
