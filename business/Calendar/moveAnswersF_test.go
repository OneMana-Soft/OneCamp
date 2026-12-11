package Calendar

// V-816 fix round (CR-545, CR-544): every reader reads an answer through the
// one rule, and a move is timed at the database's precision.

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/business/ICS"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// movedMeeting is Sam's meeting with Maya and Jonas, both of whom said yes,
// then moved by Sam: both answers are now for a time it no longer has.
func movedMeeting(t *testing.T, h *harness) (sam, maya, jonas *model.UserInfo, e *Event) {
	t.Helper()
	ctx := context.Background()
	sam, maya, jonas = h.member("Sam"), h.member("Maya"), h.member("Jonas")
	e = h.create(sam, "Design review", maya, jonas)
	for _, who := range []*model.UserInfo{maya, jonas} {
		if _, err := h.s.Answer(ctx, who, e.ID, AnswerInput{Answer: Accepted}); err != nil {
			t.Fatal(err)
		}
	}
	h.clock = h.clock.Add(time.Minute)
	start, end := timed(time.Date(2026, 10, 16, 11, 15, 0, 0, time.UTC), 15, "Europe/London")
	got, err := h.s.Update(ctx, sam, e.ID, EventPatch{Sequence: &e.Sequence, Start: &start, End: &end})
	if err != nil {
		t.Fatal(err)
	}
	return sam, maya, jonas, got
}

// "Ask again" after a move asks those the move reset (CR-545 F3).
func TestNudgeAfterAMoveAsksThoseItReset(t *testing.T) {
	h := newHarness(t)
	sam, _, _, e := movedMeeting(t, h)
	n, err := h.s.Nudge(context.Background(), sam, e.ID)
	if err != nil || n != 2 {
		t.Errorf("ask again after the move: %d asked, %v; want both guests", n, err)
	}
}

// The reminders panel shows what the planner plans: a yes for the old time
// reads as no answer (CR-545 F3, CR-544 FIX-2).
func TestRemindersAfterAMoveReadTheStandingAnswer(t *testing.T) {
	h := newHarness(t)
	_, _, jonas, e := movedMeeting(t, h)
	row := h.store.events[uuid.MustParse(e.ID)]
	guests := h.store.guests[row.ID]
	person := uuid.MustParse(jonas.UserDgraphInfo.Uuid)
	got, err := h.s.remindersView(context.Background(), row, guests, person)
	if err != nil {
		t.Fatal(err)
	}
	asked := slices.Clone(guests)
	for i := range asked {
		if asked[i].UserID != nil && *asked[i].UserID == person {
			asked[i].Response, asked[i].RespondedAt = responseNeedsAction, nil
		}
	}
	want, err := h.s.remindersView(context.Background(), row, asked, person)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Jonas's reminders after the move %+v, want an unanswered guest's %+v", got, want)
	}
}

// An answer with no time given stands only while the time was never set
// (lead ruling on CR-545 NB3): it predates any move. The organiser's stands.
func TestAnAnswerWithNoTimeStandsOnlyUntilAMove(t *testing.T) {
	set := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	if !answerStands(nil, nil) || answerStands(nil, &set) {
		t.Errorf("no time given: stands unmoved %v, moved %v; want true, false", answerStands(nil, nil), answerStands(nil, &set))
	}
	organiser, guest := uuid.New(), uuid.New()
	row := &models.Event{CreatedBy: organiser, TimesSetAt: &set}
	if g := standingAnswer(row, models.Attendee{UserID: &guest, Response: responseAccepted}); g.Response != responseNeedsAction || g.Earlier == nil || g.Earlier.Response != responseAccepted {
		t.Errorf("a migrated yes after a move: %+v", g)
	}
	if g := standingAnswer(row, models.Attendee{UserID: &organiser, Response: responseAccepted}); g.Response != responseAccepted {
		t.Errorf("the organiser's own yes after a move: %+v", g)
	}
}

// A move is timed at the database's precision, microseconds: the mover's
// kept answer and the row's time agree on every path (CR-544 FIX-1).
func TestAMoveIsTimedInMicroseconds(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya := h.member("Sam"), h.member("Maya")
	e := h.create(sam, "Design review", maya)
	h.store.events[uuid.MustParse(e.ID)].GuestsCanModify = true
	if _, err := h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Minute + 1500*time.Nanosecond)
	start, end := timed(time.Date(2026, 10, 16, 11, 15, 0, 0, time.UTC), 15, "Europe/London")
	got, err := h.s.Update(ctx, maya, e.ID, EventPatch{Sequence: &e.Sequence, Start: &start, End: &end})
	if err != nil {
		t.Fatal(err)
	}
	row := h.store.events[uuid.MustParse(e.ID)]
	if row.TimesSetAt == nil || row.TimesSetAt.Nanosecond()%1000 != 0 {
		t.Errorf("the move's time %v, want whole microseconds", row.TimesSetAt)
	}
	if a := answerFor(got, "Maya"); a == nil || a.Response != responseAccepted || a.EarlierAnswer != nil {
		t.Errorf("Maya moved it at a nanosecond clock and lost her answer: %+v", a)
	}
}

// A calendar file says a stale answer awaits: icsOf itself, every row
// through the one rule (CR-545 NB5).
func TestTheExportSaysAStaleAnswerAwaits(t *testing.T) {
	h := newHarness(t)
	sam, _, _, e := movedMeeting(t, h)
	row := h.store.events[uuid.MustParse(e.ID)]
	// A guest by address said yes before the move (members' addresses come
	// from the directory, which the harness leaves out of a file).
	before := row.TimesSetAt.Add(-time.Hour)
	h.store.guests[row.ID] = append(h.store.guests[row.ID], models.Attendee{EventID: row.ID, Email: "alex@example.org", Role: roleRequired, Response: responseAccepted, RespondedAt: &before})
	files, err := h.s.icsOf(context.Background(), icsForReader(uuid.MustParse(sam.UserDgraphInfo.Uuid)), []*models.Event{row})
	if err != nil || len(files) != 1 || len(files[0]) != 1 {
		t.Fatalf("export: %v %v", files, err)
	}
	asked := 0
	for _, a := range files[0][0].Attendees {
		if a.Email == "alex@example.org" && a.PartStat == "NEEDS-ACTION" {
			asked++
		}
	}
	if asked != 1 {
		t.Errorf("the guest who said yes before the move doesn't await in the export: %+v", files[0][0].Attendees)
	}
}

// Each VEVENT of an invitation carries its own row's answer: an occurrence
// moved on its own awaits, the series stands (CR-545 F4).
func TestAnInvitationJudgesEachOccurrenceOnItsOwnRow(t *testing.T) {
	h := newHarness(t)
	day := time.Date(2026, 10, 16, 8, 0, 0, 0, time.UTC)
	end, answered, moved := day.Add(15*time.Minute), day.Add(-48*time.Hour), day.Add(-24*time.Hour)
	organiser, guest := uuid.New(), uuid.New()
	series := &models.Event{ID: uuid.New(), ICalUID: "standup@onecamp", Title: "Stand-up", StartAt: &day, EndAt: &end, TZ: "UTC",
		RRule: "FREQ=DAILY;COUNT=3", CreatedBy: organiser, Exdates: []time.Time{}, Rdates: []time.Time{}}
	rid, at, atEnd := day.Add(24*time.Hour), day.Add(25*time.Hour), day.Add(25*time.Hour+15*time.Minute)
	override := &models.Event{ID: uuid.New(), ICalUID: series.ICalUID, Title: "Stand-up", StartAt: &at, EndAt: &atEnd, TZ: "UTC",
		SeriesID: &series.ID, RecurrenceID: &rid, CreatedBy: organiser, TimesSetAt: &moved, Exdates: []time.Time{}, Rdates: []time.Time{}}
	h.store.events[series.ID], h.store.events[override.ID] = series, override
	g := models.Attendee{EventID: series.ID, UserID: &guest, Email: "ana@example.org", Name: "Ana", Role: roleRequired, Response: responseAccepted, RespondedAt: &answered}
	file, err := h.s.calendarFile(context.Background(), ICS.Request, series, g, ICS.Address{Email: "sam@example.org"}, 1, day, "")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(file), "\r\n ", "")
	events := strings.Split(text, "BEGIN:VEVENT")[1:]
	if len(events) != 2 {
		t.Fatalf("%d VEVENTs, want the series and its moved occurrence: %.600s", len(events), text)
	}
	for _, ev := range events {
		want := "PARTSTAT=ACCEPTED"
		if strings.Contains(ev, "RECURRENCE-ID") {
			want = "PARTSTAT=NEEDS-ACTION"
		}
		if !strings.Contains(ev, want) {
			t.Errorf("a VEVENT without %s: %.400s", want, ev)
		}
	}
}

// A legal hold keeps the stored answer with the time it was given, the
// event's time it was set, and the answer as it stands (CR-544 FIX-3).
func TestAHoldKeepsWhenAnAnswerWasGiven(t *testing.T) {
	set := time.Date(2026, 10, 16, 9, 0, 0, 0, time.UTC)
	answered := set.Add(-time.Hour)
	guest := uuid.New()
	row := &models.Event{ID: uuid.New(), CreatedBy: uuid.New(), TimesSetAt: &set}
	held := asHeld(row, []models.Attendee{{UserID: &guest, Role: roleRequired, Response: responseAccepted, RespondedAt: &answered}})
	if held.TimesSetAt == nil || !held.TimesSetAt.Equal(set) {
		t.Errorf("the hold's times_set_at %v, want %v", held.TimesSetAt, set)
	}
	if len(held.Guests) != 1 {
		t.Fatalf("held guests %+v", held.Guests)
	}
	hg := held.Guests[0]
	if hg.Response != responseAccepted || hg.RespondedAt == nil || !hg.RespondedAt.Equal(answered) || hg.Standing != responseNeedsAction {
		t.Errorf("held guest %+v, want the stored yes, its time, and needs_action standing", hg)
	}
}
