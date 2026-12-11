package Calendar

import (
	"testing"

	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
)

// V-1327: who an iCalendar write is for picks the guests it lists. A reader
// sees them as the web does (guestsShown): a guest with the list hidden
// only their own row, the organiser every guest. The retention hold's
// compliance record keeps every guest. A reader path with no reader (and
// the zero audience) lists none, whether the organiser shows the list or
// not: no zero value ever means "every guest".
func TestICSAudiencePicksTheGuestsItLists(t *testing.T) {
	ana, ben, cara := uuid.New(), uuid.New(), uuid.New()
	all := []models.Attendee{{UserID: &ben}, {UserID: &cara}, {Email: "dora@outside.test"}}
	hidden := &models.Event{ID: uuid.New(), CreatedBy: ana}
	shown := &models.Event{ID: uuid.New(), CreatedBy: ana, GuestsCanSeeGuests: true}

	if got := icsForReader(ben).guestsOf(hidden, all); len(got) != 1 || got[0].UserID == nil || *got[0].UserID != ben {
		t.Errorf("a guest with the list hidden sees %d guests, want only their own row", len(got))
	}
	if got := icsForReader(ana).guestsOf(hidden, all); len(got) != len(all) {
		t.Errorf("the organiser sees %d of %d guests with the list hidden", len(got), len(all))
	}
	if got := icsForReader(ben).guestsOf(shown, all); len(got) != len(all) {
		t.Errorf("a guest with the list shown sees %d of %d guests", len(got), len(all))
	}
	for _, e := range []*models.Event{hidden, shown} {
		if got := icsForCompliance().guestsOf(e, all); len(got) != len(all) {
			t.Errorf("the compliance record (list shown %v) keeps %d of %d guests", e.GuestsCanSeeGuests, len(got), len(all))
		}
		if got := icsForReader(uuid.Nil).guestsOf(e, all); len(got) != 0 {
			t.Errorf("a reader path with no reader (list shown %v) lists %d guests, want none", e.GuestsCanSeeGuests, len(got))
		}
		if got := (icsAudience{}).guestsOf(e, all); len(got) != 0 {
			t.Errorf("the zero audience (list shown %v) lists %d guests, want none", e.GuestsCanSeeGuests, len(got))
		}
	}
}
