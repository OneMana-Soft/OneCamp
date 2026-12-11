package Calendar

// An admin sets someone's time off (V-1705 H1, basecamp-37 C2; MAIN's ruling
// 13:4x 3 Dec). The permission model:
//
//   - WHO: a workspace admin or the owner, in the app: the role is read on
//     the server (who), never from the request. A member is refused; so is a
//     call through an API token, which acts at most as a member
//     (helpers.ActsThroughToken), and an agent: an agent never sets a
//     person's away.
//   - FOR WHOM: a live member of this workspace, by the one rule
//     (business/Principal MembersAmong: not deactivated, not an external
//     guest, not a bot). Another admin and the owner are members too.
//   - WHAT: one out-of-office event the person owns (created_by, on their own
//     calendar), so every reader of their away reads it as theirs; set_by
//     names the admin. The decline rule is off unless the admin turns it on.
//   - LIMITS: at most 366 days; an overlap with the person's time off is
//     refused naming its dates, a repeating one's by the instance that
//     overlaps. The overlap read takes only their time off's times and rules
//     (kindSpans), and its series are expanded by the calendar's own
//     expander; nothing else of their calendar is read, and the answer is the
//     one event written.
//   - AUDIT: the row (calendar.time_off_set_for) is written before the event;
//     no row, no event. The calendar's own row names the admin as the actor.
//   - TOLD: the person gets one inbox notice naming the admin and the dates,
//     opening the event. No email.

import (
	"context"
	"errors"
	"strings"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// The refusals of setTimeOffFor: who may not set it (403), and for whom or
// how long it can't be (422).
var (
	ErrTimeOffAdminsOnly   = &EventRefusal{msg: "Only a workspace admin can set someone's time off."}
	ErrTimeOffThroughToken = &EventRefusal{msg: "An admin sets someone's time off in the app, not through an API token."}
	ErrTimeOffByAgent      = &EventRefusal{msg: "An agent can't set anyone's time off."}
	ErrTimeOffNotForThem   = errors.New("Time off can be set only for someone active in this workspace, not a guest, a bot or someone deactivated.")
	ErrTimeOffTooLong      = errors.New("Time off can be at most 366 days.")
)

// maxTimeOffDays is the longest time off an admin sets at once.
const maxTimeOffDays = 366

// TimeOffOverlapError is time off that overlaps the person's own: its dates
// (an all-day end is the day after its last day), never its title, and its
// time in the calendar's words (whenWords) for the message.
type TimeOffOverlapError struct {
	Start string `json:"start"`
	End   string `json:"end"`
	words string
}

func (e *TimeOffOverlapError) Error() string {
	return "They already have time off on " + e.words + ". Change that instead."
}

// TimeOffInput is what an admin sends to set someone's time off: what the
// person's own out-of-office event takes of its time, and its decline rule
// (off when absent). No guests, rooms, files or task.
type TimeOffInput struct {
	Start       When      `json:"start"`
	End         When      `json:"end"`
	OutOfOffice *OOOInput `json:"out_of_office"`
}

// The audit action and the inbox notice of time off set for someone.
const (
	timeOffSetFor    = "calendar.time_off_set_for"
	noticeTimeOffSet = "calendar.time_off_set"
)

// recordTimeOff writes the audit row before the change: no row, no change.
// A seam for tests.
var recordTimeOff = auditBusiness.RecordedAs

// SetTimeOffFor is an admin setting the time off of the person whose id is
// personID (see the file's comment).
func SetTimeOffFor(ctx context.Context, admin *model.UserInfo, personID string, in TimeOffInput) (*Event, error) {
	return stored.setTimeOffFor(ctx, admin, personID, in)
}

func (s *service) setTimeOffFor(ctx context.Context, admin *model.UserInfo, personID string, in TimeOffInput) (*Event, error) {
	if helpers.GetApiAgentID(ctx) != "" || helpers.IsAgentWrite(ctx) {
		return nil, ErrTimeOffByAgent
	}
	if helpers.ActsThroughToken(ctx) {
		return nil, ErrTimeOffThroughToken
	}
	if admin == nil || !admin.UserPostgresInfo.IsAdmin || personOf(admin) == uuid.Nil {
		return nil, ErrTimeOffAdminsOnly
	}
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	person, err := uuid.Parse(strings.TrimSpace(personID))
	if err != nil || person == uuid.Nil {
		return nil, ErrTimeOffNotForThem
	}
	live, err := s.store.membersNow(ctx, []uuid.UUID{person})
	if err != nil {
		return nil, err
	}
	if !live[person] {
		return nil, ErrTimeOffNotForThem
	}
	zone := s.zoneOf(ctx, person)
	e := blank(zone)
	e.Kind = string(EventAway)
	if err := setWhen(e, in.Start, in.End); err != nil {
		return nil, err
	}
	w := timeOffWindow(e)
	if tooLong(e, w) {
		return nil, ErrTimeOffTooLong
	}
	rule := models.OOORule{Decline: models.OOODeclineNone}
	if in.OutOfOffice != nil {
		if rule, err = oooRuleOf(in.OutOfOffice, EventAway); err != nil {
			return nil, err
		}
	}
	theirs, err := s.store.kindSpans(ctx, person, EventAway, w)
	if err != nil {
		return nil, err
	}
	over, err := firstOverlap(ctx, theirs, w)
	if err != nil {
		return nil, err
	}
	if over != nil {
		// Named on the person's clock: the zone of that time off, else
		// theirs; never a zone the request named.
		if over.TZ != "" {
			zone = over.TZ
		}
		return nil, overlapOf(over, zone)
	}
	by := personOf(admin)
	e.ID = s.newID()
	// An admin's own time off, set through this route, is theirs: no one
	// else set it.
	if by != person {
		e.SetBy = &by
	}
	meta := map[string]interface{}{"person": person.String(), "event": e.ID.String(),
		"start": w.FromDate, "end": w.ToDate, "decline": rule.Decline != models.OOODeclineNone}
	p := auditBusiness.Principal{ID: &by, Email: admin.UserPostgresInfo.EmailID, Kind: auditBusiness.ActorHuman}
	var created *models.Event
	if err := recordTimeOff(ctx, p, timeOffSetFor, auditBusiness.CategoryCalendar, "set someone's time off", meta, func() error {
		var err error
		created, _, err = s.create(ctx, admin, person, e, nil, nil, false)
		return err
	}); err != nil {
		return nil, err
	}
	// The event is written: a rule that can't be kept is logged, as Create
	// logs it.
	if in.OutOfOffice != nil {
		if err := s.keepRule(ctx, created, rule); err != nil {
			helpers.LogErrorWithContext(ctx, "business/Calendar.setTimeOffFor: out-of-office rule for %s not kept: %v", created.ID, err)
		}
	}
	s.tellTimeOffSet(ctx, admin, created)
	return s.view(ctx, admin, single(created), nil), nil
}

// timeOffWindow is the time e covers, for the overlap read and the audit
// row: its instants, and its dates in its zone (an all-day end is the day
// after its last day).
func timeOffWindow(e *models.Event) models.Window {
	from, to := spanOf(e)
	if e.AllDay() {
		return models.Window{From: from, To: to, FromDate: e.StartDate, ToDate: e.EndDate}
	}
	return models.Window{From: from, To: to, FromDate: dateIn(from, e.TZ, false), ToDate: dateIn(to, e.TZ, true)}
}

// dateIn is t's date in zone, or for an end not at the start of its day
// there, the date after (the end of a span of dates). The day is dayOf's,
// built in UTC: midnight may not exist in the zone (where daylight time
// starts at midnight, or a day is skipped), and a midnight built there
// lands on the day before.
func dateIn(t time.Time, zone string, end bool) string {
	loc, err := loadZone(zone)
	if err != nil {
		loc = time.UTC
	}
	day := dayOf(t, loc)
	// An end after the start of its day reaches into the next.
	if end && dayOf(t.Add(-time.Nanosecond), loc).Equal(day) {
		day = day.AddDate(0, 0, 1)
	}
	return day.Format(dateLayout)
}

// tooLong is time off longer than maxTimeOffDays: by its dates, or by its
// hours.
func tooLong(e *models.Event, w models.Window) bool {
	if e.AllDay() {
		first, err1 := time.Parse(dateLayout, w.FromDate)
		after, err2 := time.Parse(dateLayout, w.ToDate)
		return err1 != nil || err2 != nil || after.Sub(first) > maxTimeOffDays*24*time.Hour
	}
	return w.To.Sub(w.From) > maxTimeOffDays*24*time.Hour
}

// firstOverlap is the earliest of the person's time off that overlaps w, its
// bounds not counted in (time off that ends the day another starts doesn't
// overlap it), or nil: single events as the rows hold them, and each series'
// instances in w as the calendar expands them, with the overrides read beside
// them (the rows with a series id). No read of its own.
func firstOverlap(ctx context.Context, rows []*models.Event, w models.Window) (*models.Event, error) {
	var own, overrides []*models.Event
	for _, r := range rows {
		if r.SeriesID != nil {
			overrides = append(overrides, r)
		} else {
			own = append(own, r)
		}
	}
	byInstance, err := overridesRead(ctx, own, w, func(context.Context, []uuid.UUID, models.Window) ([]*models.Event, error) {
		return overrides, nil
	})
	if err != nil {
		return nil, err
	}
	for _, in := range expandInstances(ctx, own, byInstance, w, maxInstances) {
		if overlapsWithin(in.Event, w) {
			return in.Event, nil
		}
	}
	return nil, nil
}

// overlapsWithin is whether e's time overlaps w, its bounds not counted in:
// by its dates when it is all day, else by its instants.
func overlapsWithin(e *models.Event, w models.Window) bool {
	if e.AllDay() {
		return e.StartDate < w.ToDate && e.EndDate > w.FromDate
	}
	return e.StartAt != nil && e.EndAt != nil && e.StartAt.Before(w.To) && e.EndAt.After(w.From)
}

// overlapOf is the refusal naming the person's time off s (an event, or a
// series' instance), by its dates, and in words on a clock in zone.
func overlapOf(s *models.Event, zone string) *TimeOffOverlapError {
	loc, err := loadZone(zone)
	if err != nil {
		loc = time.UTC
	}
	if s.AllDay() {
		return &TimeOffOverlapError{Start: s.StartDate, End: s.EndDate, words: whenWords(s, loc)}
	}
	o := &TimeOffOverlapError{}
	if s.StartAt != nil && s.EndAt != nil {
		o.Start, o.End, o.words = dateIn(*s.StartAt, zone, false), dateIn(*s.EndAt, zone, true), whenWords(s, loc)
	}
	return o
}

// tellTimeOffSet tells the person, once, that admin set their time off e:
// an inbox notice naming the admin and the dates, opening the event, through
// the notices every calendar change goes by. No email.
func (s *service) tellTimeOffSet(ctx context.Context, admin *model.UserInfo, e *models.Event) {
	loc, err := loadZone(e.TZ)
	if err != nil {
		loc = time.UTC
	}
	id := e.ID.String()
	actor := admin.UserDgraphInfo
	tellNotice(ctx, notificationBusiness.Notice{
		Kind: noticeTimeOffSet, ResourceKind: KindEvent, ResourceUUID: id,
		Actor: &actor, Data: whenData(e), DedupKey: noticeTimeOffSet + "|" + id,
		Title: actor.DisplayName() + " set your time off", Body: whenWords(e, loc), Path: eventPath(id),
		Push: &notificationBusiness.Push{Type: firebaseInit.FIREBASE_PUSH_DATA_TYPE_CALENDAR, ID: id, Tag: "calendar:" + id},
	}, []notificationBusiness.NoticeRecipient{{UserUUID: e.CreatedBy.String(), Reason: "time_off"}})
}
