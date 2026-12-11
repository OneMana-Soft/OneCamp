// Package models (SavedItem) stores what a member saved for later
// (migration 166). Every query is scoped to the member: nobody else can see,
// change or be reminded of another member's saved items.
package models

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	savedItemDomain "github.com/akashc777/OneCamp/domain/SavedItem"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// SavedItem is one saved thing.
type SavedItem struct {
	ID         uuid.UUID  `json:"id"`
	UserID     uuid.UUID  `json:"-"`
	ItemType   string     `json:"item_type"`
	ItemID     string     `json:"item_id"`
	Link       string     `json:"link"`
	Title      string     `json:"title"`
	Context    string     `json:"context"`
	RemindAt   *time.Time `json:"remind_at,omitempty"`
	RemindedAt *time.Time `json:"reminded_at,omitempty"`
	DoneAt     *time.Time `json:"done_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// GroupID is the snooze group the entry is in (migration 627), made by the
	// server and never shown; nil for an entry that is its own group.
	GroupID *uuid.UUID `json:"-"`
	// Keys are an Inbox snooze's feed keys: every notice of its group, in key
	// order, the entry's own (ItemID) first. Only on an Inbox snooze.
	Keys []string `json:"keys,omitempty"`
}

// Group is the snooze group the entry is in: its own id when it is alone.
func (s *SavedItem) Group() uuid.UUID {
	if s.GroupID != nil {
		return *s.GroupID
	}
	return s.ID
}

// ErrNotFound is returned when the item does not exist for this member.
var ErrNotFound = errors.New("saved item not found")

const columns = savedItemDomain.Columns

// scan reads one row of columns, then extra.
func scan(row interface{ Scan(...any) error }, extra ...any) (*SavedItem, error) {
	var s SavedItem
	var remindAt, remindedAt, doneAt sql.NullTime
	var group uuid.NullUUID
	dest := append([]any{&s.ID, &s.UserID, &s.ItemType, &s.ItemID, &s.Link, &s.Title, &s.Context,
		&remindAt, &remindedAt, &doneAt, &s.CreatedAt, &s.UpdatedAt, &group}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	if remindAt.Valid {
		s.RemindAt = &remindAt.Time
	}
	if remindedAt.Valid {
		s.RemindedAt = &remindedAt.Time
	}
	if doneAt.Valid {
		s.DoneAt = &doneAt.Time
	}
	if group.Valid {
		s.GroupID = &group.UUID
	}
	return &s, nil
}

func scanRow(r pgexec.Row) (*SavedItem, error) { return scan(r) }

// scanListed reads a row of a list: columns, then the group's keys.
func scanListed(r pgexec.Row) (*SavedItem, error) {
	var keys []string
	s, err := scan(r, pq.Array(&keys))
	if err != nil {
		return nil, err
	}
	if s.ItemType == savedItemDomain.InboxType {
		s.Keys = keys
	}
	return s, nil
}

// entry is a group's rows as Later shows them: ONE entry, the first by key,
// with every key of the group. nil for no rows.
func entry(rows []*SavedItem) *SavedItem {
	if len(rows) == 0 {
		return nil
	}
	slices.SortFunc(rows, func(a, b *SavedItem) int { return strings.Compare(a.ItemID, b.ItemID) })
	head := rows[0]
	if head.ItemType == savedItemDomain.InboxType {
		head.Keys = make([]string, len(rows))
		for i, r := range rows {
			head.Keys[i] = r.ItemID
		}
	}
	return head
}

// Save stores an item, or refreshes it if the member saved the same thing
// before: its preview and link are updated, it is reopened if it was done, and
// its reminder is replaced by the one given (nil keeps no reminder).
func Save(ctx context.Context, s *SavedItem) (*SavedItem, error) {
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	row := postgresInit.DBConn.SqlDB.QueryRowContext(c, `
		INSERT INTO saved_items (id, user_id, item_type, item_id, link, title, context, remind_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (user_id, item_type, item_id) DO UPDATE SET
			link = EXCLUDED.link, title = EXCLUDED.title, context = EXCLUDED.context,
			remind_at = EXCLUDED.remind_at, reminded_at = NULL, done_at = NULL, updated_at = NOW()
		RETURNING `+columns,
		uuid.New(), s.UserID, s.ItemType, s.ItemID, s.Link, s.Title, s.Context, s.RemindAt)
	out, err := scan(row)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/SavedItem Save err: %+v", err)
	}
	return out, err
}

// SaveGroup snoozes the person's notices of keys (each once) together, as one
// new group, until remindAt: one statement (domain SaveGroup). It answers the
// group's one entry.
func SaveGroup(ctx context.Context, userID uuid.UUID, keys []string, link, title, about string, remindAt *time.Time) (*SavedItem, error) {
	ids := make([]string, len(keys))
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	rows, err := pgexec.Query(ctx, savedItemDomain.SaveGroup, scanRow,
		userID, link, title, about, remindAt, uuid.New(), pq.Array(ids), pq.Array(keys))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/SavedItem SaveGroup err: %+v", err)
		return nil, err
	}
	return entry(rows), nil
}

// GetByID returns an item by id alone, for the reminder job, which runs
// without a member's session and checks the owner itself.
func GetByID(ctx context.Context, id uuid.UUID) (*SavedItem, error) {
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	out, err := scan(postgresInit.DBConn.SqlDB.QueryRowContext(c,
		`SELECT `+columns+` FROM saved_items WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return out, err
}

// List returns the member's open items (done=false) or finished ones, one
// entry per snooze group (domain ListOpen, ListDone). Open items that are due
// come first, soonest due first, then the rest newest first: what needs the
// member now is at the top.
func List(ctx context.Context, userID uuid.UUID, done bool, now time.Time, limit int) ([]*SavedItem, error) {
	q := savedItemDomain.ListOpen
	if done {
		q = savedItemDomain.ListDone
	}
	out, err := pgexec.Query(ctx, q, scanListed, userID, now, limit)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/SavedItem List err: %+v", err)
		return nil, err
	}
	if out == nil {
		out = []*SavedItem{}
	}
	return out, nil
}

// Counts reports how many open entries the member has (a snooze group is
// one), and how many are due.
func Counts(ctx context.Context, userID uuid.UUID, now time.Time) (open, due int, err error) {
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	err = postgresInit.DBConn.SqlDB.QueryRowContext(c, savedItemDomain.Counts, userID, now).Scan(&open, &due)
	return
}

// SetReminder replaces the reminder of an item's group (nil clears it) and
// reopens it.
func SetReminder(ctx context.Context, userID, id uuid.UUID, remindAt *time.Time) (*SavedItem, error) {
	return changeGroup(ctx, savedItemDomain.SetReminder, id, userID, remindAt)
}

// SetDone marks an item's group finished, or reopens it. Finishing clears the
// reminder, so a finished item never bubbles up again.
func SetDone(ctx context.Context, userID, id uuid.UUID, done bool) (*SavedItem, error) {
	if done {
		return changeGroup(ctx, savedItemDomain.SetDone, id, userID)
	}
	return changeGroup(ctx, savedItemDomain.Reopen, id, userID)
}

// changeGroup runs one statement over the group of item id of the person, and
// answers the group's one entry (ErrNotFound when the item isn't theirs).
func changeGroup(ctx context.Context, q string, args ...any) (*SavedItem, error) {
	rows, err := pgexec.Query(ctx, q, scanRow, args...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/SavedItem changeGroup err: %+v", err)
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	return entry(rows), nil
}

// MarkReminded records that the reminder due at remindAt went out. It only
// matches while the item still has that reminder and is open, so a reminder
// changed or finished after the job was queued is not reported as sent.
func MarkReminded(ctx context.Context, id uuid.UUID, remindAt time.Time) (bool, error) {
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	res, err := postgresInit.DBConn.SqlDB.ExecContext(c, `
		UPDATE saved_items SET reminded_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND done_at IS NULL AND remind_at = $2 AND reminded_at IS NULL`, id, remindAt)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// EndGroup brings back the person's snoozed group whose time at has come, in
// one statement (domain EndGroup): every snooze in it ends, kept and done,
// stamped with when it came back. It answers the group's one entry, or nil
// when the group was moved, ended or already brought back.
func EndGroup(ctx context.Context, userID, group uuid.UUID, at time.Time) (*SavedItem, error) {
	rows, err := pgexec.Query(ctx, savedItemDomain.EndGroup, scanRow, userID, group, at)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/SavedItem EndGroup err: %+v", err)
		return nil, err
	}
	return entry(rows), nil
}

// Delete removes one of the member's items: an Inbox snooze's whole group is
// ended, kept and done with its time cleared (so it hides nothing), as every
// snooze ends; anything else saved is deleted, as Later's Remove always has.
// One statement (domain Delete).
func Delete(ctx context.Context, userID, id uuid.UUID) error {
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	var n int64
	if err := postgresInit.DBConn.SqlDB.QueryRowContext(c, savedItemDomain.Delete, id, userID).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountsAmong is Counts of the person's open items of one type whose ids are
// among ids: what a list that leaves those out takes off its counts.
func CountsAmong(ctx context.Context, userID uuid.UUID, now time.Time, itemType string, ids []string) (open, due int, err error) {
	if len(ids) == 0 {
		return 0, 0, nil
	}
	c, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	err = postgresInit.DBConn.SqlDB.QueryRowContext(c, `
		SELECT COUNT(*), COUNT(*) FILTER (WHERE remind_at IS NOT NULL AND remind_at <= $2)
		FROM saved_items
		WHERE user_id = $1 AND done_at IS NULL AND item_type = $3::varchar AND item_id = ANY($4::varchar[])`,
		userID, now, itemType, pq.Array(ids)).Scan(&open, &due)
	return
}
