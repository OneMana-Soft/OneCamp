package Calendar

// Where the calendar's events are kept: an interface, so the service's rules
// are tested against a store in memory (service_test.go), and the Postgres
// one (models/postgres/CalendarV2) in the integration tests. Each write is one
// transaction: an event and its guests change together or not at all (CAL1).

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	"github.com/google/uuid"
)

type store interface {
	// personalCalendar is owner's own calendar, made with zone tz the first
	// time.
	personalCalendar(ctx context.Context, owner uuid.UUID, tz string) (uuid.UUID, error)
	// containerCalendar is the calendar that belongs to a container (a
	// project's), made the first time; calendarsByID reads calendars; nextOf
	// is each calendar's next live events from now, at most limit rows a
	// calendar, in one read.
	containerCalendar(ctx context.Context, kind, id, tz string) (uuid.UUID, error)
	calendarsByID(ctx context.Context, ids []uuid.UUID) ([]models.Calendar, error)
	nextOf(ctx context.Context, calendars []uuid.UUID, now time.Time, limit int) ([]*models.Event, error)
	// ownCalendars are a person's own; containerCalendars a kind of
	// container's; rangeOnCalendars what is on calendars in a window.
	ownCalendars(ctx context.Context, owner uuid.UUID) ([]models.Calendar, error)
	// Sharing a person's calendar (calendars.go).
	sharesFor(ctx context.Context, person uuid.UUID, calendars []uuid.UUID) (map[uuid.UUID]string, error)
	sharesOf(ctx context.Context, calendar uuid.UUID) ([]models.CalendarShare, error)
	setShare(ctx context.Context, calendar, person, by uuid.UUID, level string) error
	updateCalendar(ctx context.Context, id uuid.UUID, name, hue *string) error
	sharedWith(ctx context.Context, person uuid.UUID) ([]models.Calendar, error)
	personalCalendarsOf(ctx context.Context, owners []uuid.UUID) ([]models.Calendar, error)
	// containerCalendars are the calendars of each kind of container, at
	// most limit of each, in one read.
	containerCalendars(ctx context.Context, kinds []string, limit int) ([]models.Calendar, error)
	rangeOnCalendars(ctx context.Context, calendars []uuid.UUID, w models.Window, limit int) ([]*models.Event, error)
	// rangeOnEachCalendar is rangeOnCalendars capped on each calendar, so a
	// calendar read with others holds what it holds read alone (CalDAV).
	rangeOnEachCalendar(ctx context.Context, calendars []uuid.UUID, w models.Window, limit int) ([]*models.Event, error)
	// deletedSince is what was put in the trash on calendar after since,
	// at most limit events (no instances), oldest first.
	deletedSince(ctx context.Context, calendar uuid.UUID, since time.Time, limit int) ([]*models.Event, error)
	// Secret feeds (feeds.go): a person's live feed of a calendar (or the one
	// that stopped last), the live feed a token's hash finds, a new feed (the old one revoked with it),
	// and none. makeFeed gives the scope of the live feed it stopped, "" when
	// there was none, and revokeFeed the feed it stopped (its id and scope),
	// nil when there was none, for the audit log (V-398).
	latestFeed(ctx context.Context, calendar, person uuid.UUID) (*models.Feed, error)
	feedByHash(ctx context.Context, hash []byte) (*models.Feed, error)
	makeFeed(ctx context.Context, f models.Feed) (string, error)
	revokeFeed(ctx context.Context, calendar, person uuid.UUID) (*models.Feed, error)
	// A workspace admin's (feeds.go): the live feeds, newest first, and one
	// stopped by its id, as it was (nil when none was live). A feed of
	// everything its person may see has calendar uuid.Nil.
	liveFeeds(ctx context.Context, limit int) ([]*models.Feed, error)
	revokeFeedByID(ctx context.Context, id, by uuid.UUID) (*models.Feed, error)
	// feedRead marks a live feed read now, unless it was within every.
	feedRead(ctx context.Context, id uuid.UUID, every time.Duration) error
	// importedCalendar is owner's calendar of this name brought from another
	// app, made the first time.
	importedCalendar(ctx context.Context, owner uuid.UUID, name, tz string) (uuid.UUID, error)
	// Calendars read from an address (subscriptions.go): one made, one
	// unsubscribed (kept, marked by its owner, the address's events on it
	// forgotten and its shares marked), one taken back when its subscribe
	// failed, and events that left its file.
	subscribedCalendar(ctx context.Context, id, owner uuid.UUID, name, hue, tz string) error
	unsubscribeCalendar(ctx context.Context, id, owner uuid.UUID) (bool, error)
	takeBackSubscribedCalendar(ctx context.Context, id, owner uuid.UUID) (bool, error)
	// A read's way out: the address's events on a calendar since
	// unsubscribed forgotten; and which events are on a calendar.
	forgetIfUnsubscribed(ctx context.Context, calendar uuid.UUID) error
	eventsOn(ctx context.Context, calendar uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error)
	deleteSubscribedEvents(ctx context.Context, calendar uuid.UUID, ids []uuid.UUID) error
	// get is an event, in the trash or not; nil when there is none.
	get(ctx context.Context, id uuid.UUID) (*models.Event, error)
	// getMany is the events of these ids that exist.
	getMany(ctx context.Context, ids []uuid.UUID) ([]*models.Event, error)
	// attendees is each event's guests, in the order they were added.
	attendees(ctx context.Context, events []uuid.UUID) (map[uuid.UUID][]models.Attendee, error)
	// eventsWithSeries is the events of ids that exist, in the trash or not,
	// the series of each that is a live override, and the overrides, live or
	// not, of the instances of series at rids (zipped), in one read: the
	// page the change rule for events' calls reads (changeable).
	eventsWithSeries(ctx context.Context, ids, series []uuid.UUID, rids []time.Time) ([]*models.Event, error)
	// memberGuests is each event's first perEvent member guests who haven't
	// declined, in the order they were invited (graphNodes.go).
	memberGuests(ctx context.Context, events []uuid.UUID, perEvent int) (map[uuid.UUID][]models.Attendee, error)
	// seriesAfter is up to limit ids, after after, of the series and single
	// events of no kind in skip, those read from an address too when
	// subscribed: the nightly passes' pages (graphNodes.go, searchEntries.go).
	seriesAfter(ctx context.Context, after uuid.UUID, skip []string, subscribed bool, limit int) ([]uuid.UUID, error)
	// rangeOf is what person is on that could touch w, outside the trash.
	rangeOf(ctx context.Context, person uuid.UUID, w models.Window, limit int) ([]*models.Event, error)
	// trashOf is person's trash since since, newest first, from after.
	trashOf(ctx context.Context, person uuid.UUID, since time.Time, after *models.TrashCursor, limit int) ([]*models.Event, error)
	// awayOf is these people's out-of-office events that could touch w.
	awayOf(ctx context.Context, people []uuid.UUID, w models.Window, limit int) ([]*models.Event, error)
	// kindSpans is person's own events of kind that could touch w, by their
	// times and rules alone: single events, series and those series'
	// overrides, for expanding; never a title or notes (an admin setting
	// their time off).
	kindSpans(ctx context.Context, person uuid.UUID, kind EventKind, w models.Window) ([]*models.Event, error)
	// placesOf is these people's working-location events that could touch w.
	placesOf(ctx context.Context, people []uuid.UUID, w models.Window, limit int) ([]*models.Event, error)
	// oooRules is these out-of-office events' decline rules (head 5b);
	// setOOORule keeps one, and a rule that declines nothing removes it.
	oooRules(ctx context.Context, events []uuid.UUID) (map[uuid.UUID]models.OOORule, error)
	setOOORule(ctx context.Context, event uuid.UUID, r models.OOORule) error
	// zoneHints is the zones these people have given OneCamp.
	zoneHints(ctx context.Context, people []uuid.UUID) (map[uuid.UUID]models.ZoneHints, error)
	// known is which of these ids are people with an account row: whom a
	// calendar's share can be taken back from (a guest named by account is
	// a member now: membersNow).
	known(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error)
	// membersNow is which of these ids are members now, not deactivated and
	// not an outside guest's or a bot's account: the only people a calendar
	// is fed to, shared with or laid over for, who see when others are
	// busy, and who an event names as a guest by account.
	membersNow(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error)
	// heldRooms is the rooms each of events holds (its live bookings).
	heldRooms(ctx context.Context, events []uuid.UUID) (map[uuid.UUID][]models.Room, error)
	// peopleByEmail is the accounts these addresses (in lower case) belong to.
	peopleByEmail(ctx context.Context, emails []string) (map[string]uuid.UUID, error)

	// byICalUIDs is the events (series and single ones) these iCalendar
	// UIDs name, in the trash or not.
	byICalUIDs(ctx context.Context, uids []string) ([]*models.Event, error)

	// davNamed is the live events (series and single ones) on a calendar
	// that a CalDAV app names: by the name it gave them, by their id when
	// they have none, or by one of uids (gcal-8 H6). One read.
	davNamed(ctx context.Context, calendar uuid.UUID, names, uids []string) ([]*models.Event, error)

	// create writes a new event, its guests and its files.
	create(ctx context.Context, e *models.Event, guests []models.Attendee, files []models.EventFile) error
	// An event's files (eventFiles.go): links on each event's CalEvent node
	// (business/EntityLink), in the order put on, read in one request for a
	// list; one put on while the event carries fewer than most others
	// (errNoRoom); and one taken off. The writes say whether they changed
	// the event's files.
	filesOf(ctx context.Context, events []uuid.UUID) (map[uuid.UUID][]models.EventFile, error)
	addFile(ctx context.Context, f models.EventFile, most int) (bool, error)
	removeFile(ctx context.Context, event uuid.UUID, kind string, ref, by uuid.UUID, at time.Time) (bool, error)
	// update writes e and its guest changes when it is still at expect (any
	// sequence when nil), and answers its new sequence (models.ErrStale,
	// models.ErrNotFound). Guests taken off (people by id, guests by email
	// by address) take their answers for single instances with them.
	update(ctx context.Context, e *models.Event, expect *int, w guestWrites) (int, error)
	// setDeleted moves an event into the trash or out of it.
	setDeleted(ctx context.Context, id uuid.UUID, at *time.Time, by *uuid.UUID, now time.Time, expect *int) (int, error)
	// removeGuest takes person off an event, and says whether they were on it.
	removeGuest(ctx context.Context, event, person uuid.UUID, now time.Time) (bool, error)
	// setCallRoom gives an event (and its series' own instances) the call in
	// room while its call is still was, saying whether it took it.
	setCallRoom(ctx context.Context, id uuid.UUID, room, was string, now time.Time) (bool, error)
	// setRecapToGuests turns an event's "Send the recap to guests" on or off,
	// saying whether that changed it; its sequence stays.
	setRecapToGuests(ctx context.Context, id uuid.UUID, on bool) (bool, error)
	// holdingRoom is the live events, series and single ones, that hold the
	// call in room (models.HoldingRoom).
	holdingRoom(ctx context.Context, room string) ([]*models.Event, error)
	// setGoogleID records the event's copy in Google ("" forgets it).
	setGoogleID(ctx context.Context, id uuid.UUID, googleID string) error
	// forgetGoogleCopy forgets the event's copy in Google while it is still
	// googleID (models.ForgetGoogleCopy).
	forgetGoogleCopy(ctx context.Context, id uuid.UUID, googleID string) error

	// answer writes a guest's answer, note and proposal (nil for none) to an
	// event or a whole series, clearing what they answered for single
	// instances of it; or, with rid, to the one instance of a series that
	// starts there alone. It says whether they are on it. An answer never
	// moves the event's sequence.
	answer(ctx context.Context, event uuid.UUID, rid *time.Time, k models.GuestKey, response, note string, at time.Time, p *models.Proposal, byAway bool) (bool, error)
	// clearProposal sets aside a guest's proposal for an event or (rid) one
	// instance of a series, and says whether there was one.
	clearProposal(ctx context.Context, event uuid.UUID, rid *time.Time, k models.GuestKey) (bool, error)
	// instanceAnswers is the answers given for these instances alone: the
	// instance of each series[i] that starts at rids[i].
	instanceAnswers(ctx context.Context, series []uuid.UUID, rids []time.Time) ([]models.InstanceAnswer, error)
	// guestByLink is the guest by email an answer link's hash names, or nil.
	guestByLink(ctx context.Context, hash []byte) (*models.Attendee, error)
	// setInviteState records whether a guest by email was emailed their
	// invitation; setLink gives them a new answer link; setNudged stamps when
	// guests were last asked again for an answer.
	setInviteState(ctx context.Context, event uuid.UUID, email, state string) error
	setLink(ctx context.Context, event uuid.UUID, email string, hash []byte, sealed string) error
	setNudged(ctx context.Context, event uuid.UUID, people []uuid.UUID, emails []string, at time.Time) error

	// The overrides of series: those that could touch w, all of one
	// series', and the one of an instance (nil for none).
	overridesOf(ctx context.Context, series []uuid.UUID, w models.Window) ([]*models.Event, error)
	overridesOfSeries(ctx context.Context, series uuid.UUID) ([]*models.Event, error)
	overrideAt(ctx context.Context, series uuid.UUID, recurrence time.Time) (*models.Event, error)
	// apply writes a change to a series in one transaction: when the series
	// is still as its guard says, new rows first (an override may move onto a
	// new series), then the rows' updates (each at its sequence, when one is
	// named), the files a row made from the series carries, their guests, and
	// rows into the trash or out of it (models.ErrStale, models.ErrNotFound).
	apply(ctx context.Context, b batch) error
}

// batch is a change to a series written at once.
type batch struct {
	// keep is the mover's own answer, left standing by their move (V-816).
	keep *keptAnswer
	// guard, when set, is what the series must still be.
	guard   *seriesGuard
	updates []rowUpdate
	inserts []*models.Event
	// guests are guests to add; drop, the people to take off each event,
	// and dropEmails the guests by email; roles, guests already on an
	// event who are now required or optional.
	guests     []models.Attendee
	drop       map[uuid.UUID][]uuid.UUID
	dropEmails map[uuid.UUID][]string
	roles      []models.Attendee
	// files are files to put on rows this batch makes from a series (its
	// live ones: filesTo), none of them on those rows yet.
	files []models.EventFile
	// trash and restore move rows into the trash and out of it.
	trash, restore []uuid.UUID
	// folded are overrides whose changes this batch moves onto their series'
	// own row: nothing is left in them, and they go (never anything of a
	// person's: the trash keeps all of that).
	folded []uuid.UUID
	now    time.Time
	by     *uuid.UUID
}

// seriesGuard is what a series must still be, in the transaction, for a batch
// to be written: at sequence (when named) and with overrides overrides,
// trashed ones counted (when not negative). Its row is held until the end.
type seriesGuard struct {
	id        uuid.UUID
	sequence  *int
	overrides int
}

// rowUpdate is one row's new version, written when it is still at expect.
type rowUpdate struct {
	e      *models.Event
	expect *int
	// moved is the one "did the time change" verdict for e (timeMoved):
	// the write sets its times_set_at when it is true (V-816).
	moved bool
}

// maxOverrides is the most changed instances a series carries along when it
// changes as a whole.
const maxOverrides = 5000

// postgresStore keeps events in Postgres.
type postgresStore struct{}

func inTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return postgresInit.InTx(ctx, postgresInit.DBConn.DBTimeout, fn)
}

func (postgresStore) personalCalendar(ctx context.Context, owner uuid.UUID, tz string) (uuid.UUID, error) {
	return models.PersonalCalendar(ctx, models.Pool(), owner, uuid.New(), tz)
}

func (postgresStore) containerCalendar(ctx context.Context, kind, id, tz string) (uuid.UUID, error) {
	return models.ContainerCalendar(ctx, kind, id, uuid.New(), tz)
}

func (postgresStore) calendarsByID(ctx context.Context, ids []uuid.UUID) ([]models.Calendar, error) {
	return models.CalendarsByID(ctx, ids)
}

func (postgresStore) nextOf(ctx context.Context, calendars []uuid.UUID, now time.Time, limit int) ([]*models.Event, error) {
	return models.NextOf(ctx, models.Pool(), calendars, now, limit)
}

func (postgresStore) sharesFor(ctx context.Context, person uuid.UUID, calendars []uuid.UUID) (map[uuid.UUID]string, error) {
	return models.SharesFor(ctx, person, calendars)
}

func (postgresStore) sharesOf(ctx context.Context, calendar uuid.UUID) ([]models.CalendarShare, error) {
	return models.SharesOf(ctx, calendar)
}

func (postgresStore) setShare(ctx context.Context, calendar, person, by uuid.UUID, level string) error {
	return models.SetShare(ctx, calendar, person, by, level)
}

func (postgresStore) updateCalendar(ctx context.Context, id uuid.UUID, name, hue *string) error {
	return models.UpdateCalendar(ctx, id, name, hue)
}

func (postgresStore) sharedWith(ctx context.Context, person uuid.UUID) ([]models.Calendar, error) {
	return models.SharedWith(ctx, person)
}

func (postgresStore) personalCalendarsOf(ctx context.Context, owners []uuid.UUID) ([]models.Calendar, error) {
	return models.PersonalCalendarsOf(ctx, owners)
}

func (postgresStore) ownCalendars(ctx context.Context, owner uuid.UUID) ([]models.Calendar, error) {
	return models.OwnCalendars(ctx, owner)
}

func (postgresStore) containerCalendars(ctx context.Context, kinds []string, limit int) ([]models.Calendar, error) {
	return models.ContainerCalendars(ctx, kinds, limit)
}

func (postgresStore) rangeOnCalendars(ctx context.Context, calendars []uuid.UUID, w models.Window, limit int) ([]*models.Event, error) {
	return models.RangeOnCalendars(ctx, models.Pool(), calendars, w, limit)
}

func (postgresStore) deletedSince(ctx context.Context, calendar uuid.UUID, since time.Time, limit int) ([]*models.Event, error) {
	return models.DeletedOnCalendarSince(ctx, models.Pool(), calendar, since, limit)
}

func (postgresStore) rangeOnEachCalendar(ctx context.Context, calendars []uuid.UUID, w models.Window, limit int) ([]*models.Event, error) {
	return models.RangeOnEachCalendar(ctx, models.Pool(), calendars, w, limit)
}

func (postgresStore) latestFeed(ctx context.Context, calendar, person uuid.UUID) (*models.Feed, error) {
	return models.LatestFeed(ctx, calendar, person)
}

func (postgresStore) liveFeeds(ctx context.Context, limit int) ([]*models.Feed, error) {
	return models.LiveFeeds(ctx, limit)
}

func (postgresStore) revokeFeedByID(ctx context.Context, id, by uuid.UUID) (*models.Feed, error) {
	return models.RevokeFeedByID(ctx, id, by)
}

func (postgresStore) feedRead(ctx context.Context, id uuid.UUID, every time.Duration) error {
	return models.FeedRead(ctx, id, every)
}

func (postgresStore) feedByHash(ctx context.Context, hash []byte) (*models.Feed, error) {
	return models.FeedByHash(ctx, hash)
}

// makeFeed revokes the old feed and keeps the new one in one transaction,
// which the feed model's statements join through ctx, and gives the old
// one's scope once both are committed.
func (postgresStore) makeFeed(ctx context.Context, f models.Feed) (string, error) {
	var replaced string
	err := pgexec.InTx(ctx, func(ctx context.Context) error {
		old, err := models.RevokeFeeds(ctx, f.CalendarID, f.PersonID, f.PersonID)
		if err != nil {
			return err
		}
		if old != nil {
			replaced = old.Scope
		}
		return models.InsertFeed(ctx, f)
	})
	if err != nil {
		return "", err
	}
	return replaced, nil
}

func (postgresStore) revokeFeed(ctx context.Context, calendar, person uuid.UUID) (*models.Feed, error) {
	return models.RevokeFeeds(ctx, calendar, person, person)
}

func (postgresStore) subscribedCalendar(ctx context.Context, id, owner uuid.UUID, name, hue, tz string) error {
	return models.SubscribedCalendar(ctx, id, owner, name, hue, tz)
}

func (postgresStore) unsubscribeCalendar(ctx context.Context, id, owner uuid.UUID) (bool, error) {
	return models.UnsubscribeCalendar(ctx, id, owner)
}

func (postgresStore) takeBackSubscribedCalendar(ctx context.Context, id, owner uuid.UUID) (bool, error) {
	return models.TakeBackSubscribedCalendar(ctx, id, owner)
}

func (postgresStore) forgetIfUnsubscribed(ctx context.Context, calendar uuid.UUID) error {
	return models.ForgetIfUnsubscribed(ctx, calendar)
}

func (postgresStore) eventsOn(ctx context.Context, calendar uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	return models.EventsOn(ctx, calendar, ids)
}

func (postgresStore) deleteSubscribedEvents(ctx context.Context, calendar uuid.UUID, ids []uuid.UUID) error {
	return models.DeleteSubscribedEvents(ctx, calendar, ids)
}

func (postgresStore) importedCalendar(ctx context.Context, owner uuid.UUID, name, tz string) (uuid.UUID, error) {
	return models.ImportedCalendar(ctx, owner, name, uuid.New(), tz)
}

func (postgresStore) get(ctx context.Context, id uuid.UUID) (*models.Event, error) {
	return models.Get(ctx, models.Pool(), id)
}

func (postgresStore) getMany(ctx context.Context, ids []uuid.UUID) ([]*models.Event, error) {
	return models.GetMany(ctx, models.Pool(), ids)
}

func (postgresStore) eventsWithSeries(ctx context.Context, ids, series []uuid.UUID, rids []time.Time) ([]*models.Event, error) {
	return models.EventsWithTheirSeries(ctx, models.Pool(), ids, series, rids)
}

func (postgresStore) byICalUIDs(ctx context.Context, uids []string) ([]*models.Event, error) {
	return models.ByICalUIDs(ctx, models.Pool(), uids)
}

func (postgresStore) davNamed(ctx context.Context, calendar uuid.UUID, names, uids []string) ([]*models.Event, error) {
	return models.DAVNamed(ctx, models.Pool(), calendar, names, uids)
}

func (postgresStore) attendees(ctx context.Context, events []uuid.UUID) (map[uuid.UUID][]models.Attendee, error) {
	return models.AttendeesOf(ctx, models.Pool(), events)
}

func (postgresStore) memberGuests(ctx context.Context, events []uuid.UUID, perEvent int) (map[uuid.UUID][]models.Attendee, error) {
	return models.MemberGuestsOf(ctx, models.Pool(), events, perEvent)
}

func (postgresStore) seriesAfter(ctx context.Context, after uuid.UUID, skip []string, subscribed bool, limit int) ([]uuid.UUID, error) {
	return models.SeriesIDsAfter(ctx, models.Pool(), after, skip, subscribed, limit)
}

func (postgresStore) rangeOf(ctx context.Context, person uuid.UUID, w models.Window, limit int) ([]*models.Event, error) {
	return models.RangeOf(ctx, models.Pool(), person, w, limit)
}

func (postgresStore) trashOf(ctx context.Context, person uuid.UUID, since time.Time, after *models.TrashCursor, limit int) ([]*models.Event, error) {
	return models.TrashOf(ctx, models.Pool(), person, since, after, limit)
}

func (postgresStore) awayOf(ctx context.Context, people []uuid.UUID, w models.Window, limit int) ([]*models.Event, error) {
	return models.AwayOf(ctx, models.Pool(), people, w, limit)
}

func (postgresStore) kindSpans(ctx context.Context, person uuid.UUID, kind EventKind, w models.Window) ([]*models.Event, error) {
	return models.KindSpansOf(ctx, models.Pool(), person, string(kind), w, maxInstances)
}

func (postgresStore) placesOf(ctx context.Context, people []uuid.UUID, w models.Window, limit int) ([]*models.Event, error) {
	return models.OwnKindOf(ctx, models.Pool(), people, string(EventWorkingLocation), w, limit)
}

func (postgresStore) oooRules(ctx context.Context, events []uuid.UUID) (map[uuid.UUID]models.OOORule, error) {
	return models.OOORulesOf(ctx, events)
}

func (postgresStore) setOOORule(ctx context.Context, event uuid.UUID, r models.OOORule) error {
	return models.SetOOORule(ctx, event, r)
}

func (postgresStore) zoneHints(ctx context.Context, people []uuid.UUID) (map[uuid.UUID]models.ZoneHints, error) {
	return models.ZoneHintsOf(ctx, models.Pool(), people)
}

func (postgresStore) known(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	return models.PeopleIn(ctx, models.Pool(), ids)
}

func (postgresStore) membersNow(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	return principalBusiness.MembersAmong(ctx, ids)
}

func (postgresStore) heldRooms(ctx context.Context, events []uuid.UUID) (map[uuid.UUID][]models.Room, error) {
	held, err := models.RoomsHeldBy(ctx, models.Pool(), events)
	if err != nil || len(held) == 0 {
		return nil, err
	}
	var ids []uuid.UUID
	for _, rs := range held {
		ids = append(ids, rs...)
	}
	rows, err := models.RoomsByID(ctx, models.Pool(), ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]models.Room, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	out := make(map[uuid.UUID][]models.Room, len(held))
	for ev, rs := range held {
		for _, id := range rs {
			if r, ok := byID[id]; ok {
				out[ev] = append(out[ev], r)
			}
		}
	}
	return out, nil
}

func (postgresStore) peopleByEmail(ctx context.Context, emails []string) (map[string]uuid.UUID, error) {
	return models.PeopleByEmail(ctx, models.Pool(), emails)
}

// create puts the event's files on (its node's links) before it writes the
// event: a failed link write then answers an error for an event that is not
// there, so a retry makes no second one. A node whose event then fails to be
// written names nothing to anyone: no event row, so no reader's chip
// (eventChips) and no projection.
func (postgresStore) create(ctx context.Context, e *models.Event, guests []models.Attendee, files []models.EventFile) error {
	if err := putFiles(ctx, files); err != nil {
		return err
	}
	return inTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := models.Insert(ctx, tx, e); err != nil {
			return err
		}
		if err := holdRoomsIn(ctx, tx, []*models.Event{e}, uuid.Nil, time.Now(), false); err != nil {
			return err
		}
		return models.AddAttendees(ctx, tx, guests)
	})
}

// errNoRoom is a file added to an event that carries its most already.
var errNoRoom = errors.New("calendar: the event carries its most files")

// An event's files are links on its CalEvent node (business/EntityLink, the
// one link system; store audit D3): put on before a new event is written
// (create) and once a batch is (apply), in one request for a batch. calendar_event_files is no longer written: its live
// rows were moved by MoveEventFiles.
func putFiles(ctx context.Context, files []models.EventFile) error {
	if len(files) == 0 {
		return nil
	}
	links := make([]entityLinkBusiness.Link, 0, len(files))
	for _, f := range files {
		links = append(links, entityLinkBusiness.Link{Source: f.EventID.String(), Kind: f.Kind, ID: f.Ref.String(), At: f.AddedAt})
	}
	_, err := entityLinkBusiness.PutLinks(ctx, entityLinkBusiness.SourceEvent, links, false)
	return err
}

func (postgresStore) filesOf(ctx context.Context, events []uuid.UUID) (map[uuid.UUID][]models.EventFile, error) {
	ids := make([]string, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.String())
	}
	got, err := entityLinkBusiness.EventLinks(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID][]models.EventFile, len(got))
	for id, links := range got {
		event, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		for _, l := range links {
			if ref, err := uuid.Parse(l.ID); err == nil {
				out[event] = append(out[event], models.EventFile{EventID: event, Kind: l.Kind, Ref: ref, AddedAt: l.At})
			}
		}
	}
	return out, nil
}

func (s postgresStore) addFile(ctx context.Context, f models.EventFile, most int) (bool, error) {
	// The read and the write hold the event's lock (pgexec.Capped), so two
	// adds at once never pass the most: each counts after the other's write.
	on, changed := false, false
	count := func(ctx context.Context) (int, error) {
		have, err := s.filesOf(ctx, []uuid.UUID{f.EventID})
		if err != nil {
			return 0, err
		}
		for _, h := range have[f.EventID] {
			if h.Kind == f.Kind && h.Ref == f.Ref {
				on = true // already on: nothing to add
				return most, nil
			}
		}
		return len(have[f.EventID]), nil
	}
	add := func(ctx context.Context) error {
		put, err := entityLinkBusiness.PutLinks(ctx, entityLinkBusiness.SourceEvent,
			[]entityLinkBusiness.Link{{Source: f.EventID.String(), Kind: f.Kind, ID: f.Ref.String(), At: f.AddedAt}}, false)
		changed = len(put) > 0
		return err
	}
	room, err := pgexec.Capped(ctx, "calendar_event_files:"+f.EventID.String(), most, count, add)
	switch {
	case err != nil:
		return false, err
	case on:
		return false, nil
	case !room:
		return false, errNoRoom
	}
	return changed, nil
}

func (postgresStore) removeFile(ctx context.Context, event uuid.UUID, kind string, ref, _ uuid.UUID, _ time.Time) (bool, error) {
	changed, err := entityLinkBusiness.PutLinks(ctx, entityLinkBusiness.SourceEvent,
		[]entityLinkBusiness.Link{{Source: event.String(), Kind: kind, ID: ref.String()}}, true)
	return len(changed) > 0, err
}

// guestWrites is what one write does to an event's guests: who comes on,
// who goes off (people by id, guests by email by address), and who stays in
// another role.
type guestWrites struct {
	add          []models.Attendee
	remove       []uuid.UUID
	removeEmails []string
	roles        []models.Attendee
	// keep is the mover's own answer, left standing by their move (V-816).
	keep *keptAnswer
	// moved is the one "did the time change" verdict for the event
	// (timeMoved): the write sets its times_set_at when it is true.
	moved bool
}

// keptAnswer is the one answer a move leaves standing (V-816): person's on
// event (whose guests they are), or theirs for the instance rid alone when
// rid is not nil, when row, the row the move wrote, had its time set by it
// at at. One row, written in the move's transaction. kept is the answer's
// time as the write left it, nil when nothing was kept: the store's answer,
// never a copy of the statement's condition. fromSeries (with rid): the
// mover gave rid no answer of its own, so their series answer is written as
// rid's own, and every other instance reads theirs as it stood.
type keptAnswer struct {
	event, person, row uuid.UUID
	rid                *time.Time
	fromSeries         bool
	at                 time.Time
	kept               *time.Time
}

// keepFor is the answer person's move of row leaves standing, given at at:
// theirs among guests (row's, as they stand for row's time), when they gave
// one that stands, nil otherwise. The one rule decides it (standingAnswer):
// an answer already for an older time is never brought back. event is whose
// guests they are, rid the instance their answer is for alone (nil for none).
func keepFor(row *models.Event, guests []models.Attendee, person, event, written uuid.UUID, rid, at *time.Time) *keptAnswer {
	mine := answerOf(guests, models.GuestKey{UserID: &person})
	if mine == nil || standingAnswer(row, *mine).Response == responseNeedsAction {
		return nil
	}
	return &keptAnswer{event: event, person: person, row: written, rid: rid, at: *at}
}

// with is guests with k's answer kept, as the store said it kept it: that
// guest alone gets the kept time. Pure.
func (k *keptAnswer) with(guests []models.Attendee) []models.Attendee {
	if k == nil || k.kept == nil {
		return guests
	}
	out := slices.Clone(guests)
	if g := answerOf(out, models.GuestKey{UserID: &k.person}); g != nil {
		at := *k.kept
		g.RespondedAt = &at
	}
	return out
}

// keepAnswer writes k, when there is one, in tx, and keeps what it kept.
func keepAnswer(ctx context.Context, tx *sql.Tx, k *keptAnswer) error {
	if k == nil {
		return nil
	}
	kept, err := models.KeepMoversAnswer(pgexec.WithTx(ctx, tx), k.event, k.person, k.row, k.at, k.rid, k.fromSeries)
	k.kept = kept
	return err
}

func (postgresStore) update(ctx context.Context, e *models.Event, expect *int, w guestWrites) (int, error) {
	var seq int
	err := inTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if seq, err = models.Update(ctx, tx, e, expect, w.moved); err != nil {
			return err
		}
		if err := dropGuests(ctx, tx, e.ID, w.remove, w.removeEmails); err != nil {
			return err
		}
		if err := holdRoomsIn(ctx, tx, []*models.Event{e}, uuid.Nil, time.Now(), false); err != nil {
			return err
		}
		if err := models.AddAttendees(ctx, tx, w.add); err != nil {
			return err
		}
		if err := models.SetRoles(ctx, tx, w.roles); err != nil {
			return err
		}
		return keepAnswer(ctx, tx, w.keep)
	})
	return seq, err
}

// dropGuests takes people and guests by email off an event, with what they
// answered for its instances alone.
func dropGuests(ctx context.Context, tx *sql.Tx, event uuid.UUID, people []uuid.UUID, emails []string) error {
	if _, err := models.RemoveAttendees(ctx, tx, event, people); err != nil {
		return err
	}
	if _, err := models.RemoveEmailGuests(ctx, tx, event, emails); err != nil {
		return err
	}
	return models.ForgetInstanceAnswers(ctx, tx, event, people, emails)
}

func (postgresStore) setDeleted(ctx context.Context, id uuid.UUID, at *time.Time, by *uuid.UUID, now time.Time, expect *int) (int, error) {
	if at != nil {
		return models.SetDeleted(ctx, models.Pool(), id, at, by, now, expect)
	}
	// Out of the trash: its rooms are held again, as another event may have
	// booked them while it was away (a room booked meanwhile is let go).
	var seq int
	err := inTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if seq, err = models.SetDeleted(ctx, tx, id, nil, nil, now, expect); err != nil {
			return err
		}
		back, err := models.GetMany(ctx, tx, []uuid.UUID{id})
		if err != nil {
			return err
		}
		return holdRoomsIn(ctx, tx, back, uuid.Nil, now, true)
	})
	return seq, err
}

func (postgresStore) removeGuest(ctx context.Context, event, person uuid.UUID, now time.Time) (bool, error) {
	removed := false
	err := inTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		n, err := models.RemoveAttendees(ctx, tx, event, []uuid.UUID{person})
		if err != nil || n == 0 {
			return err
		}
		removed = true
		if err := models.ForgetInstanceAnswers(ctx, tx, event, []uuid.UUID{person}, nil); err != nil {
			return err
		}
		_, err = models.Touch(ctx, tx, event, now)
		return err
	})
	return removed, err
}

func (postgresStore) setCallRoom(ctx context.Context, id uuid.UUID, room, was string, now time.Time) (bool, error) {
	return models.SetCallRoom(ctx, id, room, was, now)
}

func (postgresStore) setRecapToGuests(ctx context.Context, id uuid.UUID, on bool) (bool, error) {
	return models.SetRecapToGuests(ctx, id, on)
}

func (postgresStore) holdingRoom(ctx context.Context, room string) ([]*models.Event, error) {
	return models.HoldingRoom(ctx, models.Pool(), room)
}

func (postgresStore) setGoogleID(ctx context.Context, id uuid.UUID, googleID string) error {
	return models.SetGoogleID(ctx, models.Pool(), id, googleID)
}

func (postgresStore) forgetGoogleCopy(ctx context.Context, id uuid.UUID, googleID string) error {
	return models.ForgetGoogleCopy(ctx, id, googleID)
}

func (postgresStore) overridesOf(ctx context.Context, series []uuid.UUID, w models.Window) ([]*models.Event, error) {
	return models.OverridesOf(ctx, models.Pool(), series, w)
}

func (postgresStore) overridesOfSeries(ctx context.Context, series uuid.UUID) ([]*models.Event, error) {
	return models.OverridesOfSeries(ctx, models.Pool(), series, maxOverrides)
}

func (postgresStore) overrideAt(ctx context.Context, series uuid.UUID, recurrence time.Time) (*models.Event, error) {
	return models.OverrideAt(ctx, models.Pool(), series, recurrence)
}

func (postgresStore) apply(ctx context.Context, b batch) error {
	if err := inTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if g := b.guard; g != nil {
			seq, overrides, err := models.LockSeries(ctx, tx, g.id)
			if err != nil {
				return err
			}
			if (g.sequence != nil && seq != *g.sequence) || (g.overrides >= 0 && overrides != g.overrides) {
				return models.ErrStale
			}
		}
		for _, e := range b.inserts {
			if err := models.Insert(ctx, tx, e); err != nil {
				return err
			}
		}
		for _, u := range b.updates {
			if _, err := models.Update(ctx, tx, u.e, u.expect, u.moved); err != nil {
				return err
			}
		}
		if err := models.AddAttendees(ctx, tx, b.guests); err != nil {
			return err
		}
		for event, people := range b.drop {
			if err := dropGuests(ctx, tx, event, people, nil); err != nil {
				return err
			}
		}
		for event, emails := range b.dropEmails {
			if err := dropGuests(ctx, tx, event, nil, emails); err != nil {
				return err
			}
		}
		if err := models.SetRoles(ctx, tx, b.roles); err != nil {
			return err
		}
		for _, id := range b.trash {
			if _, err := models.SetDeleted(ctx, tx, id, &b.now, b.by, b.now, nil); err != nil {
				return err
			}
		}
		for _, id := range b.restore {
			if _, err := models.SetDeleted(ctx, tx, id, nil, nil, b.now, nil); err != nil {
				return err
			}
		}
		if err := models.RemoveFoldedOverrides(ctx, tx, b.folded); err != nil {
			return err
		}
		if err := keepAnswer(ctx, tx, b.keep); err != nil {
			return err
		}
		return holdBatchRooms(ctx, tx, b)
	}); err != nil {
		return err
	}
	// The rows this batch made from a series carry its files once written:
	// after the write, as an edit's retry makes no second event (and the
	// links name rows that are there).
	return putFiles(ctx, b.files)
}

// holdBatchRooms holds the rooms of what a batch wrote, in its transaction:
// its rows, those it brought out of the trash among them (holdRoomsIn). A
// batch restores only one occurrence of a series, whose rooms are the
// series': a room booked meanwhile refuses it (never let go by the whole
// series), and the series stays editable.
func holdBatchRooms(ctx context.Context, tx *sql.Tx, b batch) error {
	rows := append([]*models.Event{}, b.inserts...)
	for _, u := range b.updates {
		rows = append(rows, u.e)
	}
	if len(b.restore) > 0 {
		back, err := models.GetMany(ctx, tx, b.restore)
		if err != nil {
			return err
		}
		rows = append(rows, back...)
	}
	series, now := uuid.Nil, b.now
	if b.guard != nil {
		series = b.guard.id
	}
	if now.IsZero() {
		now = time.Now()
	}
	err := holdRoomsIn(ctx, tx, rows, series, now, false)
	var taken *RoomTakenError
	if len(b.restore) > 0 && errors.As(err, &taken) {
		taken.occurrence = true
	}
	return err
}

func (postgresStore) answer(ctx context.Context, event uuid.UUID, rid *time.Time, k models.GuestKey, response, note string, at time.Time, p *models.Proposal, byAway bool) (bool, error) {
	on := false
	err := inTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if rid == nil {
			if on, err = models.SetAnswer(ctx, tx, event, k, response, note, at, p, byAway); err != nil || !on {
				return err
			}
			return models.ClearInstanceAnswers(ctx, tx, event, k)
		}
		if on, err = models.GuestOn(ctx, tx, event, k); err != nil || !on {
			return err
		}
		a := models.InstanceAnswer{EventID: event, RecurrenceID: *rid, UserID: k.UserID, Email: k.Email, Response: response, Note: note, RespondedAt: at, Proposal: p, ByAway: byAway}
		return models.SetInstanceAnswer(ctx, tx, a)
	})
	return on, err
}

func (postgresStore) clearProposal(ctx context.Context, event uuid.UUID, rid *time.Time, k models.GuestKey) (bool, error) {
	return models.ClearProposal(ctx, event, rid, k)
}

func (postgresStore) instanceAnswers(ctx context.Context, series []uuid.UUID, rids []time.Time) ([]models.InstanceAnswer, error) {
	return models.InstanceAnswersOf(ctx, models.Pool(), series, rids)
}

func (postgresStore) guestByLink(ctx context.Context, hash []byte) (*models.Attendee, error) {
	return models.AttendeeByLink(ctx, models.Pool(), hash)
}

func (postgresStore) setInviteState(ctx context.Context, event uuid.UUID, email, state string) error {
	return models.SetInviteState(ctx, models.Pool(), event, email, state)
}

func (postgresStore) setLink(ctx context.Context, event uuid.UUID, email string, hash []byte, sealed string) error {
	return models.SetLink(ctx, models.Pool(), event, email, hash, sealed)
}

func (postgresStore) setNudged(ctx context.Context, event uuid.UUID, people []uuid.UUID, emails []string, at time.Time) error {
	return models.SetNudged(ctx, models.Pool(), event, people, emails, at)
}

// reachWrites is the generation of calendars and calendar_shares
// (models.ReachWrites), which search's kept reach is checked against.
func (postgresStore) reachWrites() uint64 {
	return models.ReachWrites()
}
