package Calendar

// The calendar programme's contracts in this package
// (design/calendar-vs-gcal/PROGRAM.md §4.2 #38 and #41, §5): the event service
// A1 built, and the status chat reads (StatusFor, which A3 builds and chat A7
// shows as "In focus until 15:00", "Away until Monday").
//
// Events is the calendar in its one store (service.go): every read and write
// of an event for the person asking, with sequences, zones and the trash. On a
// server that keeps the two old stores (CALENDAR_STORE=graph) it answers
// ErrStoreOff, and the /event routes keep them (legacy.go). Statuses reads the person's events at a moment as the busy
// engine reads them (eventsOf), from whichever store is on; A3 adds "busy".

import (
	"context"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// Service is every read and write of an event, for the person asking; the
// rules (who may see, change or answer an event) are its own, and so are the
// errors (ErrEventNotFound, ErrOnlyCreatorChanges, ErrNotEventCreator,
// ErrCreatorCannotLeave, *EventInputError, *EventRefusal, *StaleError,
// ErrStoreOff, ErrMoving).
type Service interface {
	// Get is one event the person is on: an event, a series by its own id,
	// or one instance of a series by the instance's ("<series id>_<start>").
	Get(ctx context.Context, who *model.UserInfo, id string) (*Event, error)
	// Range is the person's events between from and to (at most 400 days),
	// each series as its instances, and whether there were more than one
	// answer holds.
	Range(ctx context.Context, who *model.UserInfo, from, to time.Time) ([]Event, bool, error)
	Create(ctx context.Context, who *model.UserInfo, in EventInput) (*Event, error)
	// Update changes an event at the sequence the writer read (CAL2); for an
	// instance, for the scope the patch says.
	Update(ctx context.Context, who *model.UserInfo, id string, p EventPatch) (*Event, error)
	// Delete puts an event in its organiser's trash, or, for an instance,
	// this event, this and following, or all events (scope); a sequence, when
	// given, must be what the writer read.
	Delete(ctx context.Context, who *model.UserInfo, id, scope string, sequence *int) error
	// Restore brings one back from the trash.
	Restore(ctx context.Context, who *model.UserInfo, id string) (*Event, error)
	// Trash is the person's deleted events, newest first, from after.
	Trash(ctx context.Context, who *model.UserInfo, after *TrashAfter) ([]Event, error)
	// Respond is a guest's answer to an event they are on, for all of it.
	Respond(ctx context.Context, who *model.UserInfo, id string, answer Answer) error
	// Answer is a guest's answer with a note, and another time proposed, for
	// all of an event or series, or for one instance alone (Scope "this").
	Answer(ctx context.Context, who *model.UserInfo, id string, in AnswerInput) (*Event, error)
	// DismissProposal sets aside a guest's proposal of another time (for
	// whoever may change the event).
	DismissProposal(ctx context.Context, who *model.UserInfo, id string, in DismissInput) (*Event, error)
	// Nudge asks again every guest who hasn't answered (the organiser's).
	Nudge(ctx context.Context, who *model.UserInfo, id string) (int, error)
	// GuestLink is a guest by email's answer link (the organiser's).
	GuestLink(ctx context.Context, who *model.UserInfo, id, email string) (string, error)
	// AddCall gives an event (a series, from any of its instances) its own
	// call, or answers the one it has; RemoveCall takes it off and ends it.
	// Both for whoever may change the event (calendar B11, eventCall.go).
	AddCall(ctx context.Context, who *model.UserInfo, id string) (*dgraphStruct.EventCall, error)
	RemoveCall(ctx context.Context, who *model.UserInfo, id string) error
	// AddFile puts a OneCamp doc or board on an event (a series, from any of
	// its instances), by reference; RemoveFile takes it off. Both for whoever
	// may change the event, and AddFile for someone who may open the thing
	// (eventFiles.go).
	AddFile(ctx context.Context, who *model.UserInfo, id string, ref FileRef) (*Event, error)
	RemoveFile(ctx context.Context, who *model.UserInfo, id string, ref FileRef) (*Event, error)
	// SetCallLobby makes the event's invitees knock at its call, or come in by
	// their own invitation again, for whoever may change the event (meet-02).
	SetCallLobby(ctx context.Context, who *model.UserInfo, id string, inviteesWait bool) (*dgraphStruct.EventCall, error)
	// SetRecapToGuests turns the organiser's "Send the recap to guests" on or
	// off for an event (a series, from any of its instances): its call's
	// recap is emailed to its guests by email (recap.go). The organiser's
	// alone.
	SetRecapToGuests(ctx context.Context, who *model.UserInfo, id string, on bool) (*Event, error)
	// JoinRoom is the event's call room for whoever may read its details,
	// made ready for its first join when ready (gcal-15 head B, eventRoom.go).
	JoinRoom(ctx context.Context, who *model.UserInfo, id string, ready bool) (*Joining, error)
	// CallArtefactKeys is what the event's call files what it makes under,
	// for whoever may read the event (meet-02, callPeople.go).
	CallArtefactKeys(ctx context.Context, who *model.UserInfo, id string) (CallKeys, error)
	// CallArtefactKeysToChange is CallArtefactKeys for whoever may change the
	// event, to delete what its call made or bring it back (callPeople.go).
	CallArtefactKeysToChange(ctx context.Context, who *model.UserInfo, id string) (CallKeys, error)
	// EventsTheyMayChange is which of events (uuids or instances' refs) who
	// may change, by CallArtefactKeysToChange's rule, for a page in two reads
	// (changeRule.go): Settings > Archive's recordings filed under events.
	EventsTheyMayChange(ctx context.Context, who *model.UserInfo, events []string) (map[string]bool, error)
	// Reminders is the person's own reminders for an event or series (an
	// instance's are its series'), and whether they are the default's.
	Reminders(ctx context.Context, who *model.UserInfo, id string) (Reminders, error)
	// SetReminders sets them (nil goes back to the default; empty is none).
	SetReminders(ctx context.Context, who *model.UserInfo, id string, minutes, email []int) (Reminders, error)
	// Snooze brings a reminder of an occurrence back: in five minutes, when
	// it starts, or a minute before. It says when.
	Snooze(ctx context.Context, who *model.UserInfo, id string, until SnoozeFor) (time.Time, error)
	// Export writes every event the person is on as one iCalendar file, and
	// says how many events it holds.
	Export(ctx context.Context, who *model.UserInfo, to io.Writer) (int, error)
	// MoveFrom starts moving every calendar of the person's own link at a
	// provider ("google", "microsoft") into OneCamp, and SyncStatus says where
	// it stands.
	MoveFrom(ctx context.Context, who *model.UserInfo, provider string) (*SyncStatus, error)
	// ContainerCalendarFor is a project's, a channel's or a team's own
	// calendar (kind "project", "channel" or "team"), made the first time,
	// for someone who may see that container.
	ContainerCalendarFor(ctx context.Context, who *model.UserInfo, kind, containerUUID string) (uuid.UUID, error)
	// Calendars are the calendars the person may see; CalendarEvents the
	// events on those of them asked for, between from and to.
	Calendars(ctx context.Context, who *model.UserInfo) ([]CalendarView, error)
	CalendarEvents(ctx context.Context, who *model.UserInfo, ids []string, from, to time.Time) ([]Event, bool, error)
	// PersonCalendar is a member's own calendar, to lay over the asker's;
	// Shares and Share are who a calendar the asker manages is shared with.
	PersonCalendar(ctx context.Context, who *model.UserInfo, personUUID string) (uuid.UUID, error)
	Shares(ctx context.Context, who *model.UserInfo, id string) ([]CalendarShare, error)
	Share(ctx context.Context, who *model.UserInfo, id, personUUID, level string) error
	// UpdateCalendar renames or recolours a calendar the asker manages.
	UpdateCalendar(ctx context.Context, who *model.UserInfo, id string, p CalendarPatch) error
	// Secret feeds (calendar B8): whether who has one of a calendar, a new
	// one (its link given once), none, and the calendar a link names; id
	// WorkspaceFeedID is their link to everything they may see.
	Feed(ctx context.Context, who *model.UserInfo, id string) (*FeedView, error)
	MakeFeed(ctx context.Context, who *model.UserInfo, id, scope string) (*FeedView, error)
	StopFeed(ctx context.Context, who *model.UserInfo, id string) error
	FeedICS(ctx context.Context, token string) ([]byte, error)
	// A workspace admin's (basecamp-05): every live link, never its address,
	// and any one stopped by its id, audited.
	Feeds(ctx context.Context, admin *model.UserInfo) (*FeedList, error)
	StopAnyFeed(ctx context.Context, admin *model.UserInfo, id string) error
	// Calendars read from an address (calendar B8): who's, one added (read
	// once first), one read now, and one removed with everything on it.
	Subscriptions(ctx context.Context, who *model.UserInfo) ([]SubscriptionView, error)
	Subscribe(ctx context.Context, who *model.UserInfo, address, name, hue string) (*SubscriptionView, error)
	RefreshSubscription(ctx context.Context, who *model.UserInfo, calendarID string) (*SubscriptionView, error)
	Unsubscribe(ctx context.Context, who *model.UserInfo, calendarID string) error
	SyncStatus(ctx context.Context, who *model.UserInfo, provider string) (*SyncStatus, error)
	// An admin's ledger of every sync link, and their break of one
	// (syncLedger.go; the /admin gate is the check).
	SyncLedger(ctx context.Context, admin *model.UserInfo, q url.Values) (*SyncLedger, error)
	BreakSyncLink(ctx context.Context, admin *model.UserInfo, id string) error
	// The caller's sync conflicts (syncConflicts.go): their open ones, Keep
	// mine (their losing version back, as their own edit) and dismiss. Only
	// the event's owner: ErrNoSuchSyncConflict for anyone else.
	SyncConflicts(ctx context.Context, who *model.UserInfo, q url.Values) (*SyncConflicts, error)
	KeepMine(ctx context.Context, who *model.UserInfo, id string) (*Event, error)
	DismissConflict(ctx context.Context, who *model.UserInfo, id string) error
	// CalDAV read (gcal-8 H5a, caldav.go): who's calendars with their ctags,
	// the events on one with their etags and its ctag, and one event as
	// iCalendar.
	DAVCalendars(ctx context.Context, who *model.UserInfo) ([]DAVCalendar, error)
	DAVItems(ctx context.Context, who *model.UserInfo, calendarID string, withToken bool) (DAVListing, error)
	DAVEvent(ctx context.Context, who *model.UserInfo, calendarID, eventID string) ([]byte, string, error)
	// CalDAV reports (gcal-8 H5b, caldavReport.go): calendar-query,
	// calendar-multiget and sync-collection on one calendar.
	DAVQuery(ctx context.Context, who *model.UserInfo, calendarID string, from, to *time.Time, withData bool) ([]DAVObject, error)
	DAVMultiget(ctx context.Context, who *model.UserInfo, calendarID string, eventIDs []string, withData bool) ([]DAVObject, error)
	DAVSync(ctx context.Context, who *model.UserInfo, calendarID, token string, withData bool) (DAVSyncDelta, error)
	// CalDAV write (gcal-8 H6, caldavWrite.go): a PUT and a DELETE at an
	// app's href on a calendar.
	DAVPut(ctx context.Context, who *model.UserInfo, calendarID, name string, body []byte, ifMatch, ifNoneMatch string) (DAVWrite, error)
	DAVDelete(ctx context.Context, who *model.UserInfo, calendarID, name, ifMatch string) error
}

// DontSendIf is ctx for a write whose writer answered "Tell guests?" with
// notify: "none" is Don't send (D-CAL-5), and guests are told in their inbox
// alone; anything else sends.
func DontSendIf(ctx context.Context, notify string) context.Context {
	return withoutSending(ctx, notify)
}

// Answer is a guest's answer to an invitation, named as iCalendar's PARTSTAT.
type Answer string

const (
	Accepted  Answer = "accepted"
	Declined  Answer = "declined"
	Tentative Answer = "tentative"
)

// ErrUnavailable is something the calendar can't do yet.
var ErrUnavailable = errors.New("calendar: that isn't available yet")

// Events is the event service everything asks.
var Events Service = stored

// StatusKind is what someone's calendar says of them at a moment.
type StatusKind string

const (
	StatusAway  StatusKind = "away"  // time off
	StatusFocus StatusKind = "focus" // focus time
	StatusBusy  StatusKind = "busy"  // in an event: A3 answers it
)

// Status is what someone's calendar says of them at a moment, and until when.
// Never what an event is called.
type Status struct {
	Kind  StatusKind `json:"kind,omitempty"`
	Until *time.Time `json:"until,omitempty"`
}

// StatusReader is the calendar's answer to chat's presence (chat PROGRAM.md
// A7, calendar PROGRAM.md §1 #13).
type StatusReader interface {
	// StatusFor is what personUUID's calendar says of them at at: an empty
	// Status when it says nothing.
	StatusFor(ctx context.Context, personUUID string, at time.Time) (Status, error)
}

// Statuses is the status everything asks.
var Statuses StatusReader = todaysStatuses{}

// todaysStatuses is the person's events running at the moment: time off, and
// focus time, read as the busy engine reads them (eventsOf): from the one
// store when it is on, else from the graph, where away lives alone and focus
// as in Postgres.
type todaysStatuses struct{}

func (todaysStatuses) StatusFor(ctx context.Context, personUUID string, at time.Time) (Status, error) {
	events, err := eventsOf(ctx, personUUID, &at, &at)
	if err != nil {
		return Status{}, err
	}
	// Away and focus first (their own events, as the push gate counts them),
	// then a meeting they're in (calendar A3).
	return meetingStatus(ctx, personUUID, at, statusAt(events, personUUID, at))
}

// statusAt is what events say of personUUID at at, as the push gate counts
// a running event (started, not yet ended) of theirs: time off before focus
// time, each until the last of its kind running then ends. Only the events
// they made count, as for the push gate (FocusStore's Running) and the
// workload: the events read include those they're invited to, and a guest of
// a teammate's holiday isn't away. A deleted event says nothing. Pure.
func statusAt(events []*dgraphStruct.DgraphEvent, personUUID string, at time.Time) Status {
	var away, focus *time.Time
	later := func(was, end *time.Time) *time.Time {
		if was == nil || end.After(*was) {
			return end
		}
		return was
	}
	for _, e := range events {
		if e == nil || e.StartTime == nil || e.EndTime == nil || e.StartTime.After(at) || !e.EndTime.After(at) {
			continue
		}
		if e.DeletedAt != nil && e.DeletedAt.Year() > 1970 {
			continue
		}
		if e.CreatedBy == nil || !strings.EqualFold(e.CreatedBy.Uuid, personUUID) {
			continue
		}
		switch {
		case e.IsAway != nil && *e.IsAway:
			away = later(away, e.EndTime)
		case e.IsFocus != nil && *e.IsFocus:
			focus = later(focus, e.EndTime)
		}
	}
	switch {
	case away != nil:
		return Status{Kind: StatusAway, Until: away}
	case focus != nil:
		return Status{Kind: StatusFocus, Until: focus}
	}
	return Status{}
}
