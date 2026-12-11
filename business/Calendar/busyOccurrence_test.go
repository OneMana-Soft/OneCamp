package Calendar

// V-1698 (CR-760 F2): "Find a better time" leaves the meeting being moved out
// of who is busy at its own time (BusyOptions.Except). These rows take one
// occurrence of a repeating meeting as "Find a better time" gets it from the
// store (calendarEventFor -> GetEvent -> legacyGet, by the id the calendar
// lists it under) and read the real ReadBusy over the store's own busy events
// (busyEvents, what calendarEventsOf reads when reads come from the store):
// without a Google copy, and with one.

import (
	"context"
	"strings"
	"testing"
	"time"

	integrationBusiness "github.com/akashc777/OneCamp/business/Integration"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// readsBusyFromStore points ReadBusy at h's store, as calendarEventsOf does
// when reads come from the store, and everyone's Google busy times at google.
func readsBusyFromStore(t *testing.T, h *harness, google []integrationBusiness.BusySpan) {
	t.Helper()
	prevEvents, prevGoogle := eventsOf, googleBusyOf
	t.Cleanup(func() { eventsOf, googleBusyOf = prevEvents, prevGoogle })
	eventsOf = func(ctx context.Context, userUUID string, from, to *time.Time) ([]*dgraphStruct.DgraphEvent, error) {
		return h.s.busyEvents(ctx, userUUID, *from, *to)
	}
	googleBusyOf = func(context.Context, uuid.UUID, time.Time, time.Time) ([]integrationBusiness.BusySpan, error) {
		return google, nil
	}
}

// spansSaid is intervals as "Tue 20 Oct 09:15-09:30, ..." in UTC.
func spansSaid(in []Interval) string {
	var out []string
	for _, iv := range in {
		out = append(out, iv.Start.UTC().Format("Mon 2 Jan 15:04")+"-"+iv.End.UTC().Format("15:04"))
	}
	return strings.Join(out, ", ")
}

// weeklyStandUp is Sam's weekly stand-up with Maya, starting the Tuesday after
// the harness's clock, and its first three occurrences as Sam's calendar
// lists them, over [from, to).
func weeklyStandUp(t *testing.T, h *harness) (sam, maya *model.UserInfo, series *Event, in []Event, from, to time.Time) {
	t.Helper()
	lon := zone(t, "Europe/London")
	day := h.clock.In(lon)
	for day.Weekday() != time.Tuesday {
		day = day.AddDate(0, 0, 1)
	}
	first := time.Date(day.Year(), day.Month(), day.Day(), 9, 15, 0, 0, lon)
	sam, maya = h.member("Sam"), h.member("Maya")
	series = h.series(sam, "Stand-up", "FREQ=WEEKLY", first, 15, maya)
	from, to = first.AddDate(0, 0, -1), first.AddDate(0, 0, 15)
	in = h.between(sam, from, to)
	if len(in) != 3 {
		t.Fatalf("Sam's calendar lists %d occurrences, want 3", len(in))
	}
	return sam, maya, series, in, from, to
}

func occurrenceSpan(e Event) Interval { return Interval{Start: *e.Start.At, End: *e.End.At} }

// (i) No Google copy: the occurrence being moved is no clash with itself, for
// the organiser and the guest alike; the other occurrences still are.
func TestTheMovedOccurrenceIsNoClashWithItself(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya, _, in, from, to := weeklyStandUp(t, h)
	moving, err := h.s.legacyGet(ctx, sam, in[1].ID)
	if err != nil || moving.Uuid != in[1].ID {
		t.Fatalf("the occurrence as Find a better time gets it: %+v %v", moving, err)
	}
	readsBusyFromStore(t, h, nil)
	all := spansSaid([]Interval{occurrenceSpan(in[0]), occurrenceSpan(in[1]), occurrenceSpan(in[2])})
	others := spansSaid([]Interval{occurrenceSpan(in[0]), occurrenceSpan(in[2])})
	for _, who := range []string{sam.UserDgraphInfo.Uuid, maya.UserDgraphInfo.Uuid} {
		b, err := ReadBusy(ctx, who, from, to, BusyOptions{})
		if err != nil || spansSaid(b.Intervals) != all {
			t.Fatalf("busy with nothing left out: %s %v, want every occurrence: %s", spansSaid(b.Intervals), err, all)
		}
		b, err = ReadBusy(ctx, who, from, to, BusyOptions{Except: moving})
		if err != nil || spansSaid(b.Intervals) != others {
			t.Errorf("busy with the occurrence being moved left out: %s %v, want only the others: %s", spansSaid(b.Intervals), err, others)
		}
	}
}

// (ii) With a Google copy (the series' GoogleEventID): Google's busy time for
// the occurrence being moved comes out with it; Google's for the others stays.
func TestTheMovedOccurrenceWithAGoogleCopyIsNoClashWithItself(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya, series, in, from, to := weeklyStandUp(t, h)
	h.store.events[uuid.MustParse(series.ID)].GoogleEventID = "g-standup"
	moving, err := h.s.legacyGet(ctx, sam, in[1].ID)
	if err != nil || moving.Uuid != in[1].ID || moving.GoogleCalendarEventId == nil || *moving.GoogleCalendarEventId != "g-standup" {
		t.Fatalf("the occurrence as Find a better time gets it, with its series' Google copy: %+v %v", moving, err)
	}
	// Google's copy of the series, as FreeBusy says it: each occurrence's time.
	var google []integrationBusiness.BusySpan
	for _, e := range in {
		google = append(google, integrationBusiness.BusySpan{Start: *e.Start.At, End: *e.End.At})
	}
	readsBusyFromStore(t, h, google)
	others := spansSaid([]Interval{occurrenceSpan(in[0]), occurrenceSpan(in[2])})
	for _, who := range []string{sam.UserDgraphInfo.Uuid, maya.UserDgraphInfo.Uuid} {
		b, err := ReadBusy(ctx, who, from, to, BusyOptions{Except: moving})
		if err != nil || spansSaid(b.Intervals) != others {
			t.Errorf("busy with the occurrence and its Google copy left out: %s %v, want only the others: %s", spansSaid(b.Intervals), err, others)
		}
	}
}

// (iii) The meeting named by its series' own id (no "_<rid>": an old link, or
// the series itself), which resolve gives at its first occurrence's times:
// moving it moves every occurrence (ConfirmReschedule moves a plain id as the
// whole series), so none of them is a clash with it, for the organiser and
// the guest alike; another meeting still is.
func TestTheSeriesNamedByItsOwnIdIsNoClashWithItself(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya, series, in, from, to := weeklyStandUp(t, h)
	moving, err := h.s.legacyGet(ctx, sam, series.ID)
	if err != nil || moving.Uuid != series.ID || moving.StartTime == nil || !moving.StartTime.Equal(*in[0].Start.At) {
		t.Fatalf("the series as Find a better time gets it by its own id, at its first occurrence: %+v %v", moving, err)
	}
	review := h.series(sam, "Review", "", in[0].Start.At.Add(2*time.Hour), 30)
	readsBusyFromStore(t, h, nil)
	want := map[string]string{
		sam.UserDgraphInfo.Uuid:  spansSaid([]Interval{occurrenceSpan(*review)}),
		maya.UserDgraphInfo.Uuid: "",
	}
	for who, others := range want {
		b, err := ReadBusy(ctx, who, from, to, BusyOptions{Except: moving})
		if err != nil || spansSaid(b.Intervals) != others {
			t.Errorf("busy with the series being moved left out: %s %v, want only other meetings: %q", spansSaid(b.Intervals), err, others)
		}
	}
}

// (iv) An occurrence changed on its own (an override, which keeps no Google id
// of its own: newOverride) of a series with a Google copy: Google's busy time
// for it comes out with it, as for an unchanged one; Google's for the others
// stays.
func TestAChangedOccurrenceWithAGoogleCopyIsNoClashWithItself(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya, series, in, from, to := weeklyStandUp(t, h)
	h.store.events[uuid.MustParse(series.ID)].GoogleEventID = "g-standup"
	title := "Stand-up (demo day)"
	if _, err := h.s.Update(ctx, sam, in[1].ID, EventPatch{Sequence: &in[1].Sequence, Title: &title, Scope: ScopeThis}); err != nil {
		t.Fatalf("changing one occurrence on its own: %v", err)
	}
	moving, err := h.s.legacyGet(ctx, sam, in[1].ID)
	if err != nil || moving.Uuid != in[1].ID || moving.Title != title || moving.StartTime == nil || !moving.StartTime.Equal(*in[1].Start.At) {
		t.Fatalf("the changed occurrence as Find a better time gets it, at its own time: %+v %v", moving, err)
	}
	// Google's copy of the series, as FreeBusy says it: each occurrence's time.
	var google []integrationBusiness.BusySpan
	for _, e := range in {
		google = append(google, integrationBusiness.BusySpan{Start: *e.Start.At, End: *e.End.At})
	}
	readsBusyFromStore(t, h, google)
	others := spansSaid([]Interval{occurrenceSpan(in[0]), occurrenceSpan(in[2])})
	for _, who := range []string{sam.UserDgraphInfo.Uuid, maya.UserDgraphInfo.Uuid} {
		b, err := ReadBusy(ctx, who, from, to, BusyOptions{Except: moving})
		if err != nil || spansSaid(b.Intervals) != others {
			t.Errorf("busy with the changed occurrence and its Google copy left out: %s %v, want only the others: %s", spansSaid(b.Intervals), err, others)
		}
	}
}
