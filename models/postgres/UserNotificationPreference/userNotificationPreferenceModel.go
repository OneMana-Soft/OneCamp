package models

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// UserNotificationPreference is the per-user master switchboard for emails.
// All flags are sticky-on at creation time so users who never visit the
// settings page still get the documented default (everything except digests).
type UserNotificationPreference struct {
	ID                uuid.UUID `json:"id"`
	UserID            uuid.UUID `json:"user_id"`
	EmailEnabled      bool      `json:"email_enabled"`
	EmailMentions     bool      `json:"email_mentions"`
	EmailDMs          bool      `json:"email_dms"`
	EmailTaskAssigned bool      `json:"email_task_assigned"`
	EmailTaskStatus   bool      `json:"email_task_status"`
	EmailComments     bool      `json:"email_comments"`
	EmailCalls        bool      `json:"email_calls"`
	// The calendar's emails by kind (migration 578), as Google lets each
	// person choose: invitations (a booking of their time is one), changes
	// (a cancellation is one), and replies to events they organise. A
	// reminder by email has no switch here: the person asked for it.
	EmailCalendarInvites bool `json:"email_calendar_invites"`
	EmailCalendarChanges bool `json:"email_calendar_changes"`
	EmailCalendarAnswers bool `json:"email_calendar_answers"`
	// EmailCalendarRecaps is the recap of an event's call they're on
	// (migration 594): on unless they turn it off.
	EmailCalendarRecaps  bool    `json:"email_calendar_recaps"`
	EmailChannelInvites  bool    `json:"email_channel_invites"`
	EmailOnlyWhenOffline bool    `json:"email_only_when_offline"`
	EmailDigestFrequency string  `json:"email_digest_frequency"`
	QuietHoursEnabled    bool    `json:"quiet_hours_enabled"`
	QuietHoursStart      *string `json:"quiet_hours_start,omitempty"`
	QuietHoursEnd        *string `json:"quiet_hours_end,omitempty"`
	QuietHoursTZ         *string `json:"quiet_hours_tz,omitempty"`
	// NotificationsPausedUntil is a pause the person set (Slack's "pause
	// notifications"); nil or past means not paused. See domain/UserFCMToken.
	NotificationsPausedUntil *time.Time `json:"notifications_paused_until,omitempty"`
	// ReadReceipts is whether others in a DM or group chat see when this
	// person has read it; off, they don't see others' either.
	ReadReceipts bool `json:"read_receipts"`
	// RecordViews is whether this person's views of a doc are recorded, for
	// "Viewed by" and a doc's insights; off ("Don't record my views"), neither
	// hears of them (docs C6-3).
	RecordViews bool `json:"record_views"`
	// FocusUntil is when the focus-time event the person is in ends; nil when
	// they are in none. Computed, never written.
	FocusUntil *time.Time `json:"focus_until,omitempty"`
	// AwayUntil is when the time off the person is in now ends (an all-day
	// day off: the midnight after its last day in its own zone), what the
	// holds read; AwayBack is the day they are back ("YYYY-MM-DD"), all a
	// teammate is ever told of it. Both empty when no time off runs, and
	// computed, never written nor sent whole (json "-").
	AwayUntil *time.Time `json:"-"`
	AwayBack  string     `json:"-"`
	// Schedule is the hours notifications may reach the person
	// (notify.schedule, a person preference); nil when they set none, and
	// the daily quiet-hours window decides. Read with the row, never written
	// through it: the person reads and sets it through their preferences.
	Schedule         *Schedule `json:"-"`
	UnsubscribeToken string    `json:"-"` // never expose to the client
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// AllColumns is every column a read returns, in Scan's order. Built on
// each call, as focus_until reads whichever calendar store is on.
func AllColumns() string {
	return `id, user_id, email_enabled, email_mentions, email_dms, email_task_assigned,
		email_task_status, email_comments, email_calls, email_calendar_invites,
		email_calendar_changes, email_calendar_answers, email_calendar_recaps, email_channel_invites,
		email_only_when_offline, email_digest_frequency, quiet_hours_enabled,
		quiet_hours_start, quiet_hours_end, quiet_hours_tz, unsubscribe_token,
		created_at, updated_at, notifications_paused_until, read_receipts, record_views, ` +
		calendarHoldColumns(FocusStoreNow(), "users_notification_preferences.user_id") + `, ` + scheduleColumn
}

// scheduleColumn is the person's notify.schedule (a person preference), or
// NULL: read with the row, so every reader of quiet hours sees the schedule
// the push gate holds by.
const scheduleColumn = `(SELECT s.value FROM person_preferences s
		WHERE s.user_id = users_notification_preferences.user_id AND s.key = '` + ScheduleKey + `') AS notify_schedule`

// FocusStore is where focus time is read from: the calendar's one store's
// events table once its events are there (helpers.CalendarReadsFromStore),
// calendar_events before. Focus time is a kind of event in the one store,
// timed, never whole days (business/Calendar). A query asks once
// (FocusStoreNow) and builds every part from that one answer. Asked part by
// part, a query built at the moment the move was recorded could name
// calendar_events with the one store's columns, and fail.
type FocusStore struct{ moved bool }

// FocusStoreNow is where focus time is read from now.
func FocusStoreNow() FocusStore { return FocusStore{moved: helpers.CalendarReadsFromStore()} }

// HoldKind is a kind of calendar event that holds its person's notifications
// while it runs: focus time and time off (business/Calendar's kinds).
type HoldKind string

const (
	HoldFocus HoldKind = "focus"
	HoldAway  HoldKind = "out_of_office"
)

// HoldArms is RunningKinds' rule in its two shapes, each a whole WHERE over
// Events(alias) on its own: Timed, the timed events; Days, the whole-day ones
// ("" when the kinds asked hold none). A reader asks each on its own (an
// EXISTS each, or a UNION ALL), never one OR of the two, so each keeps its
// index range: an OR left the index only the person's id, and every event they
// ever made was read.
type HoldArms struct{ Timed, Days string }

// RunningKinds is the one rule for a holding event running now: a calendar
// event of the person's own (alias, a row of Events; userCol, their id) of one
// of kinds, not deleted nor cancelled, that has started and not ended. Its
// span is business/Calendar spanOf's: a timed event's instants; an all-day
// one's dates, the day it is in its own zone between them (the midnights of
// its dates there), a zone Postgres doesn't know read as UTC (zone_or_utc,
// migration 624), as spanOf reads one Go can't load, so one bad row never
// fails the lookup for everyone. Both are read by their end, where the rule is
// selective (events_hold_end_idx, migration 623): a timed one ending after
// now, a whole-day one ending after yesterday in UTC (today anywhere is within
// a day of UTC's), so past events are never read and only days off near now
// ask their zone. Focus time is never whole days; time off is either. The
// push gate (Holding), the row's focus_until and away (calendarHoldColumns:
// email's hold reads it, QuietUntil) and the status a teammate is shown
// (business/Notification HeldFor) all read it, so none can hold while another
// doesn't. Before the move, calendar_events marks focus time only (time off
// lived in the graph): no time off is known there, and nothing is held for it.
func (s FocusStore) RunningKinds(alias, userCol string, kinds ...HoldKind) HoldArms {
	// Not in the trash, in either store.
	live := alias + `.deleted_at IS NULL`
	if !s.moved {
		if !slices.Contains(kinds, HoldFocus) {
			return HoldArms{Timed: `false`}
		}
		return HoldArms{Timed: alias + `.created_by = ` + userCol + ` AND ` + alias + `.is_focus AND ` + live + `
			  AND ` + alias + `.start_time <= NOW() AND ` + alias + `.end_time > NOW()`}
	}
	mine := func(kinds []HoldKind) string {
		names := make([]string, len(kinds))
		for i, k := range kinds {
			names[i] = `'` + string(k) + `'`
		}
		return alias + `.created_by = ` + userCol + ` AND ` + alias + `.kind IN (` + strings.Join(names, `, `) + `)
			  AND ` + live + ` AND ` + alias + `.status <> 'cancelled'`
	}
	arms := HoldArms{Timed: mine(kinds) + ` AND ` + alias + `.end_at > NOW() AND ` + alias + `.start_at <= NOW()`}
	if days := slices.DeleteFunc(slices.Clone(kinds), func(k HoldKind) bool { return k == HoldFocus }); len(days) > 0 {
		utcToday := `(NOW() AT TIME ZONE 'UTC')::date`
		arms.Days = mine(days) + ` AND ` + alias + `.end_at IS NULL
			  AND ` + alias + `.end_date > ` + utcToday + ` - 1 AND ` + alias + `.start_date <= ` + utcToday + ` + 1
			  AND daterange(` + alias + `.start_date, ` + alias + `.end_date) @> (NOW() AT TIME ZONE zone_or_utc(` + alias + `.tz))::date`
	}
	return arms
}

// Running is RunningKinds for focus time alone, never whole days: what ending
// focus time ends (RunningFocusEvents) and focus_until.
func (s FocusStore) Running(alias, userCol string) string {
	return s.RunningKinds(alias, userCol, HoldFocus).Timed
}

// Holding is whether the person userCol names is held by their calendar now:
// RunningKinds for every kind that holds, an EXISTS per arm. What the push
// gate holds by.
func (s FocusStore) Holding(userCol string) string {
	arms := s.RunningKinds("fe", userCol, HoldFocus, HoldAway)
	held := `EXISTS (SELECT 1 FROM ` + s.Events("fe") + ` WHERE ` + arms.Timed + `)`
	if arms.Days != "" {
		held += ` OR EXISTS (SELECT 1 FROM ` + s.Events("fe") + ` WHERE ` + arms.Days + `)`
	}
	return `(` + held + `)`
}

// Events is the table Running reads, named alias.
func (s FocusStore) Events(alias string) string {
	if s.moved {
		return "events " + alias
	}
	return "calendar_events " + alias
}

// end is the end of an Events row named alias.
func (s FocusStore) end(alias string) string {
	if s.moved {
		return alias + ".end_at"
	}
	return alias + ".end_time"
}

// calendarHoldColumns are, for the person userCol names, focus_until (when the
// focus-time event they are in now ends; NULL when none runs) and away, the
// time off they are in now as one jsonb read by one subquery (awayScan):
// "until", when it ends (null when none runs), and "back", the day they are
// back (an all-day day off's end date, a timed one's end in its own zone; ""
// when none runs). Read with the row so every reader of a pause sees both
// too. Before the move no time off is known (RunningKinds).
func calendarHoldColumns(s FocusStore, userCol string) string {
	focus := `(SELECT max(` + s.end("fe") + `) FROM ` + s.Events("fe") + `
		WHERE ` + s.Running("fe", userCol) + `) AS focus_until`
	if !s.moved {
		return focus + `, NULL::jsonb AS away`
	}
	away := s.RunningKinds("fa", userCol, HoldAway)
	return focus + `,
		(SELECT jsonb_build_object(
			'until', to_char(max(a.until) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
			'back', COALESCE(max(a.back)::text, ''))
		 FROM (SELECT fa.end_at AS until, (fa.end_at AT TIME ZONE zone_or_utc(COALESCE(NULLIF(fa.end_tz, ''), fa.tz)))::date AS back
		       FROM ` + s.Events("fa") + ` WHERE ` + away.Timed + `
		       UNION ALL
		       SELECT fa.end_date::timestamp AT TIME ZONE zone_or_utc(fa.tz), fa.end_date
		       FROM ` + s.Events("fa") + ` WHERE ` + away.Days + `) a) AS away`
}

// awayScan reads calendarHoldColumns' away into the two fields it fills: when
// the time off ends and the day back, nil and "" when none runs (or before
// the move, a NULL).
type awayScan struct {
	until **time.Time
	back  *string
}

func (a awayScan) Scan(src any) error {
	*a.until, *a.back = nil, ""
	var raw []byte
	switch v := src.(type) {
	case nil:
		return nil
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return errors.New("away: not jsonb")
	}
	var away struct {
		Until *time.Time `json:"until"`
		Back  string     `json:"back"`
	}
	if err := json.Unmarshal(raw, &away); err != nil {
		return err
	}
	*a.until, *a.back = away.Until, away.Back
	return nil
}

// CalendarHold is what a person's calendar holds now, for someone who may
// have no preferences row: the push gate holds their focus time and time off
// all the same.
type CalendarHold struct {
	FocusUntil, AwayUntil *time.Time
	AwayBack              string
}

// CalendarHoldOf is userID's calendar hold now (calendarHoldColumns), in one read.
func CalendarHoldOf(ctx context.Context, userID uuid.UUID) (CalendarHold, error) {
	ctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	var h CalendarHold
	err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx,
		`SELECT `+calendarHoldColumns(FocusStoreNow(), "$1::uuid"), userID).Scan(&h.FocusUntil, awayScan{&h.AwayUntil, &h.AwayBack})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/UserNotificationPreference/CalendarHoldOf err: %+v", err)
		return CalendarHold{}, err
	}
	return h, nil
}

// RunningFocusEvents are the ids of the focus-time events userID is in now,
// by the same rule as focus_until (Running): what ending focus time ends
// (business/Calendar EndFocus), so nothing is left holding them after it.
func RunningFocusEvents(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	f := FocusStoreNow()
	ids, err := pgexec.Query(ctx, `SELECT fe.id FROM `+f.Events("fe")+` WHERE `+f.Running("fe", "$1")+` ORDER BY `+f.end("fe"),
		func(r pgexec.Row) (id uuid.UUID, err error) { return id, r.Scan(&id) }, userID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/UserNotificationPreference/RunningFocusEvents err: %+v", err)
	}
	return ids, err
}

// Scan reads one row of AllColumns. Every reader uses it: a second,
// hand-copied scanner once fell out of step with the column list (21 targets
// for 20 columns), and every batched email lookup failed.
func Scan(row pgexec.Row) (*UserNotificationPreference, error) {
	var p UserNotificationPreference
	var schedule []byte
	err := row.Scan(
		&p.ID, &p.UserID, &p.EmailEnabled, &p.EmailMentions, &p.EmailDMs,
		&p.EmailTaskAssigned, &p.EmailTaskStatus, &p.EmailComments, &p.EmailCalls,
		&p.EmailCalendarInvites, &p.EmailCalendarChanges, &p.EmailCalendarAnswers, &p.EmailCalendarRecaps,
		&p.EmailChannelInvites, &p.EmailOnlyWhenOffline, &p.EmailDigestFrequency,
		&p.QuietHoursEnabled, &p.QuietHoursStart, &p.QuietHoursEnd, &p.QuietHoursTZ,
		&p.UnsubscribeToken, &p.CreatedAt, &p.UpdatedAt, &p.NotificationsPausedUntil,
		&p.ReadReceipts, &p.RecordViews, &p.FocusUntil, awayScan{&p.AwayUntil, &p.AwayBack}, &schedule,
	)
	if err != nil {
		return nil, err
	}
	p.Schedule = parseSchedule(schedule)
	return &p, nil
}

// FromRow reads a stored row as Postgres writes it as JSON (to_jsonb), keyed
// by column: a stored column's json name is the column's
// (TestEveryStoredColumnIsItsJSONName). The computed focus_until and
// notify_schedule, and the unsubscribe token, are never in it. Nil for none
// (no row: the defaults).
func FromRow(row []byte) (*UserNotificationPreference, error) {
	if len(row) == 0 {
		return nil, nil
	}
	var p UserNotificationPreference
	if err := json.Unmarshal(row, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// GetByUserID returns the preference row for the given user, or sql.ErrNoRows
// if none exists. Callers should treat a missing row as "use defaults".
func GetByUserID(userID uuid.UUID) (*UserNotificationPreference, error) {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()

	query := `SELECT ` + AllColumns() + ` FROM users_notification_preferences WHERE user_id = $1`
	row := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, query, userID)
	pref, err := Scan(row)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			helpers.LogErrorWithContext(ctx,
				"models/UserNotificationPreference/GetByUserID failed err: %+v", err)
		}
		return nil, err
	}
	return pref, nil
}

// GetByUnsubscribeToken returns the preference row for a one-click
// unsubscribe, or nil, nil when no row has the token.
func GetByUnsubscribeToken(token string) (*UserNotificationPreference, error) {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()

	query := `SELECT ` + AllColumns() + ` FROM users_notification_preferences WHERE unsubscribe_token = $1`
	row := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, query, token)
	pref, err := Scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UserNotificationPreference/GetByUnsubscribeToken failed err: %+v", err)
		return nil, err
	}
	return pref, nil
}

// UpdatePreferenceInput is the partial-update payload accepted by the user
// settings endpoint. Pointers let callers omit fields they don't want changed.
type UpdatePreferenceInput struct {
	EmailEnabled         *bool   `json:"email_enabled,omitempty"`
	EmailMentions        *bool   `json:"email_mentions,omitempty"`
	EmailDMs             *bool   `json:"email_dms,omitempty"`
	EmailTaskAssigned    *bool   `json:"email_task_assigned,omitempty"`
	EmailTaskStatus      *bool   `json:"email_task_status,omitempty"`
	EmailComments        *bool   `json:"email_comments,omitempty"`
	EmailCalls           *bool   `json:"email_calls,omitempty"`
	EmailCalendarInvites *bool   `json:"email_calendar_invites,omitempty"`
	EmailCalendarChanges *bool   `json:"email_calendar_changes,omitempty"`
	EmailCalendarAnswers *bool   `json:"email_calendar_answers,omitempty"`
	EmailCalendarRecaps  *bool   `json:"email_calendar_recaps,omitempty"`
	EmailChannelInvites  *bool   `json:"email_channel_invites,omitempty"`
	EmailOnlyWhenOffline *bool   `json:"email_only_when_offline,omitempty"`
	EmailDigestFrequency *string `json:"email_digest_frequency,omitempty"`
	QuietHoursEnabled    *bool   `json:"quiet_hours_enabled,omitempty"`
	QuietHoursStart      *string `json:"quiet_hours_start,omitempty"`
	QuietHoursEnd        *string `json:"quiet_hours_end,omitempty"`
	QuietHoursTZ         *string `json:"quiet_hours_tz,omitempty"`
	ReadReceipts         *bool   `json:"read_receipts,omitempty"`
	RecordViews          *bool   `json:"record_views,omitempty"`
}

// Update writes the supplied changes to the database. The row must already
// exist (domain LoadOrCreate makes it).
func Update(userID uuid.UUID, in UpdatePreferenceInput) error {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()

	// Build a dynamic SET clause. Using positional args + a builder keeps us
	// safe from SQL injection (no string interpolation of user content).
	var sets []string
	var args []any
	idx := 1
	add := func(col string, v any) {
		sets = append(sets, col+" = $"+strconv.Itoa(idx))
		args = append(args, v)
		idx++
	}
	if in.EmailEnabled != nil {
		add("email_enabled", *in.EmailEnabled)
	}
	if in.EmailMentions != nil {
		add("email_mentions", *in.EmailMentions)
	}
	if in.EmailDMs != nil {
		add("email_dms", *in.EmailDMs)
	}
	if in.EmailTaskAssigned != nil {
		add("email_task_assigned", *in.EmailTaskAssigned)
	}
	if in.EmailTaskStatus != nil {
		add("email_task_status", *in.EmailTaskStatus)
	}
	if in.EmailComments != nil {
		add("email_comments", *in.EmailComments)
	}
	if in.EmailCalls != nil {
		add("email_calls", *in.EmailCalls)
	}
	if in.EmailCalendarInvites != nil {
		add("email_calendar_invites", *in.EmailCalendarInvites)
	}
	if in.EmailCalendarChanges != nil {
		add("email_calendar_changes", *in.EmailCalendarChanges)
	}
	if in.EmailCalendarAnswers != nil {
		add("email_calendar_answers", *in.EmailCalendarAnswers)
	}
	if in.EmailCalendarRecaps != nil {
		add("email_calendar_recaps", *in.EmailCalendarRecaps)
	}
	if in.EmailChannelInvites != nil {
		add("email_channel_invites", *in.EmailChannelInvites)
	}
	if in.EmailOnlyWhenOffline != nil {
		add("email_only_when_offline", *in.EmailOnlyWhenOffline)
	}
	if in.EmailDigestFrequency != nil {
		add("email_digest_frequency", *in.EmailDigestFrequency)
	}
	if in.QuietHoursEnabled != nil {
		add("quiet_hours_enabled", *in.QuietHoursEnabled)
	}
	if in.QuietHoursStart != nil {
		add("quiet_hours_start", *in.QuietHoursStart)
	}
	if in.QuietHoursEnd != nil {
		add("quiet_hours_end", *in.QuietHoursEnd)
	}
	if in.QuietHoursTZ != nil {
		add("quiet_hours_tz", *in.QuietHoursTZ)
	}
	if in.ReadReceipts != nil {
		add("read_receipts", *in.ReadReceipts)
	}
	if in.RecordViews != nil {
		add("record_views", *in.RecordViews)
	}
	if len(sets) == 0 {
		return nil
	}

	sets = append(sets, "updated_at = NOW()")
	args = append(args, userID)
	query := "UPDATE users_notification_preferences SET " +
		strings.Join(sets, ", ") +
		" WHERE user_id = $" + strconv.Itoa(idx)

	_, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, query, args...)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UserNotificationPreference/Update failed err: %+v", err)
		return err
	}
	return nil
}

// SetEmailEnabledByToken flips email_enabled. Used by the public unsubscribe link.
func SetEmailEnabledByToken(token string, enabled bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()

	query := `UPDATE users_notification_preferences
	          SET email_enabled = $1, updated_at = NOW()
	          WHERE unsubscribe_token = $2`
	_, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, query, enabled, token)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UserNotificationPreference/SetEmailEnabledByToken failed err: %+v", err)
		return err
	}
	return nil
}

// GetByUserIDs is the batched twin of GetByUserID. Returns a map keyed
// by user_id; missing keys signal "no row exists, use defaults".
//
// Used by the notification dispatcher fan-out so a single channel
// mention doesn't spawn N PG round-trips against the prefs table.
func GetByUserIDs(userIDs []uuid.UUID) (map[uuid.UUID]*UserNotificationPreference, error) {
	if len(userIDs) == 0 {
		return map[uuid.UUID]*UserNotificationPreference{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()

	// Convert to []string for ANY-array. Postgres will cast back to UUID.
	ids := make([]string, len(userIDs))
	for i, id := range userIDs {
		ids[i] = id.String()
	}

	rows, err := postgresInit.DBConn.SqlDB.QueryContext(ctx,
		`SELECT `+AllColumns()+` FROM users_notification_preferences WHERE user_id = ANY($1::uuid[])`,
		"{"+strings.Join(ids, ",")+"}")
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"models/UserNotificationPreference/GetByUserIDs err: %+v", err)
		return nil, err
	}
	defer rows.Close()

	out := make(map[uuid.UUID]*UserNotificationPreference, len(userIDs))
	for rows.Next() {
		p, err := Scan(rows)
		if err != nil {
			return nil, err
		}
		out[p.UserID] = p
	}
	return out, rows.Err()
}

// SetPausedUntil pauses a person's notifications until a time, or resumes them
// (nil). The row must exist (domain LoadOrCreate makes it).
func SetPausedUntil(userID uuid.UUID, until *time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()
	_, err := postgresInit.DBConn.SqlDB.ExecContext(ctx,
		`UPDATE users_notification_preferences SET notifications_paused_until = $2, updated_at = NOW() WHERE user_id = $1`, userID, until)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/UserNotificationPreference/SetPausedUntil err: %+v", err)
	}
	return err
}

// KnownTimeZone says whether Postgres can read the zone name. Go's zone list
// and Postgres's can differ, and the push gate converts times in SQL, where a
// name Postgres can't read would fail every lookup that touches the row.
func KnownTimeZone(name string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
	defer cancel()
	var ok bool
	err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_timezone_names WHERE name = $1)`, name).Scan(&ok)
	return ok, err
}

// QuietUntil is when notifications may reach the person again: the later of a
// pause they set and the focus time and time off they are in. Nil when none
// applies.
func (p *UserNotificationPreference) QuietUntil(now time.Time) *time.Time {
	var out *time.Time
	for _, t := range []*time.Time{p.NotificationsPausedUntil, p.FocusUntil, p.AwayUntil} {
		if t != nil && t.After(now) && (out == nil || t.After(*out)) {
			out = t
		}
	}
	return out
}
