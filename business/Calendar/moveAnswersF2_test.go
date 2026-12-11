package Calendar

// V-816 second fix round (CR-555, CR-554): a move pulled from Google asks the
// guests again through the one verdict; a mover keeps their answer only where
// it stood, for the occurrence or series they moved; a re-sent time is no
// move.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/business/ICS"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// A move pulled from Google asks the guests again; Google's echo of the same
// time under the zone's other name does not (CR-555 N1, CR-554 N1).
func TestAPulledMoveAsksTheGuestsAgain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya := h.member("Sam"), h.member("Maya")
	e := h.create(sam, "Design review", maya)
	if _, err := h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(e.ID)
	pull := func(start time.Time, zone string) {
		t.Helper()
		h.clock = h.clock.Add(time.Minute)
		cur := *h.store.events[id]
		ev := ICS.Event{Summary: cur.Title, Start: start, End: start.Add(15 * time.Minute), Zone: zone}
		if _, err := h.s.takeRemote(ctx, &cur, ev, guestChange{}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	moved := time.Date(2026, 10, 16, 11, 15, 0, 0, time.UTC)
	pull(moved, "Europe/London")
	set := h.store.events[id].TimesSetAt
	if set == nil {
		t.Fatal("Google moved the event and nobody is asked again")
	}
	pull(moved, "GB")
	if got := h.store.events[id].TimesSetAt; got == nil || !got.Equal(*set) {
		t.Errorf("Google's echo under the zone's other name set the time again: %v, was %v", got, set)
	}
}

// An occurrence Google moved comes in as an override whose time was set by
// the pull: its guests' answers read as awaiting; one Google moves again is
// set again (CR-555 NB3, CR-554 N1's NB).
func TestAnOccurrenceGoogleMovedAsksTheGuestsAgain(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	lon := zone(t, "Europe/London")
	sam, maya := h.member("Sam"), h.member("Maya")
	e := h.series(sam, "Stand-up", "FREQ=WEEKLY", time.Date(2026, 10, 20, 9, 15, 0, 0, lon), 15, maya)
	if _, err := h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	series := h.store.events[uuid.MustParse(e.ID)]
	rid := time.Date(2026, 10, 27, 9, 15, 0, 0, lon).UTC()
	pull := func(start time.Time) *models.Event {
		t.Helper()
		h.clock = h.clock.Add(time.Minute)
		ev := ICS.Event{Summary: series.Title, Start: start, End: start.Add(15 * time.Minute), Zone: "Europe/London", RecurrenceID: &rid}
		if got := h.s.takeRemoteInstance(ctx, uuid.Nil, series, ev, h.clock, false); got != instanceInStep {
			t.Fatalf("the pulled instance: %v", got)
		}
		o, err := h.store.overrideAt(ctx, series.ID, rid)
		if err != nil || o == nil {
			t.Fatalf("no override for the pulled instance: %v", err)
		}
		return o
	}
	o := pull(time.Date(2026, 10, 27, 11, 15, 0, 0, lon))
	if o.TimesSetAt == nil || !o.TimesSetAt.Equal(h.clock) {
		t.Errorf("the occurrence Google moved came in with times set at %v, want %v", o.TimesSetAt, h.clock)
	}
	in := h.between(maya, time.Date(2026, 10, 26, 0, 0, 0, 0, lon), time.Date(2026, 10, 28, 0, 0, 0, 0, lon))
	if len(in) != 1 {
		t.Fatalf("%d instances on the 27th", len(in))
	}
	if a := answerFor(&in[0], "Maya"); a == nil || a.Response != responseNeedsAction {
		t.Errorf("Maya's yes for the old time of the occurrence Google moved: %+v", a)
	}
	o = pull(time.Date(2026, 10, 27, 12, 15, 0, 0, lon))
	if o.TimesSetAt == nil || !o.TimesSetAt.Equal(h.clock) {
		t.Errorf("an override Google moved again has times set at %v, want %v", o.TimesSetAt, h.clock)
	}
}

// guestSeries is Sam's weekly stand-up from 20 Oct, which its guests Ana and
// Ben may change, both of whom said yes to all of it, a minute ago.
func guestSeries(t *testing.T, h *harness) (sam, ana, ben *model.UserInfo, e *Event) {
	t.Helper()
	ctx := context.Background()
	lon := zone(t, "Europe/London")
	sam, ana, ben = h.member("Sam"), h.member("Ana"), h.member("Ben")
	e = h.series(sam, "Stand-up", "FREQ=WEEKLY", time.Date(2026, 10, 20, 9, 15, 0, 0, lon), 15, ana, ben)
	h.store.events[uuid.MustParse(e.ID)].GuestsCanModify = true
	for _, who := range []*model.UserInfo{ana, ben} {
		if _, err := h.s.Answer(ctx, who, e.ID, AnswerInput{Answer: Accepted}); err != nil {
			t.Fatal(err)
		}
	}
	h.clock = h.clock.Add(time.Minute)
	return sam, ana, ben, e
}

// moveOne moves the stand-up's i-th instance (0: 20 Oct), as who sees it,
// to start hour (London) that day, for scope.
func moveOne(t *testing.T, h *harness, who *model.UserInfo, i int, hour int, scope string) {
	t.Helper()
	lon := zone(t, "Europe/London")
	in := h.between(who, time.Date(2026, 10, 19, 0, 0, 0, 0, lon), time.Date(2026, 11, 11, 0, 0, 0, 0, lon))
	day := time.Date(2026, 10, 20, hour, 15, 0, 0, lon).AddDate(0, 0, 7*i)
	start, end := timed(day, 15, "Europe/London")
	if _, err := h.s.Update(context.Background(), who, in[i].ID, EventPatch{Sequence: seq(in[i].Sequence), Scope: scope, Start: &start, End: &end}); err != nil {
		t.Fatalf("%s moving instance %d (%s): %v", who.UserDgraphInfo.Uuid, i, scope, err)
	}
	h.clock = h.clock.Add(time.Minute)
}

// answersAt is name's answer on each of the stand-up's four instances, as
// who reads them.
func answersAt(t *testing.T, h *harness, who *model.UserInfo, name string) []string {
	t.Helper()
	lon := zone(t, "Europe/London")
	in := h.between(who, time.Date(2026, 10, 19, 0, 0, 0, 0, lon), time.Date(2026, 11, 11, 0, 0, 0, 0, lon))
	out := make([]string, len(in))
	for i := range in {
		if a := answerFor(&in[i], name); a != nil {
			out[i] = a.Response
		}
	}
	return out
}

// A guest who moves one occurrence alone keeps their answer for that
// occurrence alone, as its own answer row: their series answer is untouched,
// so an occurrence someone else moved since still asks them (CR-555 N2, the
// 555 scenario).
func TestAOneOccurrenceMoveKeepsTheMoverForThatOccurrenceAlone(t *testing.T) {
	h := newHarness(t)
	sam, ana, _, e := guestSeries(t, h)
	series := uuid.MustParse(e.ID)
	given := *answerOf(h.store.guests[series], memberKey(ana)).RespondedAt
	moveOne(t, h, sam, 1, 11, ScopeThis)
	moveOne(t, h, ana, 2, 11, ScopeThis)
	moved := h.clock.Add(-time.Minute)
	if got := answersAt(t, h, ana, "Ana"); strings.Join(got, ",") != "accepted,needs_action,accepted,accepted" {
		t.Errorf("Ana's answers after Sam moved the 27th and she moved the 3rd: %v", got)
	}
	if got := answersAt(t, h, sam, "Ben"); got[2] != responseNeedsAction {
		t.Errorf("Ben after Ana moved the 3rd: %v", got)
	}
	if mine := answerOf(h.store.guests[series], memberKey(ana)); mine.RespondedAt == nil || !mine.RespondedAt.Equal(given) {
		t.Errorf("Ana's series answer was re-timed to %v (given %v): it would stand for the 27th", mine.RespondedAt, given)
	}
	var own []models.InstanceAnswer
	for _, a := range h.store.answered {
		if a.EventID == series && a.UserID != nil && *a.UserID == personOf(ana) {
			own = append(own, a)
		}
	}
	if len(own) != 1 || own[0].Response != responseAccepted || !own[0].RespondedAt.Equal(moved) {
		t.Errorf("Ana's own answer for the 3rd: %+v, want one yes at %v", own, moved)
	}
}

// A guest who moves the whole series keeps their series answer only when it
// stands on every occurrence left at its own time; otherwise they are asked
// again like anyone (CR-555 N2, lead ruling C).
func TestMovingAllKeepsTheMoverOnlyWhereTheirAnswerStands(t *testing.T) {
	h := newHarness(t)
	_, ana, _, _ := guestSeries(t, h)
	moveOne(t, h, ana, 0, 10, ScopeAll)
	if got := answersAt(t, h, ana, "Ana"); strings.Join(got, ",") != "accepted,accepted,accepted,accepted" {
		t.Errorf("Ana moved all of it, nothing moved by hand: %v", got)
	}

	h = newHarness(t)
	sam, ana, _, _ := guestSeries(t, h)
	moveOne(t, h, sam, 1, 12, ScopeThis)
	moveOne(t, h, ana, 0, 10, ScopeAll)
	if got := answersAt(t, h, ana, "Ana"); got[1] != responseNeedsAction || got[0] != responseNeedsAction {
		t.Errorf("Ana moved all of it while the 27th keeps Sam's time: %v, want asked again everywhere", got)
	}

	// Ana answered the 27th alone after Sam moved it, so that occurrence holds
	// her own answer and does not block the keep. She lengthens all of it with
	// the start kept (so no override is re-keyed): her yes stays on the rest,
	// her own answer stays on the 27th, and Ben is asked again (CR-559 F1).
	h = newHarness(t)
	sam, ana, ben, _ := guestSeries(t, h)
	moveOne(t, h, sam, 1, 12, ScopeThis)
	answerOne(t, h, ana, 1, Tentative)
	lengthenAll(t, h, ana, 30)
	if got := answersAt(t, h, ana, "Ana"); strings.Join(got, ",") != "accepted,tentative,accepted,accepted" {
		t.Errorf("Ana lengthened all of it after answering the 27th alone: %v, want her yes kept and her own answer on the 27th", got)
	}
	if got := answersAt(t, h, ben, "Ben"); got[0] != responseNeedsAction || got[2] != responseNeedsAction || got[3] != responseNeedsAction {
		t.Errorf("Ben after Ana lengthened all of it: %v, want asked again", got)
	}
}

// A mover whose own answer stands on the occurrence they move keeps it, even
// when their series answer no longer stands there: Sam moved the 27th, Ana
// then answered it alone and moves it alone. Ben is asked again (CR-559 m555).
func TestAMoverKeepsTheirOwnOccurrenceAnswerAfterSomeoneElseMovedIt(t *testing.T) {
	h := newHarness(t)
	sam, ana, ben, _ := guestSeries(t, h)
	moveOne(t, h, sam, 1, 11, ScopeThis)
	answerOne(t, h, ana, 1, Tentative)
	if got := answersAt(t, h, ana, "Ana"); got[1] != responseTentative {
		t.Fatalf("Ana's own answer for the 27th before her move: %v", got)
	}
	moveOne(t, h, ana, 1, 12, ScopeThis)
	if got := answersAt(t, h, ana, "Ana"); got[1] != responseTentative {
		t.Errorf("Ana moved the 27th she answered alone: %v, want her tentative kept", got)
	}
	if got := answersAt(t, h, ben, "Ben"); got[1] != responseNeedsAction {
		t.Errorf("Ben after Ana moved the 27th: %v, want asked again", got)
	}
}

// answerOne answers the stand-up's i-th instance alone, as who.
func answerOne(t *testing.T, h *harness, who *model.UserInfo, i int, answer Answer) {
	t.Helper()
	lon := zone(t, "Europe/London")
	in := h.between(who, time.Date(2026, 10, 19, 0, 0, 0, 0, lon), time.Date(2026, 11, 11, 0, 0, 0, 0, lon))
	if _, err := h.s.Answer(context.Background(), who, in[i].ID, AnswerInput{Answer: answer, Scope: ScopeThis}); err != nil {
		t.Fatalf("%s answering instance %d alone: %v", who.UserDgraphInfo.Uuid, i, err)
	}
	h.clock = h.clock.Add(time.Minute)
}

// lengthenAll makes all of the stand-up minutes long, as who, from instance
// 0: the start stays, so only the end moves and no override is re-keyed.
func lengthenAll(t *testing.T, h *harness, who *model.UserInfo, minutes int) {
	t.Helper()
	lon := zone(t, "Europe/London")
	in := h.between(who, time.Date(2026, 10, 19, 0, 0, 0, 0, lon), time.Date(2026, 11, 11, 0, 0, 0, 0, lon))
	start, end := timed(time.Date(2026, 10, 20, 9, 15, 0, 0, lon), minutes, "Europe/London")
	if _, err := h.s.Update(context.Background(), who, in[0].ID, EventPatch{Sequence: seq(in[0].Sequence), Scope: ScopeAll, Start: &start, End: &end}); err != nil {
		t.Fatalf("%s lengthening all of it: %v", who.UserDgraphInfo.Uuid, err)
	}
	h.clock = h.clock.Add(time.Minute)
}

// "This and following" keeps the mover's answer only when it stands on every
// later occurrence the new series carries at its own time (lead ruling C).
func TestThisAndFollowingKeepsTheMoverOnlyWhereTheirAnswerStands(t *testing.T) {
	h := newHarness(t)
	_, ana, _, _ := guestSeries(t, h)
	moveOne(t, h, ana, 1, 10, ScopeFollowing)
	if got := answersAt(t, h, ana, "Ana"); got[1] != responseAccepted || got[2] != responseAccepted {
		t.Errorf("Ana moved this and following, nothing moved by hand: %v", got)
	}

	h = newHarness(t)
	sam, ana, ben, _ := guestSeries(t, h)
	moveOne(t, h, sam, 2, 12, ScopeThis)
	moveOne(t, h, ana, 1, 10, ScopeFollowing)
	if got := answersAt(t, h, ana, "Ana"); got[1] != responseNeedsAction || got[2] != responseNeedsAction {
		t.Errorf("Ana moved this and following while the 3rd keeps Sam's time: %v, want asked again", got)
	}
	if got := answersAt(t, h, ben, "Ben"); got[1] != responseNeedsAction {
		t.Errorf("Ben after Ana's split: %v", got)
	}
}

// A client re-sending a stored time with digits below a microsecond is no
// move: nobody is asked again (CR-555 NB1).
func TestReSendingAStoredTimeIsNoMove(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya := h.member("Sam"), h.member("Maya")
	e := h.create(sam, "Design review", maya)
	if _, err := h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Minute)
	start, end := timed(time.Date(2026, 10, 16, 9, 15, 0, 500, time.UTC), 15, "Europe/London")
	got, err := h.s.Update(ctx, sam, e.ID, EventPatch{Sequence: &e.Sequence, Start: &start, End: &end})
	if err != nil {
		t.Fatal(err)
	}
	if row := h.store.events[uuid.MustParse(e.ID)]; row.TimesSetAt != nil {
		t.Errorf("a re-sent time set the time at %v", row.TimesSetAt)
	}
	if a := answerFor(got, "Maya"); a == nil || a.Response != responseAccepted {
		t.Errorf("Maya after a re-sent time: %+v", a)
	}
}

// An earlier answer with no recorded time says no time, never year 1
// (CR-555 NB2, CR-554 NB1).
func TestAnEarlierAnswerWithNoTimeSaysNone(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya := h.member("Sam"), h.member("Maya")
	e := h.create(sam, "Design review", maya)
	id := uuid.MustParse(e.ID)
	h.store.mu.Lock()
	if g := answerOf(h.store.guests[id], memberKey(maya)); g != nil {
		g.Response, g.RespondedAt = responseAccepted, nil
	}
	h.store.mu.Unlock()
	h.clock = h.clock.Add(time.Minute)
	start, end := timed(time.Date(2026, 10, 16, 11, 15, 0, 0, time.UTC), 15, "Europe/London")
	got, err := h.s.Update(ctx, sam, e.ID, EventPatch{Sequence: &e.Sequence, Start: &start, End: &end})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(answerFor(got, "Maya"))
	if !strings.Contains(string(b), `"earlier_answer"`) || strings.Contains(string(b), "0001-01-01") {
		t.Errorf("Maya's earlier answer with no time: %s", b)
	}
}

// memberKey is who's key as a member guest.
func memberKey(who *model.UserInfo) models.GuestKey {
	id := personOf(who)
	return models.GuestKey{UserID: &id}
}

// A mover's keep whose read of their answer for the occurrence fails fails
// the move, rather than keeping their series answer (CR-554 NB3, CR-555 NB5).
func TestAMoversKeepFailsCleanlyWhenItsReadFails(t *testing.T) {
	h := newHarness(t)
	_, ana, _, e := guestSeries(t, h)
	series := h.store.events[uuid.MustParse(e.ID)]
	inst := madeInstance(series, time.Date(2026, 10, 27, 9, 15, 0, 0, time.UTC))
	h.store.failNext = map[string]error{"instanceAnswers": errors.New("connection reset")}
	at := h.clock
	k, err := h.s.moversKeep(context.Background(), inst, h.store.guests[series.ID], personOf(ana), uuid.New(), &at)
	if err == nil || k != nil {
		t.Errorf("a failed read kept %+v, %v; want the error", k, err)
	}
}
