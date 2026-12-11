package notification

// Seeing that a teammate has paused notifications, and Slack's "notify
// anyway": one urgent ping a day, in a DM, that reaches their devices through
// a pause or quiet hours.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	notifylevel "github.com/akashc777/OneCamp/business/NotifyLevel"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	chatDomain "github.com/akashc777/OneCamp/domain/Chat"
	chatLevels "github.com/akashc777/OneCamp/domain/UserChatNotification"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	urgentModels "github.com/akashc777/OneCamp/models/postgres/UrgentPing"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
	"github.com/google/uuid"
)

// HeldStatus is whether someone's notifications are held right now, until
// when, and why ("paused", "away", "focus" or "quiet_hours"). Empty Reason:
// not held. For time off, Back is the day the person is back, and the only
// part of it that leaves: its JSON never carries Until (MarshalJSON), so no
// one learns when a timed day off ends, nor anything else the event says.
type HeldStatus struct {
	Until  *time.Time `json:"until,omitempty"`
	Reason string     `json:"reason,omitempty"`
	Back   string     `json:"back,omitempty"`
}

// MarshalJSON is the status as it may leave: time off as its day back alone.
func (s HeldStatus) MarshalJSON() ([]byte, error) {
	type shown HeldStatus
	if s.Reason == "away" {
		s.Until = nil
	}
	return json.Marshal(shown(s))
}

// HeldFor reads a preference row as a status at now: the same rules the push
// gate and the email dispatcher hold by, so what a teammate sees is what
// happens. A pause, the focus time or the time off the person is in,
// whichever lasts longest (QuietUntil), then quiet hours. Focus time was left
// out: during it pushes were held, but the sender saw no bar and Notify
// anyway said "not paused". Pure.
func HeldFor(p *prefModels.UserNotificationPreference, now time.Time) HeldStatus {
	if p == nil {
		return HeldStatus{}
	}
	if until := p.QuietUntil(now); until != nil {
		// Named for whichever lasts to that time: the pause when it does;
		// else time off over focus time, the longer absence, with its day back.
		at := *until
		switch {
		case p.NotificationsPausedUntil != nil && !p.NotificationsPausedUntil.Before(at):
			return HeldStatus{Until: &at, Reason: "paused"}
		case p.AwayUntil != nil && p.AwayUntil.After(now):
			return HeldStatus{Until: &at, Reason: "away", Back: p.AwayBack}
		}
		return HeldStatus{Until: &at, Reason: "focus"}
	}
	// The person's hours (a schedule, or the daily window): only until when
	// is told, never the hours themselves.
	if at, deferred := p.QuietHoursUntil(now); deferred {
		return HeldStatus{Until: &at, Reason: "quiet_hours"}
	}
	return HeldStatus{}
}

// HeldStatusOf is a teammate's status, read without creating a row for them.
// Time off is in it: for what the app decides (Notify anyway), never shown
// as it is (HeldStatusFor).
func HeldStatusOf(userID uuid.UUID, now time.Time) (HeldStatus, error) {
	return HeldFor(heldPrefsOf(userID), now), nil
}

// HeldStatusFor is userID's status as viewer, on ctx, may see it: time off,
// as its day back, only when viewer ActsAsPerson (as AwayBackFor); anyone
// else sees what was shown before time off held anything (a pause, focus
// time, quiet hours), never "away" nor its day.
func HeldStatusFor(ctx context.Context, viewer *userModels.UserInfo, userID uuid.UUID, now time.Time) HeldStatus {
	p := heldPrefsOf(userID)
	if p != nil && !ActsAsPerson(ctx, viewer) {
		p.AwayUntil, p.AwayBack = nil, ""
	}
	return HeldFor(p, now)
}

// heldPrefsOf is what holds userID's notifications, read without creating a
// row for them; nil when it can't be read (nothing is held then).
func heldPrefsOf(userID uuid.UUID) *prefModels.UserNotificationPreference {
	p, err := prefModels.GetByUserID(userID)
	if err != nil {
		// No row is no preferences, but focus time and time off are events in
		// their calendar, and their schedule a preference of their own, which
		// the push gate holds by all the same.
		p = &prefModels.UserNotificationPreference{UserID: userID}
		h, err := prefModels.CalendarHoldOf(context.Background(), userID)
		if err != nil {
			return nil
		}
		p.FocusUntil, p.AwayUntil, p.AwayBack = h.FocusUntil, h.AwayUntil, h.AwayBack
		if p.Schedule, err = prefModels.ScheduleOf(context.Background(), userID); err != nil {
			return nil
		}
	}
	return p
}

// UrgentError is a ping that can't be sent; its text is written for people.
type UrgentError struct{ Msg string }

func (e *UrgentError) Error() string { return e.Msg }

const urgentPerDay = 1

// errNotAPerson is why anything but a person is refused.
const errNotAPerson = "Only a person can notify someone through a pause or quiet hours. " +
	"Agents, bots and API tokens wait until they're back."

// senderRefused is the refusal when sender is not a person at the keyboard,
// and nil when they are.
//
// A pause is someone saying "not now", and notify anyway is one person
// deciding it can't wait. An agent, a bot or a script holding an API token
// (agent-bound or not, MCP included) can't make that call for anyone: let
// one through and a pause holds against everything but automation. The
// route is served to signed-in sessions only, and this holds whatever
// reaches the function: a bot or external account, a request carrying an
// API token, and work an agent run or a schedule started (the context then
// says what initiated it, business/AdminAudit).
func senderRefused(ctx context.Context, sender *userModels.UserInfo) *UrgentError {
	if !ActsAsPerson(ctx, sender) {
		return &UrgentError{errNotAPerson}
	}
	return nil
}

// ActsAsPerson is whether who, on ctx, is a workspace member at the keyboard:
// a member (not a bot, nor an external account: a guest, a connected org's
// person), in the app, not through an API token (nor work one queued), nor
// in an agent run or a schedule (the context then says what initiated it,
// business/AdminAudit). What only a teammate may do or see asks it: Notify
// anyway, and the day a teammate's time off ends (AwayBackFor).
func ActsAsPerson(ctx context.Context, who *userModels.UserInfo) bool {
	if who == nil {
		return false
	}
	pg, dg := who.UserPostgresInfo, who.UserDgraphInfo
	if !pg.IsMember() || dg.IsBot || dg.IsExternal ||
		strings.HasSuffix(helpers.NormalizeEmail(pg.EmailID), helpers.BotEmailDomain) {
		return false
	}
	if ctx != nil {
		if ctx.Value(helpers.ApiTokenIDContextKey) != nil || helpers.ActsThroughToken(ctx) {
			return false
		}
		if _, set := auditBusiness.InitiatorFromCtx(ctx); set {
			return false
		}
	}
	return true
}

// awayHoldOf is person's calendar hold now (prefModels CalendarHoldOf), the
// one read AwayFor answers from; a seam for tests.
var awayHoldOf = prefModels.CalendarHoldOf

// AwayFor is the time off person is in now as viewer may know of it: only
// when viewer ActsAsPerson (with no read for one who doesn't), and then
// nothing of the event but the day they're back and the instant it ends,
// which names the span (business/Conversation answers a DM once per span).
// "" and a zero time when none runs, for a refused viewer, when the read
// fails (no time off known is never an error, so a profile still reads), and
// for a day back with no end: a time off that names no span is none (the
// store fills both from the same events, or neither).
func AwayFor(ctx context.Context, viewer *userModels.UserInfo, person uuid.UUID) (back string, until time.Time) {
	if !ActsAsPerson(ctx, viewer) {
		return "", time.Time{}
	}
	h, err := awayHoldOf(ctx, person)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Notification AwayFor %s: %+v", person, err)
		return "", time.Time{}
	}
	if h.AwayUntil == nil || h.AwayBack == "" {
		return "", time.Time{}
	}
	return h.AwayBack, *h.AwayUntil
}

// AwayBackFor is the day person is back from the time off they are in now
// ("YYYY-MM-DD"), as viewer may see it: AwayFor's day, by AwayFor's rule.
func AwayBackFor(ctx context.Context, viewer *userModels.UserInfo, person uuid.UUID) string {
	back, _ := AwayFor(ctx, viewer, person)
	return back
}

// NotifyAnyway sends one urgent ping from sender to a teammate they have a DM
// with, through a pause or quiet hours, at most once a day per pair.
//
// Only a person may: see senderRefused.
func NotifyAnyway(ctx context.Context, sender *userModels.UserInfo, recipient uuid.UUID, now time.Time) error {
	if e := senderRefused(ctx, sender); e != nil {
		return e
	}
	if recipient == sender.UserPostgresInfo.Id {
		return &UrgentError{"You can't ping yourself."}
	}
	status, err := HeldStatusOf(recipient, now)
	if err != nil {
		return err
	}
	if status.Reason == "" {
		return &UrgentError{"Their notifications aren't paused; your message already reached them."}
	}
	grp := helpers.GetGroupingId(sender.UserDgraphInfo.Uuid, recipient.String())
	dm, err := chatDomain.GetDgraphDmBasicInfoFromDgraph(ctx, sender.UserDgraphInfo.Uid, grp)
	if err != nil || dm == nil || dm.ParticipantIsMember == 0 {
		return &UrgentError{"Message them first, then notify them if it's urgent."}
	}
	inDM := false
	for _, p := range dm.Participants {
		if p != nil && p.Uuid == recipient.String() {
			inDM = true
		}
	}
	if !inDM {
		return &UrgentError{"Message them first, then notify them if it's urgent."}
	}
	// Their own setting for the DM, by the one level rule (NotifyLevel Hears):
	// an urgent ping is for them (Named), so "Nothing" refuses it as it
	// silences everything else there, and "Mentions" or no setting lets it
	// through. One read, of the recipient alone.
	levels, err := chatLevels.GetLevelsInConversation(ctx, grp, []string{recipient.String()})
	if err != nil {
		return err
	}
	if !notifylevel.Hears(levels, strings.ToLower(recipient.String()), notifylevel.Named) {
		return &UrgentError{"They've turned off notifications for this conversation."}
	}
	if claimed, err := urgentModels.Claim(ctx, sender.UserPostgresInfo.Id, recipient, now.Add(-24*time.Hour), urgentPerDay); err != nil {
		return err
	} else if !claimed {
		return &UrgentError{"You've already notified them today. They'll see your messages when they're back."}
	}
	name := sender.UserDgraphInfo.DisplayName()
	data := map[string]string{
		firebaseInit.FIREBASE_PUSH_DATA_TYPE:     firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHAT,
		firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID:  grp,
		firebaseInit.FIREBASE_PUSH_DATA_TITLE:    "Urgent from " + name,
		firebaseInit.FIREBASE_PUSH_DATA_BODY:     name + " says it can't wait. Open your messages.",
		firebaseInit.FIREBASE_PUSH_DATA_USERNAME: name,
		firebaseInit.FIREBASE_PUSH_DATA_ICON:     userBusiness.GetSignedProfileURL(ctx, sender.UserDgraphInfo.ProfileKey),
	}
	// Through the pause, to every device and the desktop app. Someone with
	// neither is recorded all the same: they'll see the DM, and one ping a
	// day holds.
	noticeID := "urgent:" + grp + ":" + now.UTC().Format(time.RFC3339)
	if err := DeliverThroughPause(ctx, []string{recipient.String()}, data, noticeID); err != nil {
		helpers.LogErrorWithContext(ctx, "notification/NotifyAnyway push err: %+v", err)
		return errors.New("couldn't reach their devices")
	}
	return nil
}
