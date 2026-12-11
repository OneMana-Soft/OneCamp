package Calendar

// CalDAV write (gcal-8 H6): a calendar app adds, edits and deletes events
// with PUT and DELETE. A PUT is read by the import code (readCalendarFiles,
// groupByUID), a new event is written as an import writes one (importGroup),
// an edit as the Google two-way pull takes a remote edit (takeRemote,
// takeInstance), a guest's answer and a delete through the web's own Answer
// and Delete; what is written is told as the web tells it (announce, tells).

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/business/CalDAV"
	contentIOBusiness "github.com/akashc777/OneCamp/business/ContentIO"
	ICS "github.com/akashc777/OneCamp/business/ICS"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

var (
	// ErrDAVPrecondition is a PUT or DELETE whose If-Match or If-None-Match
	// doesn't hold (412): nothing is written.
	ErrDAVPrecondition = errors.New("the event changed since the app read it")
	// ErrDAVNeedPrivileges is a write the member may not make (403
	// DAV:need-privileges): nothing is written.
	ErrDAVNeedPrivileges = errors.New("you may not make that change")
	// ErrDAVInvalidObject is a PUT of more than one event (403
	// CALDAV:valid-calendar-object-resource).
	ErrDAVInvalidObject = errors.New("a PUT holds one event")
	// ErrDAVUnsupported is a PUT of a to-do (403
	// CALDAV:supported-calendar-component).
	ErrDAVUnsupported = errors.New("a calendar here holds events only")
	// ErrDAVInvalidData is a body that isn't iCalendar with an event, or an
	// event OneCamp can't take, as a time or repeat it can't read or one its
	// kind may not have (403 CALDAV:valid-calendar-data): nothing is written.
	ErrDAVInvalidData = errors.New("OneCamp can't take that event")
	// errDAVNotReadBack is a write whose event isn't there to read back as
	// the app will see it (its ETag): an error, never a success with an empty
	// ETag.
	errDAVNotReadBack = errors.New("calendar: a CalDAV write's event couldn't be read back")
	// errDAVInstanceNotWritten is a PUT whose instance's write didn't land
	// (takeInstance logged why): an error, never a success.
	errDAVInstanceNotWritten = errors.New("calendar: a CalDAV PUT's instance couldn't be written")
)

// DAVUIDConflictError is a PUT whose UID is another href's, or an edit that
// changes its event's UID (403 CALDAV:no-uid-conflict, naming Href, or
// nothing when Href is empty: an event on another calendar holds it).
type DAVUIDConflictError struct{ Href string }

func (e *DAVUIDConflictError) Error() string {
	if e.Href == "" {
		return "that UID is another calendar's event's"
	}
	return "that UID is " + e.Href + "'s"
}

// DAVWrite is what a PUT did: the event's new etag, and whether it was new.
type DAVWrite struct {
	ETag    string
	Created bool
}

// davHref is an event's name in its href: the one the app gave it when it
// made it over CalDAV, else its id. Every href OneCamp writes uses it. Pure.
func davHref(e *models.Event) string {
	if e.DAVName != "" {
		return e.DAVName
	}
	return e.ID.String()
}

// davNamedAs is whether e is the event name names (davNamed's rule). Pure.
func davNamedAs(e *models.Event, name string) bool {
	if e.DAVName != "" {
		return e.DAVName == name
	}
	id, err := uuid.Parse(name)
	return err == nil && id == e.ID
}

// davUIDKept is whether uid is the UID e is served with. Pure.
func davUIDKept(e *models.Event, uid string) bool { return exportedUID(e.ICalUID) == uid }

// davUIDTaken is the href of an event in found already served with uid
// under a name other than name. Pure.
func davUIDTaken(found []*models.Event, name, uid string) (string, bool) {
	for _, e := range found {
		if davUIDKept(e, uid) && !davNamedAs(e, name) {
			return davHref(e), true
		}
	}
	return "", false
}

// davUIDHolder is why a create of uid at name can't be made when an event
// in found already holds uid under another name: the no-uid-conflict naming
// it when the member sees it whole on the grid (davSeenOf, not as a Busy
// block), else need-privileges naming nothing, so a guessed UID never gives
// an href or id away. One read of found's tags, only when there is one.
func (s *service) davUIDHolder(ctx context.Context, me uuid.UUID, on davSeen, found []*models.Event, name, uid string) error {
	if _, taken := davUIDTaken(found, name, uid); !taken {
		return nil
	}
	seen, err := s.davSeenOf(ctx, me, on, found)
	if err != nil {
		return err
	}
	whole := slices.DeleteFunc(slices.Clone(seen.rows), func(e *models.Event) bool { return seen.read.tags[e.ID].busy })
	if href, taken := davUIDTaken(whole, name, uid); taken {
		return &DAVUIDConflictError{Href: href}
	}
	return ErrDAVNeedPrivileges
}

// davGuestAnswer is a guest's PUT of ev over was, the event as a GET served
// it to them (cur its row): their own PARTSTAT, which is all they may
// change. Any other difference, in the event (remoteVersion, the one mapping
// of a remote edit) or in anyone else's answer or the guest list, is
// ErrDAVNeedPrivileges. Pure.
func davGuestAnswer(cur *models.Event, was, ev ICS.Event, mine func(string) bool) (string, error) {
	if _, differs, ok := remoteVersion(davNotes(cur, ev)); !ok || differs {
		return "", ErrDAVNeedPrivileges
	}
	before, after := davPartStats(was), davPartStats(ev)
	answer, found := "", false
	if len(before) != len(after) {
		return "", ErrDAVNeedPrivileges
	}
	for email, p := range before {
		q, ok := after[email]
		switch {
		case !ok:
			return "", ErrDAVNeedPrivileges
		case mine(email):
			answer, found = q, true
		case q != p:
			return "", ErrDAVNeedPrivileges
		}
	}
	if !found {
		return "", ErrDAVNeedPrivileges
	}
	return answer, nil
}

// davPartStats is each guest's answer on ev, by address. Pure.
func davPartStats(ev ICS.Event) map[string]string {
	out := make(map[string]string, len(ev.Attendees))
	for _, a := range ev.Attendees {
		p := strings.ToUpper(strings.TrimSpace(a.PartStat))
		if p == "" {
			p = "NEEDS-ACTION"
		}
		out[strings.ToLower(strings.TrimSpace(a.Email))] = p
	}
	return out
}

// davAnswerOf is the answer a PARTSTAT gives ("" for none). Pure.
func davAnswerOf(partStat string) Answer {
	switch partStat {
	case "ACCEPTED":
		return Accepted
	case "DECLINED":
		return Declined
	case "TENTATIVE":
		return Tentative
	}
	return ""
}

// davNotes is the row a PUT's event is taken onto (remoteVersion) and the
// event: a DESCRIPTION that is the text a GET serves (notesAsText) leaves the
// notes as they are, rich ones too; any other is new notes, stored as text.
// Pure.
func davNotes(cur *models.Event, ev ICS.Event) (*models.Event, ICS.Event) {
	if strings.TrimSpace(ev.Description) == notesAsText(cur) {
		ev.Description = cur.Notes
		return cur, ev
	}
	if cur.NotesFormat == notesText {
		return cur, ev
	}
	base := cloneEvent(cur)
	base.NotesFormat = notesText
	return base, ev
}

// davAnswer gives a guest's answer in a PUT through Answer, as on the web,
// when it is one (davAnswerOf) and not the one they had; said is whether it
// was given.
func (s *service) davAnswer(ctx context.Context, who *model.UserInfo, cur *models.Event, answer, had Answer) (said bool, err error) {
	if answer == "" || answer == had {
		return false, nil
	}
	if _, err := s.Answer(ctx, who, cur.ID.String(), AnswerInput{Answer: answer}); err != nil {
		return false, err
	}
	return true, nil
}

// davEmail is the member's address as an ATTENDEE names it.
func davEmail(who *model.UserInfo) string {
	return strings.ToLower(strings.TrimSpace(who.UserPostgresInfo.EmailID))
}

// davOne is a PUT's body as the import reads a file: one UID (a series and
// its instances), or why not.
func davOne(body []byte) (*icsGroup, error) {
	if bytes.Contains(body, []byte("BEGIN:VTODO")) {
		return nil, ErrDAVUnsupported
	}
	cals, _, err := readCalendarFiles(contentIOBusiness.Input{Size: int64(len(body)), File: bytes.NewReader(body)})
	if err != nil {
		return nil, ErrDAVInvalidData
	}
	switch groups, _ := groupByUID(cals); len(groups) {
	case 0:
		return nil, ErrDAVInvalidData
	case 1:
		return groups[0], nil
	}
	return nil, ErrDAVInvalidObject
}

// davResolved is the event a write names on a calendar who may read over
// CalDAV, as its grid shows it to them, or nil: one read of the name (and
// of the PUT's UID), then davTags' one of guests and at most one of the
// series' instances.
func (s *service) davResolved(ctx context.Context, who *model.UserInfo, calendarID, name string, uids []string) (davSeen, *models.Event, []*models.Event, error) {
	if err := s.ready(ctx); err != nil {
		return davSeen{}, nil, nil, err
	}
	cal, d, cals, err := s.davCalendar(ctx, who, calendarID)
	if err != nil {
		return davSeen{}, nil, nil, err
	}
	var both []string
	for _, uid := range uids {
		both = append(both, uid, importedUID(uid, cal))
	}
	found, err := s.store.davNamed(ctx, cal, []string{name}, both)
	if err != nil {
		return davSeen{}, nil, nil, err
	}
	var cur *models.Event
	for _, e := range found {
		if davNamedAs(e, name) {
			cur = e
		}
	}
	on := davSeen{cal: cal, d: d, cals: cals}
	if cur == nil {
		return on, nil, found, nil
	}
	if on, err = s.davSeenOf(ctx, personOf(who), on, []*models.Event{cur}); err != nil || len(on.rows) == 0 {
		return on, nil, found, err
	}
	return on, cur, found, nil
}

// DAVPut is a PUT of one event at name on a calendar: a new event when
// nothing is there (the member may add to the calendar and is its
// organiser), else by the member's role: the organiser's edit, a guest's
// answer, or both for a guest the event lets modify.
// If-Match and If-None-Match hold first (PreconditionHolds over the etag a
// GET serves), and nothing is written when they don't.
func (s *service) DAVPut(ctx context.Context, who *model.UserInfo, calendarID, name string, body []byte, ifMatch, ifNoneMatch string) (DAVWrite, error) {
	g, err := davOne(body)
	if err != nil {
		return DAVWrite{}, err
	}
	on, cur, found, err := s.davResolved(ctx, who, calendarID, name, []string{g.uid})
	if err != nil {
		return DAVWrite{}, err
	}
	if cur == nil {
		if !CalDAV.PreconditionHolds(ifMatch, ifNoneMatch, "") {
			return DAVWrite{}, ErrDAVPrecondition
		}
		return s.davCreate(ctx, who, on, name, g, found)
	}
	tag := on.read.tags[cur.ID]
	if !CalDAV.PreconditionHolds(ifMatch, ifNoneMatch, tag.etag) {
		return DAVWrite{}, ErrDAVPrecondition
	}
	if tag.busy {
		return DAVWrite{}, ErrDAVNeedPrivileges
	}
	if !davUIDKept(cur, g.uid) {
		return DAVWrite{}, &DAVUIDConflictError{Href: davHref(cur)}
	}
	guests := on.read.guests[cur.ID]
	switch r := roleOf(cur, guests, personOf(who)); {
	case r == roleOrganiser:
		return s.davEdit(ctx, who, on, cur, guests, g)
	case r == roleGuest && cur.GuestsCanModify:
		return s.davGuestEdit(ctx, who, on, cur, guests, g)
	case r == roleGuest:
		return s.davGuestPut(ctx, who, on, cur, g)
	}
	return DAVWrite{}, ErrDAVNeedPrivileges
}

// whyDAVNameTaken is importGroup's answer when a CalDAV create's name was
// taken between its read and its insert (612's events_calendar_dav_name_key):
// two apps creating one href at once. The loser is answered 412.
const whyDAVNameTaken = "Its name is taken."

// davCreate writes g as a new event named name, as an import writes one
// (importGroup), on a calendar the member may add to (writableCalendar, the
// web's rule), with them its organiser; then tells of it as the web does.
// found are the rows davResolved read for g's UID: only once the member may
// add here is one holding it named (no-uid-conflict), and only one they see
// whole (davUIDHolder).
func (s *service) davCreate(ctx context.Context, who *model.UserInfo, on davSeen, name string, g *icsGroup, found []*models.Event) (DAVWrite, error) {
	if _, err := s.writableCalendar(ctx, who, on.cal.String()); err != nil {
		return DAVWrite{}, ErrDAVNeedPrivileges
	}
	me := personOf(who)
	if err := s.davUIDHolder(ctx, me, on, found, name, g.uid); err != nil {
		return DAVWrite{}, err
	}
	emails := []string{strings.ToLower(g.main.Organizer.Email)}
	for _, a := range g.main.Attendees {
		emails = append(emails, strings.ToLower(a.Email))
	}
	mine, err := s.davOf(ctx, me, emails)
	if err != nil {
		return DAVWrite{}, err
	}
	uid, err := s.davUID(ctx, on.cal, g.uid)
	if err != nil {
		return DAVWrite{}, err
	}
	// An attendee copy takes its guests as the import keeps them. The
	// member's own event takes its guests by the edit's rule (davWanted,
	// guestsFor: members as members), and they are told as the web tells.
	organises := davOrganises(*g.main, mine)
	if organises {
		g.guests = func(series *models.Event, now time.Time) ([]models.Attendee, error) {
			wanted, err := s.davWanted(ctx, series, nil, *g.main, me)
			if err != nil {
				return nil, err
			}
			gc, err := s.guestsFor(ctx, series, nil, &wanted, now)
			return gc.add, err
		}
	}
	g.davName = name
	_, why := s.importGroup(ctx, me, on.cal, s.zoneOf(ctx, me), uid, g, mine, false)
	if why == whyDAVNameTaken {
		return DAVWrite{}, ErrDAVPrecondition // If-None-Match: * no longer holds
	}
	if why != "" {
		return DAVWrite{}, ErrDAVInvalidData
	}
	after, read, err := s.davAfter(ctx, who, on, name)
	if err != nil {
		return DAVWrite{}, err
	}
	tag, guests := read.tags[after.ID].etag, read.guests[after.ID]
	ids := guestIDs(guests)
	s.announce(ctx, who, resourceEventBusiness.CalendarEventCreated, after, ids, nil)
	// Copy to Google is the web's tick box, unticked unless asked (as /v1's
	// sync_to_google): an app never asks. A calendar linked two-way is sent
	// by its sync (pushChanged).
	s.effects.created(ctx, who, after, ids, false)
	if organises && len(guests) > 0 {
		s.tells.tell(ctx, who, telling{what: toldMade, event: after, now: after, guestsAfter: guests})
	}
	return DAVWrite{ETag: tag, Created: true}, nil
}

// davOrganises is whether a PUT is its organiser's own event: it names no
// ORGANIZER, or one of theirs. Otherwise an app stores an attendee copy of
// an invitation someone else sent (as when the real organiser moves it):
// written and announced, but no one is told, in the member's name or any
// other, and its guests' invite_state stays as the import keeps it. Pure.
func davOrganises(ev ICS.Event, theirs func(email string) bool) bool {
	return ev.Organizer.Email == "" || theirs(ev.Organizer.Email)
}

// davOf is whether an address is person's, by emails' accounts: one read
// (peopleByEmail), none when no address is set.
func (s *service) davOf(ctx context.Context, person uuid.UUID, emails []string) (func(email string) bool, error) {
	emails = slices.DeleteFunc(slices.Clone(emails), func(e string) bool { return strings.TrimSpace(e) == "" })
	accounts, err := s.store.peopleByEmail(ctx, emails)
	if err != nil {
		return nil, err
	}
	return func(email string) bool { return accounts[strings.ToLower(strings.TrimSpace(email))] == person }, nil
}

// davUID is the UID a create stores, by the import's rule (importFiles): the
// app's own, else importedUID when another row has it (another calendar's,
// as when two members store one invitation or an event moves between
// calendars, or one in the trash, as when a create follows a delete). A
// live row on this calendar was found by davResolved (no-uid-conflict), so
// a live row holding the importedUID too lives on another calendar (an
// imported event moved off): a no-uid-conflict naming no href, never a path
// the PUT didn't name. This calendar's trash can hold it too: that row lets
// it go first (importedUID by its own id, which an export still reads as
// the app's, exportedUID).
func (s *service) davUID(ctx context.Context, calendar uuid.UUID, uid string) (string, error) {
	imported := importedUID(uid, calendar)
	have, err := s.store.byICalUIDs(ctx, []string{uid, imported})
	if err != nil {
		return "", err
	}
	byUID := map[string]*models.Event{}
	for _, e := range have {
		byUID[e.ICalUID] = e
	}
	if byUID[uid] == nil {
		return uid, nil
	}
	held := byUID[imported]
	if held == nil {
		return imported, nil
	}
	if held.DeletedAt == nil {
		return "", &DAVUIDConflictError{}
	}
	freed := cloneEvent(held)
	freed.ICalUID = importedUID(uid, held.ID)
	if _, err := s.store.update(ctx, freed, &held.Sequence, guestWrites{}); err != nil {
		return "", err
	}
	return imported, nil
}

// davEdit takes g onto cur as the Google two-way pull takes a remote edit:
// the series or event with its guest list as the web changes one
// (guestsFor, written with it by takeRemote, which keeps the mover's own
// answer through a move, V-816) at the sequence the app's If-Match read
// (a write between answers 412), its cancelled instances folded into its
// EXDATEs in that one write; then each other instance
// against its own row here, from the instances already read (takeInstance).
// An edit OneCamp can't take, the series or any instance (remoteTakeable,
// instanceRow), is refused before anything is written; notes as davNotes
// takes them. Then it tells of it as the web tells of an edit (announce,
// effects, one tell), or, when only instances changed for its guests, of
// each as the web's edit of one instance does (instanceEdited).
func (s *service) davEdit(ctx context.Context, who *model.UserInfo, on davSeen, cur *models.Event, guests []models.Attendee, g *icsGroup) (DAVWrite, error) {
	base, ev := davNotes(cur, *g.main)
	series, _, ok := remoteTakeable(base, ev)
	if !ok {
		return DAVWrite{}, ErrDAVInvalidData
	}
	var moved []ICS.Event
	if series.RRule != "" {
		ev.ExDates = slices.Clone(ev.ExDates)
		for _, o := range g.overrides {
			rid, at := instanceAt(series, o)
			switch {
			case !at:
			case cancelled(o):
				if !slices.ContainsFunc(ev.ExDates, rid.Equal) {
					ev.ExDates = append(ev.ExDates, rid)
				}
			default:
				if _, ok := instanceRow(series, o); !ok {
					return DAVWrite{}, ErrDAVInvalidData
				}
				moved = append(moved, o)
			}
		}
		if series, _, ok = remoteTakeable(base, ev); !ok {
			return DAVWrite{}, ErrDAVInvalidData
		}
	}
	wanted, err := s.davWanted(ctx, cur, guests, ev, personOf(who))
	if err != nil {
		return DAVWrite{}, err
	}
	gc, err := s.guestsFor(ctx, cur, guests, &wanted, s.now())
	if err != nil {
		return DAVWrite{}, err
	}
	// The event is its creator's (a guest who may modify edits it too:
	// davGuestEdit); an attendee copy's edit tells no one, as its create.
	theirs, err := s.davOf(ctx, cur.CreatedBy, []string{g.main.Organizer.Email})
	if err != nil {
		return DAVWrite{}, err
	}
	organises := davOrganises(*g.main, theirs)
	// The token's member moves it: their own answer stays through a move.
	mover := &remoteMover{person: personOf(who), guests: guests}
	// Their own PUT makes it theirs alone (theirsAlone), here and never in
	// takeRemote, which Google's pull shares: an edit made in Google is no
	// one's here. base may be cur itself (davNotes): it is copied first.
	if base.SetBy != nil {
		base = cloneEvent(base)
		theirsAlone(who, cur, base)
	}
	if _, err := s.takeRemote(ctx, base, ev, gc, &cur.Sequence, mover); errors.Is(err, models.ErrStale) {
		return DAVWrite{}, ErrDAVPrecondition
	} else if err != nil {
		return DAVWrite{}, err
	}
	had := map[int64]*models.Event{}
	for _, o := range on.read.overrides {
		if o.SeriesID != nil && *o.SeriesID == cur.ID && o.RecurrenceID != nil {
			had[o.RecurrenceID.UnixNano()] = o
		}
	}
	now := s.now()
	var took []time.Time
	for _, o := range moved {
		rid := instanceRid(series, o)
		switch s.takeInstance(ctx, uuid.Nil, series, had[rid.UnixNano()], o, now, false, mover) {
		case instanceNotWritten:
			return DAVWrite{}, errDAVInstanceNotWritten
		case instanceInStep:
			took = append(took, rid)
		}
	}
	after, read, err := s.davAfter(ctx, who, on, davHref(cur))
	if err != nil {
		return DAVWrite{}, err
	}
	tag, guestsNow := read.tags[after.ID].etag, read.guests[after.ID]
	removed := helpers.UUIDStrings(gc.remove)
	changed := changedFields(cur, after, gc.changed())
	if cur.RRule != after.RRule {
		changed = append(changed, "recurrence")
	}
	s.announce(ctx, who, resourceEventBusiness.CalendarEventUpdated, after, append(guestIDs(guestsNow), removed...), map[string]string{"changed": strings.Join(changed, ",")})
	s.effects.updated(ctx, who, cur, after, guests, guestsNow, true, removed)
	if organises {
		s.tells.tell(ctx, who, telling{what: toldChanged, event: after, was: cur, now: after, guestsBefore: guests, guestsAfter: guestsNow, changed: changed})
	}
	if !toldAbout(changed) {
		// One PUT, one notice: the series' own when it changed for its
		// guests, else each instance it moved.
		nowAt := map[int64]*models.Event{}
		for _, o := range read.overrides {
			if o.SeriesID != nil && *o.SeriesID == cur.ID && o.RecurrenceID != nil {
				nowAt[o.RecurrenceID.UnixNano()] = o
			}
		}
		for _, rid := range took {
			was := had[rid.UnixNano()]
			if was == nil {
				was = madeInstance(cur, rid).Event
			}
			if next := nowAt[rid.UnixNano()]; next != nil {
				s.instanceEdited(ctx, who, after, was, next, instanceRef(cur.ID, rid, cur.AllDay()), guestsNow, organises)
			}
		}
	}
	return DAVWrite{ETag: tag}, nil
}

// davWanted is the whole guest list an editor's PUT names, as the web's
// guest change takes one (guestsFor): each ATTENDEE by address, read by
// importedGuests' rule (invitable makes a member's address that member, and
// drops the organiser), and each guest the app was never shown kept: a
// member without an address (exportedGuests leaves them out), and every
// guest the reader's GET left out: the same audience that GET wrote for
// (icsForReader's guestsOf), so a PUT of what it served drops no one.
func (s *service) davWanted(ctx context.Context, cur *models.Event, guests []models.Attendee, ev ICS.Event, reader uuid.UUID) ([]GuestInput, error) {
	named, err := importedGuests(cur.ID, ev, func(string) bool { return false }, s.now())
	if err != nil {
		return nil, ErrDAVInvalidData
	}
	wanted := make([]GuestInput, 0, len(named))
	for _, a := range named {
		wanted = append(wanted, GuestInput{Email: a.Email, Name: a.Name, Role: a.Role})
	}
	shown := map[string]bool{}
	for _, a := range icsForReader(reader).guestsOf(cur, guests) {
		shown[a.Key().String()] = true
	}
	for _, a := range guests {
		switch {
		case shown[a.Key().String()]:
		case a.UserID != nil:
			wanted = append(wanted, GuestInput{UUID: a.UserID.String(), Role: a.Role})
		default:
			wanted = append(wanted, GuestInput{Email: a.Email, Name: a.Name, Role: a.Role})
		}
	}
	if !slices.ContainsFunc(guests, func(a models.Attendee) bool { return a.UserID != nil && shown[a.Key().String()] }) {
		return wanted, nil
	}
	people, err := s.peopleNamed(ctx, []*models.Event{cur}, map[uuid.UUID][]models.Attendee{cur.ID: guests})
	if err != nil {
		return nil, err
	}
	for _, a := range guests {
		if a.UserID != nil && shown[a.Key().String()] && addressOfPerson(*a.UserID, people).Email == "" {
			wanted = append(wanted, GuestInput{UUID: a.UserID.String(), Role: a.Role})
		}
	}
	return wanted, nil
}

// davGuestPut is a guest's PUT: their answer alone may change
// (davGuestAnswer, over the event as their GET serves it), and it is given
// through Answer, as on the web.
func (s *service) davGuestPut(ctx context.Context, who *model.UserInfo, on davSeen, cur *models.Event, g *icsGroup) (DAVWrite, error) {
	me := personOf(who)
	objs, err := s.davObjects(ctx, me, on, true)
	if err != nil {
		return DAVWrite{}, err
	}
	if len(objs) != 1 {
		return DAVWrite{}, errDAVNotReadBack
	}
	served, err := ICS.Read(bytes.NewReader(objs[0].ICS))
	if err != nil {
		return DAVWrite{}, err
	}
	was, _ := groupByUID([]ICS.Calendar{served})
	if len(was) != 1 || len(was[0].overrides) != len(g.overrides) {
		return DAVWrite{}, ErrDAVNeedPrivileges
	}
	email := davEmail(who)
	mine := func(a string) bool { return a == email }
	answer, err := davGuestAnswer(cur, *was[0].main, *g.main, mine)
	if err != nil {
		return DAVWrite{}, err
	}
	for i, o := range g.overrides {
		w := was[0].overrides[i]
		if (o.RecurrenceID == nil) != (w.RecurrenceID == nil) || o.RecurrenceID != nil && !o.RecurrenceID.Equal(*w.RecurrenceID) || o.Summary != w.Summary || !o.Start.Equal(w.Start) || !o.End.Equal(w.End) || o.Location != w.Location {
			return DAVWrite{}, ErrDAVNeedPrivileges
		}
	}
	if _, err := s.davAnswer(ctx, who, cur, davAnswerOf(answer), davAnswerOf(davPartStats(*was[0].main)[email])); err != nil {
		return DAVWrite{}, err
	}
	after, read, err := s.davAfter(ctx, who, on, davHref(cur))
	if err != nil {
		return DAVWrite{}, err
	}
	return DAVWrite{ETag: read.tags[after.ID].etag}, nil
}

// davGuestEdit is the PUT of a guest the event lets modify: an edit as the
// web lets them make one (davEdit), and their own answer through Answer.
func (s *service) davGuestEdit(ctx context.Context, who *model.UserInfo, on davSeen, cur *models.Event, guests []models.Attendee, g *icsGroup) (DAVWrite, error) {
	put, err := s.davEdit(ctx, who, on, cur, guests, g)
	if err != nil {
		return DAVWrite{}, err
	}
	me, had := personOf(who), Answer("")
	for _, a := range guests {
		if a.UserID != nil && *a.UserID == me {
			had = Answer(standingAnswer(cur, a).Response) // as the GET served it
		}
	}
	if said, err := s.davAnswer(ctx, who, cur, davAnswerOf(davPartStats(*g.main)[davEmail(who)]), had); err != nil || !said {
		return put, err
	}
	after, read, err := s.davAfter(ctx, who, on, davHref(cur))
	if err != nil {
		return DAVWrite{}, err
	}
	return DAVWrite{ETag: read.tags[after.ID].etag}, nil
}

// davAfter is the event named name as a GET now serves it, its etag and
// guests (read: its tags, guests and its series' instances): read once
// after a write.
func (s *service) davAfter(ctx context.Context, who *model.UserInfo, on davSeen, name string) (*models.Event, davRead, error) {
	rows, err := s.store.davNamed(ctx, on.cal, []string{name}, nil)
	if err != nil {
		return nil, davRead{}, err
	}
	if len(rows) == 0 {
		return nil, davRead{}, errDAVNotReadBack
	}
	seen, err := s.davSeenOf(ctx, personOf(who), davSeen{cal: on.cal, d: on.d, cals: on.cals}, rows[:1])
	if err != nil {
		return nil, davRead{}, err
	}
	if len(seen.rows) == 0 || seen.read.tags[seen.rows[0].ID].etag == "" {
		return nil, davRead{}, errDAVNotReadBack
	}
	return seen.rows[0], seen.read, nil
}

// DAVDelete is a DELETE of the event at name on a calendar: its organiser
// deletes it (soft, the whole series for a series) through Delete, as the
// web does, and a guest, one who may modify it too, answers no through
// Answer. If-Match holds
// first, as for a PUT.
func (s *service) DAVDelete(ctx context.Context, who *model.UserInfo, calendarID, name, ifMatch string) error {
	on, cur, _, err := s.davResolved(ctx, who, calendarID, name, nil)
	if err != nil {
		return err
	}
	if cur == nil || on.read.tags[cur.ID].busy {
		return ErrEventNotFound
	}
	if !CalDAV.PreconditionHolds(ifMatch, "", on.read.tags[cur.ID].etag) {
		return ErrDAVPrecondition
	}
	switch roleOf(cur, on.read.guests[cur.ID], personOf(who)) {
	case roleOrganiser:
		seq := cur.Sequence
		return s.Delete(ctx, who, cur.ID.String(), ScopeAll, &seq)
	case roleGuest: // with guests_can_modify too: a guest's DELETE is their answer
		_, err := s.Answer(ctx, who, cur.ID.String(), AnswerInput{Answer: Declined})
		return err
	}
	return ErrDAVNeedPrivileges
}
