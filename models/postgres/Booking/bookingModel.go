package models

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	bookingDomain "github.com/akashc777/OneCamp/domain/Booking"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Page is a booking page (migrations 177 and 212).
type Page struct {
	Id               uuid.UUID       `json:"id"`
	UserId           uuid.UUID       `json:"user_id"`
	Slug             string          `json:"slug"`
	Title            string          `json:"title"`
	Description      string          `json:"description"`
	DurationMinutes  int             `json:"duration_minutes"`
	Hours            json.RawMessage `json:"hours"`
	BufferMinutes    int             `json:"buffer_minutes"`
	MinNoticeMinutes int             `json:"min_notice_minutes"`
	MaxDaysAhead     int             `json:"max_days_ahead"`
	Active           bool            `json:"active"`
	// Questions are what the page asks whoever books it (migration 607).
	Questions Questions `json:"questions"`
	// KeptQuestionIds are the ids of the questions an edit gives back, never
	// stored: SavePage updates the page only when each is one it asks now.
	KeptQuestionIds []string  `json:"-"`
	UpdatedAt       time.Time `json:"updated_at"`
	// DeletedAt marks a page its owner deleted: it takes no bookings and isn't
	// listed, its address stays taken, and its bookings keep their links.
	DeletedAt *time.Time `json:"-"`
	// UpcomingBookings is how many active bookings are still to start, read
	// for the owner's list only: deleting the page says what becomes of them.
	UpcomingBookings int `json:"upcoming_bookings"`
	// TeamMode is solo, collective or (H4b) round_robin.
	TeamMode string `json:"team_mode"`
	// Hosts are the page's hosts as its owner's list shows them.
	Hosts []Host `json:"hosts,omitempty"`
	// HostIds are the hosts an edit asks for, checked (CheckPage).
	HostIds []uuid.UUID `json:"-"`
}

// Booking is one slot a guest booked.
type Booking struct {
	Id          uuid.UUID  `json:"id"`
	PageId      uuid.UUID  `json:"page_id"`
	EventUUID   *uuid.UUID `json:"event_uuid,omitempty"`
	GuestName   string     `json:"guest_name"`
	GuestEmail  string     `json:"guest_email"`
	Note        string     `json:"note"`
	StartsAt    time.Time  `json:"starts_at"`
	EndsAt      time.Time  `json:"ends_at"`
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
	// HostId is a round-robin booking's host, who organises its meeting;
	// nil when that is the page's owner, and on every other page's booking.
	HostId *uuid.UUID `json:"-"`
	// CancelledBy is who cancelled it: CancelledByGuest or CancelledByHost
	// (nil for cancellations before migration 212).
	CancelledBy *string   `json:"cancelled_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	// GuestTZ is the zone the guest booked in ("" before migration 212).
	GuestTZ string `json:"guest_tz"`
	// CancelHash and CancelSealed are the guest's cancel link: the hash it is
	// found by (helpers.LinkSecretHash), and the link itself sealed with the
	// server's key, so a move can send it again. Neither is ever sent anywhere.
	CancelHash   []byte `json:"-"`
	CancelSealed string `json:"-"`
	// Answers are what the guest answered the page's questions (migration
	// 607), read by the page's owner and the holder of the guest's link.
	Answers Answers `json:"answers"`
}

// Turn is a round-robin page's person with a live booking on it (theirs: its
// host_id, or the page's owner when that is NULL): when their newest was made,
// and whether one overlaps the slot asked about.
type Turn struct {
	UserId uuid.UUID
	Newest time.Time
	Clash  bool
}

// Pool is a round-robin page's people at a slot: its owner (whose bookings
// carry no host_id), who of its pool is free then, in turn order, and how the
// one it goes to is picked from their turns (false: nobody, ErrSlotTaken).
type Pool struct {
	Owner uuid.UUID
	Free  []uuid.UUID
	Pick  func(free []uuid.UUID, turns []Turn) (uuid.UUID, bool)
}

// taken is whether start..end is taken on page, under owner's lock (the
// page's owner's) and its own: with no pool, by any live booking but except
// of the page, or of owner's on any page of theirs (HostClash); with a pool,
// for every free person of it, and then whose the slot is (nil: the owner's,
// or no pool). A free owner booked then on another page of theirs
// (OwnerClash) is not free: Turns reads this page only.
func taken(ctx context.Context, page, owner uuid.UUID, start, end time.Time, except uuid.NullUUID, pool *Pool) (*uuid.UUID, bool, error) {
	if pool == nil {
		clash, err := pgexec.Scalar[bool](ctx, bookingDomain.HostClash, page, start, end, except, owner)
		return nil, clash, err
	}
	turns, err := pgexec.Query(ctx, bookingDomain.Turns, func(r pgexec.Row) (Turn, error) {
		var t Turn
		return t, r.Scan(&t.UserId, &t.Newest, &t.Clash)
	}, page, pq.Array(pool.Free), start, end, pool.Owner, except)
	if err != nil {
		return nil, false, err
	}
	free := pool.Free
	if slices.Contains(free, pool.Owner) {
		busy, err := pgexec.Scalar[bool](ctx, bookingDomain.OwnerClash, pool.Owner, start, end, except)
		if err != nil {
			return nil, false, err
		}
		if busy {
			free = slices.DeleteFunc(slices.Clone(free), func(id uuid.UUID) bool { return id == pool.Owner })
		}
	}
	who, ok := pool.Pick(free, turns)
	if !ok {
		return nil, true, nil
	}
	if who == pool.Owner {
		return nil, false, nil
	}
	return &who, false, nil
}

// Who cancelled a booking: its guest, through their link, or its host, by
// deleting the meeting.
const (
	CancelledByGuest = "guest"
	CancelledByHost  = "host"
)

// ErrSlotTaken is a slot someone else booked first.
var ErrSlotTaken = errors.New("slot taken")

// ErrBookedTooOften is a guest address past its page's Cap.
var ErrBookedTooOften = errors.New("booked too often")

// Cap is how many bookings one guest address may make on a page since Since:
// the spam brake beside the per-IP rate limit. Reserve counts the address's
// under its locks, so bookings at once each see the others. The zero Cap
// counts nothing.
type Cap struct {
	Max   int
	Since time.Time
}

// ErrSlugTaken is a page address another page already uses.
var ErrSlugTaken = errors.New("slug taken")

// slugConstraint is the unique constraint on a page's address: the one
// duplicate SavePage reads as ErrSlugTaken. Any other is the server's.
const slugConstraint = "booking_pages_slug_key"

func withTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
}

const pageColumns = `id, user_id, slug, title, description, duration_minutes, hours,
	buffer_minutes, min_notice_minutes, max_days_ahead, active, questions, updated_at, deleted_at, team_mode`

func scanPage(row interface{ Scan(...any) error }) (*Page, error) {
	var p Page
	err := row.Scan(&p.Id, &p.UserId, &p.Slug, &p.Title, &p.Description, &p.DurationMinutes, &p.Hours,
		&p.BufferMinutes, &p.MinNoticeMinutes, &p.MaxDaysAhead, &p.Active, &p.Questions, &p.UpdatedAt, &p.DeletedAt, &p.TeamMode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &p, err
}

// upcomingOfPage counts a page's active bookings still to start; it reads the
// outer query's booking_pages row.
const upcomingOfPage = `(SELECT COUNT(*) FROM bookings b
	WHERE b.page_id = booking_pages.id AND b.cancelled_at IS NULL AND b.starts_at > NOW())`

// ListPages returns a person's pages, newest first, each with how many
// bookings are still to come. Deleted pages aren't listed.
func ListPages(userID uuid.UUID) ([]Page, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	rows, err := postgresInit.DBConn.SqlDB.QueryContext(ctx,
		`SELECT `+pageColumns+`, `+upcomingOfPage+` FROM booking_pages
		  WHERE user_id = $1 AND deleted_at IS NULL ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Page{}
	for rows.Next() {
		// scanPage's columns, then the count.
		var p Page
		if err := rows.Scan(&p.Id, &p.UserId, &p.Slug, &p.Title, &p.Description, &p.DurationMinutes, &p.Hours,
			&p.BufferMinutes, &p.MinNoticeMinutes, &p.MaxDaysAhead, &p.Active, &p.Questions, &p.UpdatedAt, &p.DeletedAt,
			&p.TeamMode, &p.UpcomingBookings); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// CountPages is how many pages a person has, deleted ones aside.
func CountPages(userID uuid.UUID) (int, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	var n int
	err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM booking_pages WHERE user_id = $1 AND deleted_at IS NULL`, userID).Scan(&n)
	return n, err
}

// PageBySlug is a page by its address, or nil: a deleted page answers nil.
func PageBySlug(slug string) (*Page, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return scanPage(postgresInit.DBConn.SqlDB.QueryRowContext(ctx,
		`SELECT `+pageColumns+` FROM booking_pages WHERE slug = $1 AND deleted_at IS NULL`, slug))
}

// SavePage creates a page (Id zero) or updates one of the person's own.
// Returns nil when the page to update isn't theirs, or a question it keeps
// (KeptQuestionIds) isn't one the page asks now, and ErrSlugTaken when the
// address is another page's. A page made at the address of one its owner
// deleted is that page again, with its bookings: the address stays theirs.
func SavePage(p Page) (*Page, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	var row *sql.Row
	if p.Id == uuid.Nil {
		row = postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `
			INSERT INTO booking_pages (user_id, slug, title, description, duration_minutes, hours,
			       buffer_minutes, min_notice_minutes, max_days_ahead, active, questions, team_mode)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
			ON CONFLICT (slug) DO UPDATE SET title = EXCLUDED.title, description = EXCLUDED.description,
			       duration_minutes = EXCLUDED.duration_minutes, hours = EXCLUDED.hours,
			       buffer_minutes = EXCLUDED.buffer_minutes, min_notice_minutes = EXCLUDED.min_notice_minutes,
			       max_days_ahead = EXCLUDED.max_days_ahead, active = EXCLUDED.active,
			       questions = EXCLUDED.questions, team_mode = EXCLUDED.team_mode, deleted_at = NULL, updated_at = NOW()
			 WHERE booking_pages.user_id = EXCLUDED.user_id AND booking_pages.deleted_at IS NOT NULL
			RETURNING `+pageColumns,
			p.UserId, p.Slug, p.Title, p.Description, p.DurationMinutes, []byte(p.Hours),
			p.BufferMinutes, p.MinNoticeMinutes, p.MaxDaysAhead, p.Active, p.Questions, p.TeamMode)
	} else {
		kept := p.KeptQuestionIds
		if kept == nil {
			kept = []string{} // NULL would match no page
		}
		row = postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `
			UPDATE booking_pages SET slug = $3, title = $4, description = $5, duration_minutes = $6,
			       hours = $7, buffer_minutes = $8, min_notice_minutes = $9, max_days_ahead = $10,
			       active = $11, questions = $12, team_mode = $13, updated_at = NOW()
			 WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL`+bookingDomain.QuestionsKept+`
			RETURNING `+pageColumns,
			p.Id, p.UserId, p.Slug, p.Title, p.Description, p.DurationMinutes, []byte(p.Hours),
			p.BufferMinutes, p.MinNoticeMinutes, p.MaxDaysAhead, p.Active, p.Questions, p.TeamMode, pq.Array(kept))
	}
	saved, err := scanPage(row)
	if err != nil && helpers.IsUniqueViolationOn(err, slugConstraint) {
		return nil, ErrSlugTaken
	}
	if err == nil && saved == nil && p.Id == uuid.Nil {
		// The address is another page's: a live one, or someone else's.
		return nil, ErrSlugTaken
	}
	return saved, err
}

// Holder is who holds a page address, as SlugHolder reads it.
type Holder struct {
	Owner   uuid.UUID
	Title   string
	Deleted bool
}

// SlugHolder is the page at slug, deleted or not; found is false when there
// is none.
func SlugHolder(ctx context.Context, slug string) (h Holder, found bool, err error) {
	return pgexec.QueryOne(ctx, bookingDomain.SlugHolder, func(r pgexec.Row) (Holder, error) {
		var h Holder
		return h, r.Scan(&h.Owner, &h.Title, &h.Deleted)
	}, slug)
}

// DeletePage deletes one of the person's pages, and says how many of its
// bookings are still to come: they stay, with their links. False when it
// wasn't theirs, or is deleted already. Its hosts leave in the same statement.
func DeletePage(userID, id uuid.UUID) (bool, int, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	var upcoming int
	err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `
		WITH gone AS (UPDATE booking_pages SET deleted_at = NOW(), updated_at = NOW()
		 WHERE id = $1 AND user_id = $2 AND deleted_at IS NULL
		RETURNING id, `+upcomingOfPage+` AS upcoming), `+bookingDomain.HostsLeaveGonePage+`
		SELECT upcoming FROM gone`, id, userID).Scan(&upcoming)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, nil
	}
	return err == nil, upcoming, err
}

// Reserve records a booking unless it overlaps an active one on the page, or,
// on a page with no round-robin pool, one of owner's (the page's owner) on
// any page of theirs. On a round-robin page, owner, when in the pool's Free,
// is not given a time they are already booked at on any page of theirs (taken).
// It holds owner's lock, which every page of theirs takes first, then the
// page's (the ones a move holds too, HoldPage): two guests can't take
// overlapping slots of one person at once, on one page or two. Under them it
// counts the guest's address against limit (ErrBookedTooOften).
func Reserve(b Booking, owner uuid.UUID, pool *Pool, limit Cap) (*Booking, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	tx, err := postgresInit.DBConn.SqlDB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	tctx := pgexec.WithTx(ctx, tx)
	if err := pgexec.LockXact(tctx, bookingDomain.HostLockKey(owner)); err != nil {
		return nil, err
	}
	if err := pgexec.LockXact(tctx, bookingDomain.PageLockKey(b.PageId)); err != nil {
		return nil, err
	}
	if limit.Max > 0 {
		n, err := pgexec.Scalar[int](tctx, bookingDomain.RecentByEmail, b.PageId, b.GuestEmail, limit.Since)
		if err != nil {
			return nil, err
		}
		if n >= limit.Max {
			return nil, ErrBookedTooOften
		}
	}
	host, clash, err := taken(tctx, b.PageId, owner, b.StartsAt, b.EndsAt, uuid.NullUUID{}, pool)
	if err != nil {
		return nil, err
	}
	if clash {
		return nil, ErrSlotTaken
	}
	b.HostId = host
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO bookings (page_id, guest_name, guest_email, note, starts_at, ends_at, cancel_token_hash, cancel_token_sealed, guest_tz, answers, host_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) RETURNING id, created_at`,
		b.PageId, b.GuestName, b.GuestEmail, b.Note, b.StartsAt, b.EndsAt, b.CancelHash, b.CancelSealed, b.GuestTZ, b.Answers, b.HostId).Scan(&b.Id, &b.CreatedAt); err != nil {
		return nil, err
	}
	return &b, tx.Commit()
}

// HoldPage runs move holding owner's lock (the page's owner's) and then the
// page's, the ones Reserve takes, once start..end is not taken (ErrSlotTaken
// otherwise) as Reserve checks it, except's own booking aside: a booking's
// move checks its new time and moves there with no booking taken meanwhile,
// on this page or another of owner's (on a round-robin page, only while owner
// is in the pool's Free: taken). move gets no transaction: what it writes is
// its own, and the locks are let go when it returns.
func HoldPage(ctx context.Context, page, owner, except uuid.UUID, start, end time.Time, pool *Pool, move func() error) error {
	return pgexec.InTx(context.WithoutCancel(ctx), func(tctx context.Context) error {
		if err := pgexec.LockXact(tctx, bookingDomain.HostLockKey(owner)); err != nil {
			return err
		}
		if err := pgexec.LockXact(tctx, bookingDomain.PageLockKey(page)); err != nil {
			return err
		}
		_, clash, err := taken(tctx, page, owner, start, end, uuid.NullUUID{UUID: except, Valid: true}, pool)
		if err != nil {
			return err
		}
		if clash {
			return ErrSlotTaken
		}
		return move()
	})
}

// SetEvent links a booking to the event it made.
func SetEvent(id, eventUUID uuid.UUID) error {
	ctx, cancel := withTimeout()
	defer cancel()
	_, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `UPDATE bookings SET event_uuid = $2 WHERE id = $1`, id, eventUUID)
	return err
}

// Forget removes a booking whose event could not be made.
func Forget(id uuid.UUID) error {
	ctx, cancel := withTimeout()
	defer cancel()
	_, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `DELETE FROM bookings WHERE id = $1`, id)
	return err
}

const bookingColumns = `id, page_id, event_uuid, guest_name, guest_email, note, starts_at, ends_at, cancelled_at,
	cancelled_by, created_at, guest_tz, cancel_token_hash, cancel_token_sealed, answers, host_id`

func scanBooking(row interface{ Scan(...any) error }) (*Booking, error) {
	var b Booking
	err := row.Scan(&b.Id, &b.PageId, &b.EventUUID, &b.GuestName, &b.GuestEmail, &b.Note, &b.StartsAt, &b.EndsAt,
		&b.CancelledAt, &b.CancelledBy, &b.CreatedAt, &b.GuestTZ, &b.CancelHash, &b.CancelSealed, &b.Answers, &b.HostId)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return &b, err
}

// CancelByEvent cancels the booking that made an event, for its host deleting
// the event, and returns it: nil when the event made none, or its booking was
// cancelled already or has ended by now (a meeting that happened stays as it
// was).
func CancelByEvent(eventUUID uuid.UUID, now time.Time) (*Booking, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return scanBooking(postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `
		UPDATE bookings SET cancelled_at = NOW(), cancelled_by = '`+CancelledByHost+`'
		 WHERE event_uuid = $1 AND cancelled_at IS NULL AND ends_at > $2
		RETURNING `+bookingColumns, eventUUID, now))
}

// MoveByEvent moves the active booking that made an event to the event's new
// time, and returns it with the time it had: nil when the event made none or
// its time didn't change.
func MoveByEvent(eventUUID uuid.UUID, start, end time.Time) (*Booking, time.Time, time.Time, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	var b Booking
	var wasStart, wasEnd time.Time
	// scanBooking's columns, then the time it had.
	err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `
		WITH was AS (
			SELECT id, starts_at, ends_at FROM bookings
			 WHERE event_uuid = $1 AND cancelled_at IS NULL AND (starts_at <> $2 OR ends_at <> $3)
			 FOR UPDATE)
		UPDATE bookings b SET starts_at = $2, ends_at = $3 FROM was WHERE b.id = was.id
		RETURNING b.id, b.page_id, b.event_uuid, b.guest_name, b.guest_email, b.note, b.starts_at, b.ends_at,
		          b.cancelled_at, b.cancelled_by, b.created_at, b.guest_tz, b.cancel_token_hash, b.cancel_token_sealed,
		          b.answers, b.host_id, was.starts_at, was.ends_at`,
		eventUUID, start, end).Scan(&b.Id, &b.PageId, &b.EventUUID, &b.GuestName, &b.GuestEmail, &b.Note, &b.StartsAt, &b.EndsAt,
		&b.CancelledAt, &b.CancelledBy, &b.CreatedAt, &b.GuestTZ, &b.CancelHash, &b.CancelSealed,
		&b.Answers, &b.HostId, &wasStart, &wasEnd)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, time.Time{}, err
	}
	return &b, wasStart, wasEnd, nil
}

// BookedEvent is an event a guest booked: who, and through which page.
type BookedEvent struct {
	EventUUID uuid.UUID
	GuestName string
	PageTitle string
}

// UpcomingBookedEvents are the events of the active bookings organiser
// organises (a booking's host, else its page's owner) that haven't ended by
// now.
func UpcomingBookedEvents(organiser uuid.UUID, now time.Time) ([]BookedEvent, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return pgexec.Query(ctx, bookingDomain.UpcomingBookedEvents, func(r pgexec.Row) (BookedEvent, error) {
		var e BookedEvent
		err := r.Scan(&e.EventUUID, &e.GuestName, &e.PageTitle)
		return e, err
	}, organiser, now)
}

// BookingByLink is the booking a cancel link points at, found by its
// secret's hash (helpers.LinkSecretHash), or nil.
func BookingByLink(hash []byte) (*Booking, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return scanBooking(postgresInit.DBConn.SqlDB.QueryRowContext(ctx,
		`SELECT `+bookingColumns+` FROM bookings WHERE cancel_token_hash = $1`, hash))
}

// BookingByID is a booking by its id, or nil.
func BookingByID(ctx context.Context, id uuid.UUID) (*Booking, error) {
	b, _, err := pgexec.QueryOne(ctx, `SELECT `+bookingColumns+` `+bookingDomain.BookingByID,
		func(r pgexec.Row) (*Booking, error) { return scanBooking(r) }, id)
	return b, err
}

// Cancel marks a booking cancelled by its guest; false when it already was.
func Cancel(id uuid.UUID) (bool, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	res, err := postgresInit.DBConn.SqlDB.ExecContext(ctx,
		`UPDATE bookings SET cancelled_at = NOW(), cancelled_by = '`+CancelledByGuest+`' WHERE id = $1 AND cancelled_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// pageRead is told of each PageById: nil but in the integration build's
// count of a guest's move's reads.
var pageRead func()

// PageById is a page by id, or nil.
func PageById(id uuid.UUID) (*Page, error) {
	if pageRead != nil {
		pageRead()
	}
	ctx, cancel := withTimeout()
	defer cancel()
	return scanPage(postgresInit.DBConn.SqlDB.QueryRowContext(ctx,
		`SELECT `+pageColumns+` FROM booking_pages WHERE id = $1`, id))
}
