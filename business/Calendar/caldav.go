package Calendar

// CalDAV read (gcal-8 H5a): what a calendar app signed in with a member's
// API token sees, which is what that member's calendar shows them. Their
// calendars are the calendar list's (Calendars: their own, those shared with
// them and each project's they may see, never one seen only as busy, which
// is still read by its path, nor one they subscribe to, which a feed never
// serves either); each calendar's events are the feed's read of it
// (feedCalendar, then rangeOnEachCalendar over everything, at most
// maxExportEvents on each calendar); each event is written by the one writer
// of events (icsOf), masked as a feed masks it (hiddenFrom, busyICS), with no
// alarms (the app keeps its own). Read only.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	ICS "github.com/akashc777/OneCamp/business/ICS"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// How much of a calendar's events a CalDAV reader sees: everything (they
// may change it), all but the details of others' private events (they may
// see it), or when it is busy (they see it only as busy).
const (
	davFull = "full"
	davView = "view"
	davBusy = "busy"
)

// DAVCalendar is a calendar as CalDAV lists it to its reader: CTag moves
// whenever anything on it, or how much of it they may see, does.
type DAVCalendar struct {
	ID, Name, CTag string
	// MayAdd is whether the member may add events to it (gcal-8 H6).
	MayAdd bool
}

// DAVItem is an event on a calendar as CalDAV lists it: its id and etag.
type DAVItem struct {
	ID   string
	ETag string
}

// davViewOf is how much of a calendar's events its decision shows. Pure.
func davViewOf(d accessBusiness.Decision) string {
	switch {
	case busyOnly(d):
		return davBusy
	case d.Owner || d.Level >= accessBusiness.LevelEdit:
		return davFull
	}
	return davView
}

// davETag is an event's etag: its id, its latest change (its own or an
// instance's), how much of it the reader sees (busy when hiddenFrom masks
// it) and the answers of the guests it shows the reader (davAnswers; "" for
// a Busy block, which shows none), so it moves whenever the iCalendar a GET
// writes does, and only then. Pure.
func davETag(id uuid.UUID, changed time.Time, view, answers string) string {
	sum := sha256.Sum256([]byte(id.String() + "|" + strconv.FormatInt(changed.UnixNano(), 10) + "|" + view + "|" + answers))
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

// davAnswers is an event's guests and each one's answer, in one order: an
// answer leaves the event's own change time as it was (it is the guest's),
// but the iCalendar carries it as PARTSTAT. Pure.
func davAnswers(guests []models.Attendee) string {
	each := make([]string, 0, len(guests))
	for _, g := range guests {
		who := g.Email
		if g.UserID != nil {
			who = g.UserID.String()
		}
		each = append(each, who+"="+g.Response)
	}
	slices.Sort(each)
	return strings.Join(each, ",")
}

// davCTag is a calendar's ctag from the etags of what is on it. Pure.
func davCTag(view string, etags []string) string {
	slices.Sort(etags)
	sum := sha256.Sum256([]byte(view + "|" + strings.Join(etags, ",")))
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}

// DAVCalendars are the calendars who sees in their calendar list, less those
// they subscribe to (a feed of one is refused: errFeedOfSubscribed), each
// with the ctag its own listing (DAVItems) gives it, over the same rows: at
// most maxExportEvents on each. However many calendars: the list's reads,
// one read of what is on them all, one of the guests of what is shown and
// one of the instances of any of their series (each only when there is
// one), then every ctag in memory.
func (s *service) DAVCalendars(ctx context.Context, who *model.UserInfo) ([]DAVCalendar, error) {
	listed, err := s.Calendars(ctx, who)
	if err != nil {
		return nil, err
	}
	listed = slices.DeleteFunc(listed, func(c CalendarView) bool { return c.Kind == kindSubscribed })
	ids := make([]uuid.UUID, 0, len(listed))
	for _, c := range listed {
		if id, err := uuid.Parse(c.ID); err == nil {
			ids = append(ids, id)
		}
	}
	rows, err := s.store.rangeOnEachCalendar(ctx, ids, everything, maxExportEvents)
	if err != nil {
		return nil, err
	}
	on := map[string][]*models.Event{}
	for _, e := range rows {
		on[e.CalendarID.String()] = append(on[e.CalendarID.String()], e)
	}
	decided := make([]accessBusiness.Decision, len(listed))
	byCalendar := make(map[uuid.UUID]accessBusiness.Decision, len(listed))
	kept := make([][]*models.Event, len(listed))
	var shown []*models.Event
	for i, c := range listed {
		// A listed calendar is never busy-only: what its list says may be
		// done with it is the decision its own listing reads.
		decided[i] = accessBusiness.Decision{Level: accessBusiness.LevelView}
		if c.Access != "view" {
			decided[i].Level = accessBusiness.LevelEdit
		}
		if id, err := uuid.Parse(c.ID); err == nil {
			byCalendar[id] = decided[i]
		}
		kept[i] = davShown(on[c.ID], decided[i])
		shown = append(shown, kept[i]...)
	}
	read, err := s.davTags(ctx, personOf(who), shown, byCalendar)
	if err != nil {
		return nil, err
	}
	out := make([]DAVCalendar, 0, len(listed))
	for i, c := range listed {
		_, ctag := davItems(kept[i], read.tags, davViewOf(decided[i]))
		out = append(out, DAVCalendar{ID: c.ID, Name: c.Name, CTag: ctag, MayAdd: davMayAdd(decided[i], calendarOrigin{Source: c.Source, ReadOnly: c.ReadOnly})})
	}
	return out, nil
}

// davCalendar is a calendar who may read over CalDAV, the most they may
// see of it and its row: one they may have a feed of (feedCalendar), else
// not found.
func (s *service) davCalendar(ctx context.Context, who *model.UserInfo, id string) (uuid.UUID, accessBusiness.Decision, []models.Calendar, error) {
	if personOf(who) == uuid.Nil {
		return uuid.Nil, accessBusiness.Decision{}, nil, ErrEventNotFound
	}
	cal, d, cals, err := s.feedCalendar(ctx, subjectOf(who), id)
	if errors.Is(err, errFeedOfSubscribed) {
		return uuid.Nil, accessBusiness.Decision{}, nil, ErrEventNotFound
	}
	return cal, d, cals, err
}

// davSeen is a calendar who may read over CalDAV (decided d, its row in
// cals) and rows on it as its grid shows them (davShown), with what was
// read of them (davTags).
type davSeen struct {
	cal  uuid.UUID
	d    accessBusiness.Decision
	cals []models.Calendar
	rows []*models.Event
	read davRead
}

// davOn is who's calendar calendarID and what of it the window holds: one
// range read (at most maxExportEvents, as a feed), one of the guests and at
// most one of the series' instances.
func (s *service) davOn(ctx context.Context, who *model.UserInfo, calendarID string, w models.Window) (davSeen, error) {
	if err := s.ready(ctx); err != nil {
		return davSeen{}, err
	}
	cal, d, cals, err := s.davCalendar(ctx, who, calendarID)
	if err != nil {
		return davSeen{}, err
	}
	rows, err := s.store.rangeOnEachCalendar(ctx, []uuid.UUID{cal}, w, maxExportEvents)
	if err != nil {
		return davSeen{}, err
	}
	return s.davSeenOf(ctx, personOf(who), davSeen{cal: cal, d: d, cals: cals}, rows)
}

// davSeenOf is on with rows, those of them the grid shows, and their tags.
func (s *service) davSeenOf(ctx context.Context, me uuid.UUID, on davSeen, rows []*models.Event) (davSeen, error) {
	on.rows = davShown(rows, on.d)
	read, err := s.davTags(ctx, me, on.rows, map[uuid.UUID]accessBusiness.Decision{on.cal: on.d})
	on.read = read
	return on, err
}

// DAVListing is a calendar as a PROPFIND lists it: its name (as the
// calendar list names it; "Busy" for one seen only as busy), ctag, the
// events on it and, when asked, the sync token a sync starts from.
type DAVListing struct {
	Name, CTag, SyncToken string
	Items                 []DAVItem
	// MayAdd is whether the member may add events to it (gcal-8 H6).
	MayAdd bool
}

// davMayAdd is whether a calendar decided d, of origin o, takes the
// member's new events: the web's add rule (addable), which a PUT asks
// through writableCalendar. Pure.
func davMayAdd(d accessBusiness.Decision, o calendarOrigin) bool { return addable(d, o) == nil }

// DAVItems are the events on a calendar who may see, as its grid shows
// them: free time is left off a busy-only calendar, and others' private
// events are Busy blocks (hiddenFrom). One read of what is on it, one of
// their guests and one of its series' instances, if any, one of its name
// and, withToken, one of its tombstones (davSyncState).
func (s *service) DAVItems(ctx context.Context, who *model.UserInfo, calendarID string, withToken bool) (DAVListing, error) {
	on, err := s.davOn(ctx, who, calendarID, everything)
	if err != nil {
		return DAVListing{}, err
	}
	// Its row is read already (on.cals): a moved calendar's links are one
	// more read, any other's none.
	origins, err := s.originsOf(ctx, on.cals)
	if err != nil {
		return DAVListing{}, err
	}
	out := DAVListing{MayAdd: davMayAdd(on.d, origins[on.cal])}
	out.Items, out.CTag = davItems(on.rows, on.read.tags, davViewOf(on.d))
	if out.Name, err = s.davName(ctx, who, on); err != nil {
		return DAVListing{}, err
	}
	if withToken {
		// A token the calendar can't prove is left out (404 propstat; the
		// app keeps to ctags and etags), never a refusal of the listing.
		if _, _, out.SyncToken, err = s.davSyncState(ctx, personOf(who), on, ""); errors.Is(err, ErrSyncToken) {
			out.SyncToken, err = "", nil
		}
	}
	return out, err
}

// davName is the calendar's name as who's calendar list names it, read from
// its row (feedCalendar's) instead of the whole list: "Busy" for one they
// see only as busy, which the list leaves off.
func (s *service) davName(ctx context.Context, who *model.UserInfo, on davSeen) (string, error) {
	if busyOnly(on.d) {
		return "Busy", nil
	}
	for _, c := range on.cals {
		if c.ID == on.cal && c.Kind == "personal" && on.d.Owner {
			return "Personal", nil
		}
	}
	names, err := s.calendarNames(ctx, subjectOf(who), on.cals)
	return names[on.cal], err
}

// davItems is shown rows with their etags (davTags), and their calendar's
// ctag. Pure.
func davItems(rows []*models.Event, tags map[uuid.UUID]davTag, view string) ([]DAVItem, string) {
	out := make([]DAVItem, 0, len(rows))
	etags := make([]string, 0, len(rows))
	for _, e := range rows {
		tag := tags[e.ID].etag
		out = append(out, DAVItem{ID: davHref(e), ETag: tag})
		etags = append(etags, tag)
	}
	return out, davCTag(view, etags)
}

// DAVEvent is one event on a calendar who may see, as one iCalendar object
// (no METHOD: RFC 4791 4.1), and its etag: a Busy block where hiddenFrom
// says so, not found where DAVItems leaves it off, in the trash, an
// instance, or on another calendar. As a feed, it rings nothing (the app
// keeps its own reminders), and it is stamped when it last changed, so one
// etag always serves the same bytes. Its guests and instances are read once
// (davObjects).
func (s *service) DAVEvent(ctx context.Context, who *model.UserInfo, calendarID, eventID string) ([]byte, string, error) {
	got, err := s.DAVMultiget(ctx, who, calendarID, []string{eventID}, true)
	if err != nil {
		return nil, "", err
	}
	if len(got) == 0 {
		return nil, "", ErrEventNotFound
	}
	return got[0].ICS, got[0].ETag, nil
}

// DAVObject is an event as a CalDAV report answers it: its id, etag and,
// when asked, the iCalendar a GET of it serves.
type DAVObject struct {
	ID, ETag string
	ICS      []byte
}

// davObjects is on's rows as a report answers them, each with its etag
// and, withData, its iCalendar: written by the one writer of events
// (icsFrom, over the guests and instances davTags read), a Busy block where
// hiddenFrom says so, with no alarms and stamped when it last changed.
func (s *service) davObjects(ctx context.Context, me uuid.UUID, on davSeen, withData bool) ([]DAVObject, error) {
	var each [][]ICS.Event
	if withData && len(on.rows) > 0 {
		var err error
		if each, err = s.icsFrom(ctx, icsForReader(me), on.rows, on.read.overrides, on.read.guests, false); err != nil {
			return nil, err
		}
	}
	out := make([]DAVObject, 0, len(on.rows))
	for i, e := range on.rows {
		tag := on.read.tags[e.ID]
		o := DAVObject{ID: davHref(e), ETag: tag.etag}
		if each != nil {
			var evs []ICS.Event
			for _, ev := range each[i] {
				if tag.busy {
					ev = busyICS(ev)
				}
				ev.Alarms = nil
				ev.Stamp = tag.changed
				evs = append(evs, ev)
			}
			o.ICS = ICS.WriteMessage(ICS.Message{Events: evs})
		}
		out = append(out, o)
	}
	return out, nil
}

// davShown is rows as the grid shows them on a calendar decided d: all but
// free time on a busy-only calendar (freeTimeHidden), as a copy. What of
// them is a Busy block is hiddenFrom's, in davTags. Pure.
func davShown(rows []*models.Event, d accessBusiness.Decision) []*models.Event {
	return slices.DeleteFunc(slices.Clone(rows), func(e *models.Event) bool { return freeTimeHidden(e, d) })
}

// davTag is a shown event's etag, its latest change, the latest of that
// and its guests' (added, answered: a sync tells it again) and whether it
// is a Busy block to its reader.
type davTag struct {
	etag    string
	changed time.Time
	synced  time.Time
	busy    bool
}

// davRead is what davTags read of shown rows: each one's davTag, their
// guests and their series' instances, which their iCalendar is written
// from (davObjects) without reading them again.
type davRead struct {
	tags      map[uuid.UUID]davTag
	guests    map[uuid.UUID][]models.Attendee
	overrides []*models.Event
}

// davTags is each shown row's davTag for me, by its calendar's decision in
// decided: whether hiddenFrom masks it (the one rule), its latest change
// (davChanged) and, unless masked, the answers of the guests it shows me
// (guestsOf); only those guests' adds and answers move its sync time past
// that change. One read of the
// rows' guests and at most one of their series' instances, however many.
func (s *service) davTags(ctx context.Context, me uuid.UUID, rows []*models.Event, decided map[uuid.UUID]accessBusiness.Decision) (davRead, error) {
	if len(rows) == 0 {
		return davRead{}, nil
	}
	ids := make([]uuid.UUID, 0, len(rows))
	var series []uuid.UUID
	for _, e := range rows {
		ids = append(ids, e.ID)
		if e.RRule != "" {
			series = append(series, e.ID)
		}
	}
	guests, err := s.store.attendees(ctx, ids)
	if err != nil {
		return davRead{}, err
	}
	var overrides []*models.Event
	if len(series) > 0 {
		if overrides, err = s.store.overridesOf(ctx, series, everything); err != nil {
			return davRead{}, err
		}
	}
	changed := davChanged(rows, overrides)
	out := make(map[uuid.UUID]davTag, len(rows))
	for _, e := range rows {
		d := decided[e.CalendarID]
		// Only the guests the GET writes me (the same audience pick), so
		// neither the etag nor the sync tells me of a guest list hidden
		// from me; hiddenFrom still reads every guest.
		shown := icsForReader(me).guestsOf(e, guests[e.ID])
		view, answers := davViewOf(d), davAnswers(standingAnswers(e, shown))
		busy := hiddenFrom(e, guests[e.ID], me, d)
		if busy {
			view, answers = davBusy, ""
		}
		synced := changed[e.ID]
		for _, g := range shown {
			if g.AddedAt.After(synced) {
				synced = g.AddedAt
			}
			if g.RespondedAt != nil && g.RespondedAt.After(synced) {
				synced = *g.RespondedAt
			}
		}
		out[e.ID] = davTag{etag: davETag(e.ID, changed[e.ID], view, answers), changed: changed[e.ID], synced: synced, busy: busy}
	}
	return davRead{tags: out, guests: guests, overrides: overrides}, nil
}

// davChanged is each row's latest change: its own, or any instance's of a
// series (an instance changed alone leaves its series' row as it was), from
// the series' instances read. Pure.
func davChanged(rows, overrides []*models.Event) map[uuid.UUID]time.Time {
	out := make(map[uuid.UUID]time.Time, len(rows))
	for _, e := range rows {
		out[e.ID] = e.UpdatedAt
	}
	for _, o := range overrides {
		if o.SeriesID != nil && o.UpdatedAt.After(out[*o.SeriesID]) {
			out[*o.SeriesID] = o.UpdatedAt
		}
	}
	return out
}
