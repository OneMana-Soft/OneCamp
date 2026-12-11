package Calendar

// The calendar's change rule for what an event's call made (meet-02), asked
// for a page of events at once (MAIN CR 4970, 9 Dec 2026): Settings > Archive
// restores and lists a page of recordings filed under events, each only for
// an admin who may change its event, and asks the rule once for the page,
// never once an event. CallArtefactKeysToChange asks it for its one id, so
// the page and the single event are decided by one rule.

import (
	"context"
	"time"

	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// changeVerdict is what changeable answers for one ref: the occurrence it
// names (an override's own id: the instance it is), and nil when who may
// change the event that holds its call, or why not, in the words the /event
// routes use.
type changeVerdict struct {
	inst instance
	err  error
}

// changeable is the change rule for each of refs (an event's or a series'
// uuid, an override's own id, an instance's ref), keyed as given: resolve's
// rule for someone on the occurrence (occurrenceOf), over a page read at once
// (pageOf), then mayChange on the event that holds its call (its organiser,
// or a guest the organiser lets change it; an instance's is its series').
// Two reads however many refs: the events with their series and the
// overrides of the instances named, then their guests. A ref that isn't an
// event id answers resolve's input error. The one rule for
// CallArtefactKeysToChange and EventsTheyMayChange.
func (s *service) changeable(ctx context.Context, who *model.UserInfo, refs []string) (map[string]changeVerdict, error) {
	page, err := s.pageOf(ctx, refs)
	if err != nil {
		return nil, err
	}
	person := personOf(who)
	out := make(map[string]changeVerdict, len(refs))
	for _, ref := range refs {
		inst, guests, err := page.occurrenceIn(who, ref)
		if err == nil {
			owner := inst.owner()
			err = mayChange(roleOf(owner, guests, person), owner)
		}
		out[ref] = changeVerdict{inst: inst, err: err}
	}
	return out, nil
}

// EventsTheyMayChange is which of events (each an event's uuid or an
// instance's ref) who may change, by changeable, keyed as given: the events
// whose calls' recordings are theirs to delete and bring back, so Settings >
// Archive restores and lists those alone (business/Archive
// recordingReach.go). ready's error while the calendar's store is off.
func (s *service) EventsTheyMayChange(ctx context.Context, who *model.UserInfo, events []string) (map[string]bool, error) {
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	verdicts, err := s.changeable(ctx, who, events)
	if err != nil {
		return nil, err
	}
	may := map[string]bool{}
	for ref, v := range verdicts {
		if v.err == nil {
			may[ref] = true
		}
	}
	return may, nil
}

// pageRows are a page of events read at once (pageOf) and their guests, to
// find occurrences in without another read (occurrenceIn).
type pageRows struct {
	byID      map[uuid.UUID]*models.Event
	overrides map[overrideKey]*models.Event
	guests    map[uuid.UUID][]models.Attendee
}

// overrideKey is an override by its series and its instance's start
// (UnixNano: equal where the store's read finds them equal).
type overrideKey struct {
	series uuid.UUID
	at     int64
}

// pageOf reads the rows refs name, in two reads however many: the events
// (an event's or a series' uuid, an override's own id and its series, an
// instance's series and the override at its start), then each one's guests.
// A ref that isn't an event id reads nothing.
func (s *service) pageOf(ctx context.Context, refs []string) (pageRows, error) {
	page := pageRows{byID: map[uuid.UUID]*models.Event{}, overrides: map[overrideKey]*models.Event{}}
	var ids, series []uuid.UUID
	var rids []time.Time
	seen := map[uuid.UUID]bool{}
	for _, ref := range refs {
		id, rid, err := parseRef(ref)
		if err != nil {
			continue
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		if rid != nil {
			series, rids = append(series, id), append(rids, *rid)
		}
	}
	if len(ids) == 0 {
		return page, nil
	}
	rows, err := s.store.eventsWithSeries(ctx, ids, series, rids)
	if err != nil {
		return pageRows{}, err
	}
	for _, e := range rows {
		page.byID[e.ID] = e
		if e.SeriesID != nil && e.RecurrenceID != nil {
			page.overrides[overrideKey{*e.SeriesID, e.RecurrenceID.UnixNano()}] = e
		}
	}
	if page.guests, err = s.store.attendees(ctx, idsOf(rows)); err != nil {
		return pageRows{}, err
	}
	return page, nil
}

// occurrenceIn is resolve over the page: the occurrence ref names, and its
// owner's guests, for someone on it (occurrenceOf); an override's own id is
// the instance it is.
func (p pageRows) occurrenceIn(who *model.UserInfo, ref string) (instance, []models.Attendee, error) {
	id, rid, err := parseRef(ref)
	if err != nil {
		return instance{}, nil, err
	}
	e, guests, err := p.liveRow(id)
	if err != nil {
		return instance{}, nil, err
	}
	if rid == nil && e.SeriesID != nil {
		return p.occurrenceIn(who, instanceRef(*e.SeriesID, *e.RecurrenceID, false))
	}
	return occurrenceOf(who, e, guests, rid, p.overrideIn)
}

// liveRow is the page's live event with this id and its guests, as the
// store's load answers: ErrEventNotFound for one in the trash or not there.
func (p pageRows) liveRow(id uuid.UUID) (*models.Event, []models.Attendee, error) {
	e := p.byID[id]
	if e == nil || e.DeletedAt != nil {
		return nil, nil, ErrEventNotFound
	}
	return e, p.guests[id], nil
}

// overrideIn is the page's override of series' instance at at, live or not;
// nil for none.
func (p pageRows) overrideIn(series uuid.UUID, at time.Time) (*models.Event, error) {
	return p.overrides[overrideKey{series, at.UnixNano()}], nil
}
