package models

// Postgres access for the calendar's one store (migrations/345_calendar_store):
// calendars, events and event_attendees. business/Calendar owns the rules;
// this package only reads and writes rows, and makes no ids.
//
// Dates (an all-day event's start_date and end_date) travel as "YYYY-MM-DD"
// text both ways, so a date never becomes an instant in Go, where a zone could
// move it a day. Instants are UTC. The timestamptz arrays (exdates, rdates)
// are written as Postgres array text and read back as JSON.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	calendarV2Domain "github.com/akashc777/OneCamp/domain/CalendarV2"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// DB is what a read or a write runs on: the pool, or a transaction.
type DB interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Pool is the server's pool.
func Pool() DB { return postgresInit.DBConn.SqlDB }

// Errors a write answers with.
var (
	// ErrNotFound is no event with that id (a write never touches the trash
	// unless it is moving an event in or out of it).
	ErrNotFound = errors.New("calendar: no such event")
	// ErrStale is a write that named a sequence the event has moved past.
	ErrStale = errors.New("calendar: the event has changed since")
)

// Event is one events row: a single event, a series or an override.
type Event struct {
	ID          uuid.UUID
	CalendarID  uuid.UUID
	Kind        string
	Title       string
	Notes       string
	NotesFormat string
	Location    string
	CallRoom    string
	// A timed event has StartAt and EndAt; an all-day one StartDate and
	// EndDate ("YYYY-MM-DD", the end the day after its last).
	StartAt   *time.Time
	EndAt     *time.Time
	StartDate string
	EndDate   string
	TZ        string
	EndTZ     string
	// Repeating: a series has RRule; an override has SeriesID and
	// RecurrenceID.
	RRule        string
	UntilAt      *time.Time
	SeriesID     *uuid.UUID
	RecurrenceID *time.Time
	Exdates      []time.Time
	Rdates       []time.Time
	Changed      []string

	Transparency       string
	Visibility         string
	Hue                string
	Status             string
	GuestsCanModify    bool
	GuestsCanInvite    bool
	GuestsCanSeeGuests bool
	// EmailOnAnswers is the organiser's "Email me when guests answer".
	EmailOnAnswers bool
	// RecapToGuests is the organiser's "Send the recap to guests": its call's
	// recap is emailed to its guests by email (594). Changed by
	// SetRecapToGuests alone: Update never touches it, and an insert writes
	// it as the row has it, so the new series "this and following" makes
	// keeps it, and a new event's is off.
	RecapToGuests bool
	// TaskUUID is a task block's task: kind task_block alone names one
	// (486_calendar_task_blocks).
	TaskUUID *uuid.UUID

	CreatedBy uuid.UUID
	Sequence  int
	// TimesSetAt is when the event's time (start, end, all-day dates or zone)
	// was last set by a change to it (617, V-816): an answer given before it
	// is for a time the event no longer has (answerStands). Nil, as every
	// event before 617 has it, means every answer stands. Update sets it, in
	// its one statement, only when the time changes; an insert writes it as
	// the row has it.
	TimesSetAt    *time.Time
	ICalUID       string
	Source        string
	GoogleEventID string

	CreatedAt time.Time
	UpdatedAt time.Time
	DeletedAt *time.Time
	DeletedBy *uuid.UUID
	// DAVName is the name a calendar app gave the event when it made it over
	// CalDAV (its href, less .ics; 611), "" for one made anywhere else.
	DAVName string
	// SetBy is the admin who set this person's time off for them (632,
	// V-1705); nil for everything people set themselves. The person's own
	// change clears it, on every door (business/Calendar theirsAlone); the
	// audit log keeps who set it.
	SetBy *uuid.UUID
}

// AllDay is whether the event is dates rather than instants.
func (e *Event) AllDay() bool { return e.StartDate != "" }

// eventColumns is every column a read returns, in scanEvent's order.
const eventColumns = calendarV2Domain.EventColumns

type scanner interface{ Scan(dest ...any) error }

func scanEvent(s scanner) (*Event, error) {
	var (
		e                          Event
		startAt, endAt, until, rid sql.NullTime
		startDate, endDate         sql.NullString
		series, createdBy          uuid.NullUUID
		exdates, rdates            []byte
		deletedAt                  sql.NullTime
		deletedBy                  uuid.NullUUID
		task                       uuid.NullUUID
		timesSet                   sql.NullTime
		setBy                      uuid.NullUUID
	)
	err := s.Scan(&e.ID, &e.CalendarID, &e.Kind, &e.Title, &e.Notes, &e.NotesFormat, &e.Location, &e.CallRoom,
		&startAt, &endAt, &startDate, &endDate, &e.TZ, &e.EndTZ,
		&e.RRule, &until, &series, &rid,
		&exdates, &rdates, pq.Array(&e.Changed),
		&e.Transparency, &e.Visibility, &e.Hue, &e.Status, &e.GuestsCanModify, &e.GuestsCanInvite, &e.GuestsCanSeeGuests,
		&createdBy, &e.Sequence, &e.ICalUID, &e.Source, &e.GoogleEventID,
		&e.CreatedAt, &e.UpdatedAt, &deletedAt, &deletedBy, &e.EmailOnAnswers, &task, &e.RecapToGuests, &timesSet, &e.DAVName, &setBy)
	if err != nil {
		return nil, err
	}
	e.TimesSetAt = utcOrNil(timesSet)
	if setBy.Valid {
		e.SetBy = &setBy.UUID
	}
	e.StartAt, e.EndAt, e.UntilAt, e.RecurrenceID = utcOrNil(startAt), utcOrNil(endAt), utcOrNil(until), utcOrNil(rid)
	e.StartDate, e.EndDate = startDate.String, endDate.String
	if series.Valid {
		id := series.UUID
		e.SeriesID = &id
	}
	if createdBy.Valid {
		e.CreatedBy = createdBy.UUID
	}
	if e.Exdates, err = timesOf(exdates); err != nil {
		return nil, err
	}
	if e.Rdates, err = timesOf(rdates); err != nil {
		return nil, err
	}
	e.CreatedAt, e.UpdatedAt = e.CreatedAt.UTC(), e.UpdatedAt.UTC()
	e.DeletedAt = utcOrNil(deletedAt)
	if deletedBy.Valid {
		id := deletedBy.UUID
		e.DeletedBy = &id
	}
	if task.Valid {
		id := task.UUID
		e.TaskUUID = &id
	}
	if e.Changed == nil {
		e.Changed = []string{}
	}
	return &e, nil
}

func utcOrNil(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	u := t.Time.UTC()
	return &u
}

// timesOf reads a timestamptz[] sent as JSON.
func timesOf(b []byte) ([]time.Time, error) {
	var out []time.Time
	if len(b) == 0 {
		return []time.Time{}, nil
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	for i := range out {
		out[i] = out[i].UTC()
	}
	if out == nil {
		out = []time.Time{}
	}
	return out, nil
}

// timesArray writes instants as a Postgres timestamptz[] literal.
func timesArray(ts []time.Time) string {
	parts := make([]string, len(ts))
	for i, t := range ts {
		parts[i] = `"` + t.UTC().Format(time.RFC3339Nano) + `"`
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// uuidArray writes ids as a Postgres uuid[] literal: the cheap way through the
// driver for a long list (a list handed to pq.Array is formatted twice).
func uuidArray(ids []uuid.UUID) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = id.String()
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func nullDate(d string) sql.NullString { return sql.NullString{String: d, Valid: d != ""} }

func nullUUID(id *uuid.UUID) uuid.NullUUID {
	if id == nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: *id, Valid: true}
}

func nullText(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

// insertColumns are the columns an insert writes, in insertArgs' order.
const insertColumns = `id, calendar_id, kind, title, notes, notes_format, location, call_room,
	start_at, end_at, start_date, end_date, tz, end_tz,
	rrule, until_at, series_id, recurrence_id, exdates, rdates, changed,
	transparency, visibility, hue, status, guests_can_modify, guests_can_invite, guests_can_see_guests,
	created_by, sequence, ical_uid, source, google_event_id, created_at, updated_at, deleted_at, deleted_by,
	email_on_answers, task_uuid, recap_to_guests, times_set_at, dav_name, set_by`

// insertColumnCount is how many values one row of insertColumns takes.
const insertColumnCount = 43

// insertPlaceholders is one row's placeholders from $first, with the casts
// the text-sent values need.
func insertPlaceholders(first int) string {
	var b strings.Builder
	b.WriteByte('(')
	for i := 0; i < insertColumnCount; i++ {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("$")
		b.WriteString(strconv.Itoa(first + i))
		switch i {
		case 10, 11:
			b.WriteString("::date")
		case 18, 19:
			b.WriteString("::timestamptz[]")
		}
	}
	b.WriteByte(')')
	return b.String()
}

func insertArgs(e *Event) []any {
	return []any{e.ID, e.CalendarID, e.Kind, e.Title, e.Notes, e.NotesFormat, e.Location, e.CallRoom,
		e.StartAt, e.EndAt, nullDate(e.StartDate), nullDate(e.EndDate), e.TZ, e.EndTZ,
		e.RRule, e.UntilAt, nullUUID(e.SeriesID), e.RecurrenceID, timesArray(e.Exdates), timesArray(e.Rdates), pq.Array(helpers.NonNil(e.Changed)),
		e.Transparency, e.Visibility, e.Hue, e.Status, e.GuestsCanModify, e.GuestsCanInvite, e.GuestsCanSeeGuests,
		e.CreatedBy, e.Sequence, e.ICalUID, e.Source, nullText(e.GoogleEventID), e.CreatedAt, e.UpdatedAt, e.DeletedAt, nullUUID(e.DeletedBy),
		e.EmailOnAnswers, nullUUID(e.TaskUUID), e.RecapToGuests, e.TimesSetAt, nullText(e.DAVName), nullUUID(e.SetBy)}
}

// Insert writes a new event.
func Insert(ctx context.Context, db DB, e *Event) error {
	_, err := db.ExecContext(ctx, `INSERT INTO events (`+insertColumns+`) VALUES `+insertPlaceholders(1), insertArgs(e)...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.Insert err: %+v", err)
	}
	return err
}

// InsertIfAbsent writes the events not stored yet, in one statement, and
// answers the ids it wrote: an id already there keeps its row.
func InsertIfAbsent(ctx context.Context, db DB, events []*Event) (map[uuid.UUID]bool, error) {
	wrote := map[uuid.UUID]bool{}
	if len(events) == 0 {
		return wrote, nil
	}
	var values []string
	args := make([]any, 0, len(events)*insertColumnCount)
	for i, e := range events {
		values = append(values, insertPlaceholders(i*insertColumnCount+1))
		args = append(args, insertArgs(e)...)
	}
	rows, err := db.QueryContext(ctx, `INSERT INTO events (`+insertColumns+`) VALUES `+strings.Join(values, ", ")+`
		ON CONFLICT (id) DO NOTHING RETURNING id`, args...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.InsertIfAbsent err: %+v", err)
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		wrote[id] = true
	}
	return wrote, rows.Err()
}

// SetRecapToGuests turns an event's "Send the recap to guests" on or off,
// and says whether that changed it (false too for no such live event). It
// moves neither the event's sequence nor its update time: no form open on
// the event goes stale, and no guest's calendar changes.
func SetRecapToGuests(ctx context.Context, id uuid.UUID, on bool) (bool, error) {
	n, err := pgexec.Exec(ctx, `UPDATE events SET recap_to_guests = $2
		WHERE id = $1 AND deleted_at IS NULL AND recap_to_guests <> $2`, id, on)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.SetRecapToGuests err: %+v", err)
		return false, err
	}
	return n > 0, nil
}

// Update writes every changeable field of e, its series, the instance it
// replaces among them and its iCalendar uid (an override moved to a series'
// new part, or to an instance's new start, or made an event of its own), and
// adds one to its sequence, when it is still at
// expect (any sequence when expect is nil). It answers the new sequence,
// ErrStale when the event has moved on, and ErrNotFound when there is no such
// event. A write never touches the trash state.
// It sets e.TimesSetAt to the row's times_set_at as the write left it: now
// (e.UpdatedAt) when moved, the caller's verdict that the time changed,
// else as it was (UpdateEvent).
func Update(ctx context.Context, db DB, e *Event, expect *int, moved bool) (int, error) {
	var seq int
	var timesSet sql.NullTime
	err := db.QueryRowContext(ctx, calendarV2Domain.UpdateEvent,
		e.ID, e.Kind, e.Title, e.Notes, e.NotesFormat, e.Location, e.CallRoom,
		e.StartAt, e.EndAt, nullDate(e.StartDate), nullDate(e.EndDate), e.TZ, e.EndTZ,
		e.RRule, e.UntilAt, timesArray(e.Exdates), timesArray(e.Rdates), pq.Array(helpers.NonNil(e.Changed)),
		e.Transparency, e.Visibility, e.Hue, e.Status,
		e.GuestsCanModify, e.GuestsCanInvite, e.GuestsCanSeeGuests,
		nullText(e.GoogleEventID), e.UpdatedAt, expect, nullUUID(e.SeriesID), e.RecurrenceID, e.ICalUID, e.EmailOnAnswers, nullUUID(e.TaskUUID), moved, nullUUID(e.SetBy)).Scan(&seq, &timesSet)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missingOrStale(ctx, db, e.ID)
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.Update err: %+v", err)
		return 0, err
	}
	e.TimesSetAt = utcOrNil(timesSet)
	return seq, nil
}

// LockSeries holds a series' row for the rest of the transaction, and answers
// its sequence and how many overrides it has, trashed ones too; ErrNotFound
// when there is no such row. A change to a series is written only while both
// are as it read them, so a change to one instance meanwhile is never lost.
func LockSeries(ctx context.Context, db DB, id uuid.UUID) (int, int, error) {
	var seq, overrides int
	err := db.QueryRowContext(ctx, `SELECT sequence FROM events WHERE id = $1 FOR UPDATE`, id).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, ErrNotFound
	}
	if err != nil {
		return 0, 0, err
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE series_id = $1`, id).Scan(&overrides); err != nil {
		return 0, 0, err
	}
	return seq, overrides, nil
}

// RemoveFoldedOverrides removes overrides whose changes a write has moved onto
// their series' own row (a series that stops repeating is its first
// instance): only overrides, never a single event or a series.
func RemoveFoldedOverrides(ctx context.Context, db DB, ids []uuid.UUID) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := db.ExecContext(ctx, `DELETE FROM events WHERE id = ANY($1::uuid[]) AND series_id IS NOT NULL`, uuidArray(ids))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.RemoveFoldedOverrides err: %+v", err)
	}
	return err
}

// missingOrStale says why a write that named an event touched no row.
func missingOrStale(ctx context.Context, db DB, id uuid.UUID) error {
	var there bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE id = $1)`, id).Scan(&there); err != nil {
		return err
	}
	if there {
		return ErrStale
	}
	return ErrNotFound
}

// SetDeleted moves an event into the trash (at, by) or back out of it (nil,
// nil), adding one to its sequence, when it is still at expect; a series'
// instances go with it (calendarV2Domain.SetDeleted).
func SetDeleted(ctx context.Context, db DB, id uuid.UUID, at *time.Time, by *uuid.UUID, now time.Time, expect *int) (int, error) {
	var seq int
	err := db.QueryRowContext(ctx, calendarV2Domain.SetDeleted, id, at, nullUUID(by), now, expect).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missingOrStale(ctx, db, id)
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.SetDeleted err: %+v", err)
		return 0, err
	}
	return seq, nil
}

// Touch adds one to an event's sequence and stamps it: a change kept in
// another table (its guest list).
func Touch(ctx context.Context, db DB, id uuid.UUID, now time.Time) (int, error) {
	var seq int
	err := db.QueryRowContext(ctx, `UPDATE events SET updated_at = $2, sequence = sequence + 1 WHERE id = $1 RETURNING sequence`, id, now).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return seq, err
}

// SetCallRoom gives a live event the call held in room ("" takes it off) while
// its call is still was, and its series' instances changed on their own the
// same (calendar B11): two people adding a call at once make one, as the second
// finds the first's. The event gets a new sequence: its call is part of what
// an invitation says. It answers whether the event took it. Both writes are
// one transaction (joining the caller's when it has one).
func SetCallRoom(ctx context.Context, id uuid.UUID, room, was string, now time.Time) (bool, error) {
	took := false
	err := pgexec.InTx(ctx, func(ctx context.Context) error {
		n, err := pgexec.Exec(ctx, `UPDATE events SET call_room = $2, updated_at = $4, sequence = sequence + 1
			WHERE id = $1 AND call_room = $3 AND deleted_at IS NULL`, id, room, was, now)
		if err != nil || n == 0 {
			return err
		}
		if _, err = pgexec.Exec(ctx, `UPDATE events SET call_room = $2 WHERE series_id = $1`, id, room); err != nil {
			return err
		}
		took = true
		return nil
	})
	return took, err
}

// SetGoogleID records the event's copy in Google Calendar ("" forgets it),
// and nothing else: the copy's id says nothing about the event's own fields.
func SetGoogleID(ctx context.Context, db DB, id uuid.UUID, googleID string) error {
	_, err := db.ExecContext(ctx, `UPDATE events SET google_event_id = $2 WHERE id = $1`, id, nullText(googleID))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.SetGoogleID err: %+v", err)
	}
	return err
}

// ForgetGoogleCopy forgets the event's copy in Google Calendar while it is
// still googleID, and nothing else.
func ForgetGoogleCopy(ctx context.Context, id uuid.UUID, googleID string) error {
	_, err := pgexec.Exec(ctx, calendarV2Domain.ForgetGoogleCopy, id, googleID)
	return err
}

// Get is one event, in the trash or not; nil when there is none.
func Get(ctx context.Context, db DB, id uuid.UUID) (*Event, error) {
	e, err := scanEvent(db.QueryRowContext(ctx, `SELECT `+eventColumns+` FROM events e WHERE e.id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.Get err: %+v", err)
		return nil, err
	}
	return e, nil
}

// GetMany is the events with these ids that exist, in the trash or not.
func GetMany(ctx context.Context, db DB, ids []uuid.UUID) ([]*Event, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e WHERE e.id = ANY($1::uuid[])`, uuidArray(ids))
}

// EventsWithTheirSeries is the events ids that exist, in the trash or not,
// the series of each of them that is an override, and the overrides, live or
// not, of the instances of series at rids (zipped): one read, for the
// calendar's change rule over a page of events
// (calendarV2Domain.EventsWithTheirSeries).
func EventsWithTheirSeries(ctx context.Context, db DB, ids, series []uuid.UUID, rids []time.Time) ([]*Event, error) {
	if len(ids) == 0 || len(series) != len(rids) {
		return nil, nil
	}
	return queryEvents(ctx, db, calendarV2Domain.EventsWithTheirSeries, uuidArray(ids), uuidArray(series), timesArray(rids))
}

// HoldingRoom is the live events, series and single ones (never an instance
// changed on its own, which holds its series' call), that hold the call in
// room: a series and a part of it split off by "this and following" share
// one (gcal-15 head B: who may stay in it). events_call_room_idx (migration
// 587) finds them, for the call_room <> ” this query says.
func HoldingRoom(ctx context.Context, db DB, room string) ([]*Event, error) {
	if room == "" {
		return nil, nil
	}
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e
		WHERE e.call_room = $1 AND e.call_room <> '' AND e.deleted_at IS NULL AND e.series_id IS NULL LIMIT 100`, room)
}

// ByICalUIDs is the events, series and single ones (never an instance changed
// on its own), named by these iCalendar UIDs, in the trash or not.
func ByICalUIDs(ctx context.Context, db DB, uids []string) ([]*Event, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e WHERE e.series_id IS NULL AND e.ical_uid = ANY($1::text[])`, pq.Array(uids))
}

// DAVNamed is the live events on calendar that a CalDAV app names: by the
// name it gave them, by their id (a name that is a UUID) when they have no
// name, or by one of uids. One read.
func DAVNamed(ctx context.Context, db DB, calendar uuid.UUID, names, uids []string) ([]*Event, error) {
	ids := []uuid.UUID{}
	for _, n := range names {
		if id, err := uuid.Parse(n); err == nil {
			ids = append(ids, id)
		}
	}
	return queryEvents(ctx, db, calendarV2Domain.DAVNamed, calendar, pq.Array(helpers.NonNil(names)), uuidArray(ids), pq.Array(helpers.NonNil(uids)))
}

func queryEvents(ctx context.Context, db DB, q string, args ...any) ([]*Event, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2 query err: %+v", err)
		return nil, err
	}
	defer rows.Close()
	var out []*Event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Window is a stretch of time a read is about: instants for timed events,
// and the dates that could fall in it anywhere for all-day ones.
type Window struct {
	From, To         time.Time
	FromDate, ToDate string // "YYYY-MM-DD": the first date that could touch From, the date after the last that could touch To
}

// RangeOf is what person is on (as organiser or guest) that could touch w,
// not in the trash: single events overlapping it, and series that reach it
// or have an instance moved by hand into it (their instances are worked out
// by the caller). At most limit rows, by start.
func RangeOf(ctx context.Context, db DB, person uuid.UUID, w Window, limit int) ([]*Event, error) {
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e
		WHERE e.deleted_at IS NULL AND e.series_id IS NULL
		  AND (e.created_by = $1 OR EXISTS (SELECT 1 FROM event_attendees a WHERE a.event_id = e.id AND a.user_id = $1))
		  AND (`+overlaps+` OR `+movedInto+`)
		ORDER BY COALESCE(e.start_at, (e.start_date::timestamp AT TIME ZONE 'UTC')), e.id
		LIMIT $6`, person, w.From, w.To, w.FromDate, w.ToDate, limit)
}

// RangeOnCalendars is what is on these calendars that could touch w, not in
// the trash, as RangeOf reads a person's: single events overlapping it, and
// series that reach it or have an instance moved into it. At most limit
// rows, by start.
func RangeOnCalendars(ctx context.Context, db DB, calendars []uuid.UUID, w Window, limit int) ([]*Event, error) {
	if len(calendars) == 0 {
		return nil, nil
	}
	return queryEvents(ctx, db, calendarV2Domain.RangeOnCalendars, uuidArray(calendars), w.From, w.To, w.FromDate, w.ToDate, limit)
}

// RangeOnEachCalendar is RangeOnCalendars with its cap on each calendar:
// at most limit rows on each, by start, in one read.
func RangeOnEachCalendar(ctx context.Context, db DB, calendars []uuid.UUID, w Window, limit int) ([]*Event, error) {
	if len(calendars) == 0 {
		return nil, nil
	}
	return queryEvents(ctx, db, calendarV2Domain.RangeOnEachCalendar, uuidArray(calendars), w.From, w.To, w.FromDate, w.ToDate, limit)
}

// movedInto and overlaps are the range reads' window tests (their text is
// domain's).
const (
	movedInto = calendarV2Domain.MovedInto
	overlaps  = calendarV2Domain.Overlaps
)

// TrashCursor is where a page of the trash goes on from (calendar V-603): the
// last row the page before gave, by its deleted_at and its key, the id its
// reader knows it by: an event's own id (Event, no Recurrence), or an
// instance's, its series' id and its start. Rows deleted at once share
// deleted_at, so the key orders them. A zero Event goes on from every row
// deleted before DeletedAt, as an older client asks.
type TrashCursor struct {
	DeletedAt  time.Time
	Event      uuid.UUID
	Recurrence *time.Time
}

// trashKey is a trash row's key in SQL, (its event's id or its series',
// its start as an instance or -infinity), the order of rows deleted at once.
const trashKey = `(COALESCE(e.series_id, e.id), COALESCE(e.recurrence_id, '-infinity'::timestamptz))`

// TrashOf is person's events in the trash, newest first, then by their key,
// deleted since since and after after (nil: from the newest), at most limit.
// Older ones stay in the trash, deleted, and are listed no more. An instance
// of a series in the trash is not listed: its series stands for it.
func TrashOf(ctx context.Context, db DB, person uuid.UUID, since time.Time, after *TrashCursor, limit int) ([]*Event, error) {
	var before *time.Time
	var event uuid.NullUUID
	var recurrence *time.Time
	if after != nil {
		before, recurrence = &after.DeletedAt, after.Recurrence
		event = uuid.NullUUID{UUID: after.Event, Valid: after.Event != uuid.Nil}
	}
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e
		WHERE e.created_by = $1 AND e.deleted_at >= $4
		  AND NOT EXISTS (SELECT 1 FROM events s WHERE s.id = e.series_id AND s.deleted_at IS NOT NULL)
		  AND ($2::timestamptz IS NULL OR e.deleted_at < $2
		       OR ($5::uuid IS NOT NULL AND e.deleted_at = $2
		           AND `+trashKey+` > ($5::uuid, COALESCE($6::timestamptz, '-infinity'::timestamptz))))
		ORDER BY e.deleted_at DESC, `+trashKey+`
		LIMIT $3`, person, before, limit, since, event, recurrence)
}

// AwayOf is the out-of-office events of these people that could touch w, not
// in the trash nor cancelled: single events and series (expanded by the
// caller).
func AwayOf(ctx context.Context, db DB, people []uuid.UUID, w Window, limit int) ([]*Event, error) {
	return OwnKindOf(ctx, db, people, "out_of_office", w, limit)
}

// OwnKindOf is these people's own events of one kind (out of office, a
// working location) that could touch w, not in the trash nor cancelled:
// single events and series (expanded by the caller).
func OwnKindOf(ctx context.Context, db DB, people []uuid.UUID, kind string, w Window, limit int) ([]*Event, error) {
	if len(people) == 0 {
		return nil, nil
	}
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e
		WHERE e.created_by = ANY($1::uuid[]) AND e.kind = $7
		  AND e.deleted_at IS NULL AND e.status <> 'cancelled' AND e.series_id IS NULL
		  AND `+overlaps+`
		ORDER BY COALESCE(e.start_at, (e.start_date::timestamp AT TIME ZONE 'UTC')), e.id
		LIMIT $6`, uuidArray(people), w.From, w.To, w.FromDate, w.ToDate, limit, kind)
}

// OverridesOf is the overrides of these series that could touch w: by the
// instance they replace or by their own times, trashed ones too (a deleted
// instance is an override in the trash, and stays deleted).
func OverridesOf(ctx context.Context, db DB, series []uuid.UUID, w Window) ([]*Event, error) {
	if len(series) == 0 {
		return nil, nil
	}
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e
		WHERE e.series_id = ANY($1::uuid[])
		  AND ((e.recurrence_id >= $2::timestamptz - interval '2 days' AND e.recurrence_id <= $3::timestamptz + interval '2 days')
		       OR (e.start_at <= $3 AND e.end_at >= $2)
		       OR (e.start_date <= $5::date AND e.end_date >= $4::date))`,
		uuidArray(series), w.From, w.To, w.FromDate, w.ToDate)
}

// OverridesOfSeries is every override of one series, trashed ones too, by the
// instance each replaces: what a change to the whole series carries along.
// At most limit.
func OverridesOfSeries(ctx context.Context, db DB, series uuid.UUID, limit int) ([]*Event, error) {
	return queryEvents(ctx, db, `SELECT `+eventColumns+` FROM events e WHERE e.series_id = $1 ORDER BY e.recurrence_id LIMIT $2`, series, limit)
}

// OverrideAt is the override of one instance of a series, trashed or not;
// nil when the instance has none.
func OverrideAt(ctx context.Context, db DB, series uuid.UUID, recurrence time.Time) (*Event, error) {
	e, err := scanEvent(db.QueryRowContext(ctx, `SELECT `+eventColumns+` FROM events e WHERE e.series_id = $1 AND e.recurrence_id = $2`, series, recurrence))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return e, err
}

// SeriesIDsAfter is the next limit ids, after after, of the series and single
// events (no instance changed on its own) of no kind in skip, those read from
// an address too when subscribed, the trash's among them. The nightly passes
// read them in pages by id: the work graph's (no subscribed events) and
// search's.
func SeriesIDsAfter(ctx context.Context, db DB, after uuid.UUID, skip []string, subscribed bool, limit int) ([]uuid.UUID, error) {
	return queryIDs(ctx, db, "SeriesIDsAfter", `SELECT id FROM events
		WHERE id > $1 AND series_id IS NULL AND ($2 OR source <> 'subscribed') AND kind <> ALL($3::text[])
		ORDER BY id LIMIT $4`, after, subscribed, pq.Array(skip), limit)
}

// queryIDs runs a query that answers one uuid a row, named for the log.
func queryIDs(ctx context.Context, db DB, name, q string, args ...any) ([]uuid.UUID, error) {
	return queryRows(ctx, db, name, q, func(r *sql.Rows) (uuid.UUID, error) {
		var id uuid.UUID
		return id, r.Scan(&id)
	}, args...)
}

// queryRows runs a query and reads each row it answers with scan, named for
// the log. A failure partway is an error, never a short list.
func queryRows[T any](ctx context.Context, db DB, name, q string, scan func(*sql.Rows) (T, error), args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.%s err: %+v", name, err)
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// DeletedOnCalendarSince is what was put in the trash on calendar after
// since, at most limit rows (its text is domain's).
func DeletedOnCalendarSince(ctx context.Context, db DB, calendar uuid.UUID, since time.Time, limit int) ([]*Event, error) {
	return queryEvents(ctx, db, calendarV2Domain.DeletedOnCalendarSince, calendar, since, limit)
}
