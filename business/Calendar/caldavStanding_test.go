package Calendar

// V-816 over CalDAV (CAL137-G16FIX): an answer a move left standing or
// stale is read the one way an app meets it, as the GET serves it.

import (
	"context"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
)

// The etag is of what the GET serves: an answer a move made stale is served
// as awaiting, so its etag is not that of the same answer standing, and a
// guest who answers again after the move changes it (mF1).
func TestAnAnswerAMoveLeftStaleIsNotTheETagOfOneStanding(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sam, maya := h.member("Sam"), h.member("Maya")
	e := h.create(sam, "Design review", maya)
	if _, err := h.s.Answer(ctx, maya, e.ID, AnswerInput{Answer: Accepted}); err != nil {
		t.Fatal(err)
	}
	row := *h.store.events[uuid.MustParse(e.ID)]
	decided := map[uuid.UUID]accessBusiness.Decision{row.CalendarID: {Level: accessBusiness.LevelEdit}}
	etag := func(timesSetAt *time.Time) string {
		t.Helper()
		r := row
		r.TimesSetAt = timesSetAt
		read, err := h.s.davTags(ctx, personOf(sam), []*models.Event{&r}, decided)
		if err != nil {
			t.Fatal(err)
		}
		return read.tags[r.ID].etag
	}
	movedAfter := h.clock.Add(time.Hour)
	if standing, stale := etag(nil), etag(&movedAfter); standing == "" || standing == stale {
		t.Errorf("an answer a move left stale has the etag of one standing: %s", stale)
	}
}
