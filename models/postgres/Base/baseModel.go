// Package models (Base) keeps bases (migration 644, airtable-17): each
// statement is one of domain/Base baseQueries.go, run through pgexec.
package models

import (
	"context"
	"database/sql"
	"time"

	baseDomain "github.com/akashc777/OneCamp/domain/Base"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// Base is a row of bases.
type Base struct {
	Id           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	Description  *string    `json:"description,omitempty"`
	Icon         *string    `json:"icon,omitempty"`
	Visibility   string     `json:"visibility"`
	GeneralLevel string     `json:"general_level"`
	CreatedBy    uuid.UUID  `json:"created_by,omitzero"` // zero: the admins' (the "Tables" base)
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DeletedAt    *time.Time `json:"deleted_at,omitempty"`
}

func scanBase(r pgexec.Row, more ...any) (*Base, error) {
	b := &Base{}
	var description, icon sql.NullString
	var by uuid.NullUUID
	var deleted sql.NullTime
	dest := append([]any{&b.Id, &b.Name, &description, &icon, &b.Visibility, &b.GeneralLevel, &by, &b.CreatedAt, &b.UpdatedAt, &deleted}, more...)
	if err := r.Scan(dest...); err != nil {
		return nil, err
	}
	if description.Valid {
		b.Description = &description.String
	}
	if icon.Valid {
		b.Icon = &icon.String
	}
	if deleted.Valid {
		b.DeletedAt = &deleted.Time
	}
	b.CreatedBy = by.UUID
	return b, nil
}

func one(r pgexec.Row) (*Base, error) { return scanBase(r) }

// Create makes b (its id given) and returns it as stored.
func Create(ctx context.Context, b Base) (*Base, error) {
	by := uuid.NullUUID{UUID: b.CreatedBy, Valid: b.CreatedBy != uuid.Nil}
	out, _, err := pgexec.QueryOne(ctx, baseDomain.InsertSQL, one, b.Id, b.Name, b.Description, b.Icon, b.Visibility, b.GeneralLevel, by)
	return out, err
}

// Get is live base id, or nil.
func Get(ctx context.Context, id uuid.UUID) (*Base, error) {
	out, _, err := pgexec.QueryOne(ctx, baseDomain.GetSQL, one, id)
	return out, err
}

// ListOpenTo is the live bases that open to user (every one for an admin),
// by name, at most limit.
func ListOpenTo(ctx context.Context, user uuid.UUID, admin bool, limit int) ([]*Base, error) {
	return pgexec.Query(ctx, baseDomain.ListOpenSQL, one, user, admin, limit)
}

// Change is a change to a base: a nil name, visibility or level stays; a
// description or icon changes only when its Set is.
type Change struct {
	Name, Visibility, Level *string
	SetDescription, SetIcon bool
	Description, Icon       *string
}

// Update makes change c to live base id, and returns it with its visibility
// as it was; nil when there's no such base.
func Update(ctx context.Context, id uuid.UUID, c Change) (*Base, string, error) {
	var was string
	out, _, err := pgexec.QueryOne(ctx, baseDomain.UpdateSQL, func(r pgexec.Row) (*Base, error) { return scanBase(r, &was) },
		id, c.Name, c.SetDescription, c.Description, c.SetIcon, c.Icon, c.Visibility, c.Level)
	return out, was, err
}

// SoftDelete puts live base id in the trash, by by, while it holds no live
// table: false when it didn't (not there, or not empty). One transaction:
// the base is locked first (LockSQL), then the delete counts its tables in a
// statement of its own, which sees every move into it that committed meanwhile.
func SoftDelete(ctx context.Context, id, by uuid.UUID) (bool, error) {
	var n int64
	err := pgexec.InTx(ctx, func(ctx context.Context) error {
		live, err := holds(ctx, baseDomain.LockSQL, id)
		if err != nil || !live {
			return err
		}
		n, err = pgexec.Exec(ctx, baseDomain.SoftDeleteSQL, id, by)
		return err
	})
	return n == 1, err
}

// Hold holds live base id (FOR SHARE) for the transaction ctx is in, while a
// table is made in it: false when the base is gone. A delete of it waits.
func Hold(ctx context.Context, id uuid.UUID) (bool, error) {
	return holds(ctx, baseDomain.HoldSQL, id)
}

// holds runs lock, a base's lock that answers its id while it is live.
func holds(ctx context.Context, lock string, id uuid.UUID) (bool, error) {
	_, live, err := pgexec.QueryOne(ctx, lock, func(r pgexec.Row) (uuid.UUID, error) {
		var got uuid.UUID
		return got, r.Scan(&got)
	}, id)
	return live, err
}

// MoveTable moves live table into live base: false when either isn't there.
func MoveTable(ctx context.Context, table, base uuid.UUID) (bool, error) {
	_, found, err := pgexec.QueryOne(ctx, baseDomain.MoveTableSQL, func(r pgexec.Row) (uuid.UUID, error) {
		var id uuid.UUID
		return id, r.Scan(&id)
	}, table, base)
	return found, err
}

// TableCount is how many live tables base holds, counted no further than max.
func TableCount(ctx context.Context, base uuid.UUID, max int) (int, error) {
	n, _, err := pgexec.QueryOne(ctx, baseDomain.TableCountSQL, func(r pgexec.Row) (int, error) {
		var n int
		return n, r.Scan(&n)
	}, base, max)
	return n, err
}
