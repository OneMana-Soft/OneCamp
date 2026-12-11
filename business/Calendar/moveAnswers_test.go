package Calendar

// V-816: moving an event asks its guests again.

import (
	"context"
	"testing"
	"time"

	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

func TestAnAnswerStandsUntilTheTimeMovesAfterIt(t *testing.T) {
	set := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		answered time.Time
		timesSet *time.Time
		want     bool
	}{
		{"never moved", set.Add(-time.Hour), nil, true},
		{"answered before the move", set.Add(-time.Nanosecond), &set, false},
		{"answered as it moved", set, &set, true},
		{"answered after the move", set.Add(time.Second), &set, true},
	} {
		at := c.answered
		if got := answerStands(&at, c.timesSet); got != c.want {
			t.Errorf("%s: answerStands = %v, want %v", c.name, got, c.want)
		}
	}
	// An answer with no time given predates any move (lead ruling, CR-545
	// NB3): TestAnAnswerWithNoTimeStandsOnlyUntilAMove.
}

func TestMovingAnEventAsksItsGuestsAgain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya, jonas := h.member("Sam"), h.member("Maya"), h.member("Jonas")
	e := h.create(sam, "Design review", maya, jonas)
	if _, err := h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Declined}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.Answer(ctx, jonas, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Minute)

	// A title edit leaves the time, and every answer, as it was.
	title := "Design review (room 2)"
	got, err := h.s.Update(ctx, sam, e.ID, EventPatch{Sequence: &e.Sequence, Title: &title})
	if err != nil {
		t.Fatal(err)
	}
	if row := h.store.events[uuid.MustParse(e.ID)]; row.TimesSetAt != nil {
		t.Errorf("a title edit set times_set_at %v", row.TimesSetAt)
	}
	if a := answerFor(got, "Maya"); a == nil || a.Response != responseDeclined || a.EarlierAnswer != nil {
		t.Errorf("after a title edit Maya %+v", a)
	}
	answeredAt := *answerFor(got, "Maya").RespondedAt
	h.clock = h.clock.Add(time.Minute)

	// A time move: guests read as awaiting, with what they said before.
	start, end := timed(time.Date(2026, 10, 16, 11, 15, 0, 0, time.UTC), 15, "Europe/London")
	if got, err = h.s.Update(ctx, sam, e.ID, EventPatch{Sequence: &got.Sequence, Start: &start, End: &end}); err != nil {
		t.Fatal(err)
	}
	if row := h.store.events[uuid.MustParse(e.ID)]; row.TimesSetAt == nil || !row.TimesSetAt.Equal(h.clock) {
		t.Errorf("a time edit left times_set_at %v", row.TimesSetAt)
	}
	for name, was := range map[string]string{"Maya": responseDeclined, "Jonas": responseAccepted} {
		a := answerFor(got, name)
		if a == nil || a.Response != responseNeedsAction || a.EarlierAnswer == nil || a.EarlierAnswer.Response != was {
			t.Fatalf("after the move %s %+v, want needs_action with earlier %s", name, a, was)
		}
	}
	if ea := answerFor(got, "Maya").EarlierAnswer; ea.AnsweredAt == nil || !ea.AnsweredAt.Equal(answeredAt) {
		t.Errorf("Maya's earlier answer at %v, want %v", ea.AnsweredAt, answeredAt)
	}

	// Maya answers again: it stands, and the earlier one is gone.
	h.clock = h.clock.Add(time.Minute)
	if got, err = h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	if a := answerFor(got, "Maya"); a == nil || a.Response != responseAccepted || a.EarlierAnswer != nil {
		t.Errorf("Maya answered again: %+v", a)
	}
}

func TestWhoMovesAnEventKeepsTheirOwnAnswer(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya, jonas := h.member("Sam"), h.member("Maya"), h.member("Jonas")
	e := h.create(sam, "Design review", maya, jonas)
	h.store.events[uuid.MustParse(e.ID)].GuestsCanModify = true
	for _, who := range []*model.UserInfo{maya, jonas} {
		if _, err := h.s.Answer(ctx, who, e.ID, AnswerInput{Answer: Accepted}); err != nil {
			t.Fatal(err)
		}
	}
	h.clock = h.clock.Add(time.Minute)
	start, end := timed(time.Date(2026, 10, 16, 11, 15, 0, 0, time.UTC), 15, "Europe/London")
	got, err := h.s.Update(ctx, maya, e.ID, EventPatch{Sequence: &e.Sequence, Start: &start, End: &end})
	if err != nil {
		t.Fatal(err)
	}
	if a := answerFor(got, "Maya"); a == nil || a.Response != responseAccepted || a.EarlierAnswer != nil {
		t.Errorf("Maya moved it and lost her answer: %+v", a)
	}
	if a := answerFor(got, "Jonas"); a == nil || a.Response != responseNeedsAction {
		t.Errorf("Jonas after Maya's move: %+v", a)
	}
	// The organiser's own answer always stands.
	if a := answerFor(got, "Sam"); a != nil && a.Response == responseNeedsAction {
		t.Errorf("the organiser was reset: %+v", a)
	}
}

func TestABusyViewCarriesNoEarlierAnswer(t *testing.T) {
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	v := busyView(Event{ID: "e", Title: "Design review", Attendees: []Attendee{{Response: responseNeedsAction,
		EarlierAnswer: &EarlierAnswer{Response: responseDeclined, AnsweredAt: &at}}}})
	if len(v.Attendees) != 0 {
		t.Errorf("a busy view shows guests: %+v", v.Attendees)
	}
	// Someone the event doesn't show its guests to sees none of their answers.
	g := []models.Attendee{{Response: responseDeclined, RespondedAt: &at, Earlier: &models.EarlierAnswer{Response: responseDeclined, At: &at}}}
	if shown := guestsShown(&models.Event{}, g, uuid.New()); len(shown) != 0 {
		t.Errorf("an outsider sees %+v", shown)
	}
}
