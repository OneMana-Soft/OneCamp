// Package models (WorkRole) keeps a workspace's own project roles (jira-14,
// migration 638): a name and the capabilities it adds to reading, which
// business/WorkAccess decides by. business/WorkRole owns who may change them;
// every statement is domain/WorkRole's text, run through models/pgexec.
package models

import (
	"context"
	"errors"
	"time"

	domain "github.com/akashc777/OneCamp/domain/WorkRole"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Most is how many live roles a workspace keeps.
const Most = 30

var (
	// ErrFull is a new role past Most.
	ErrFull = errors.New("a workspace keeps at most 30 roles of its own: remove one first")
	// ErrNameTaken is a name another live role has.
	ErrNameTaken = errors.New("another role has that name")
	// ErrNotFound is a role that isn't there, or was removed.
	ErrNotFound = errors.New("that role isn't there any more")
)

// Role is one of the workspace's own roles.
type Role struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Adds      []string  `json:"adds"`
	UpdatedBy uuid.UUID `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

func scan(r pgexec.Row) (*Role, error) {
	var x Role
	var adds pq.StringArray
	if err := r.Scan(&x.ID, &x.Name, &adds, &x.UpdatedBy, &x.UpdatedAt); err != nil {
		return nil, err
	}
	x.Adds = helpers.NonNil(adds)
	return &x, nil
}

// List is the workspace's live roles, by name.
func List(ctx context.Context) ([]*Role, error) {
	return pgexec.Query(ctx, domain.List, scan, Most)
}

// Get is the live role with id, or ErrNotFound.
func Get(ctx context.Context, id uuid.UUID) (*Role, error) {
	r, ok, err := pgexec.QueryOne(ctx, domain.One, scan, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	return r, nil
}

// Create makes a role, by who, while the workspace has fewer than Most: the
// count and the insert hold one lock, so two creates at once never pass it.
func Create(ctx context.Context, name string, adds []string, who uuid.UUID) (*Role, error) {
	id := uuid.New()
	added, err := pgexec.Capped(ctx, "work_roles", Most, func(ctx context.Context) (int, error) {
		n, _, err := pgexec.QueryOne(ctx, domain.CountLive, func(r pgexec.Row) (int, error) {
			var n int
			return n, r.Scan(&n)
		})
		return n, err
	}, func(ctx context.Context) error {
		_, err := pgexec.Exec(ctx, domain.Insert, id, name, pq.StringArray(adds), who)
		return err
	})
	switch {
	case helpers.IsUniqueViolation(err):
		return nil, ErrNameTaken
	case err != nil:
		return nil, err
	case !added:
		return nil, ErrFull
	}
	return Get(ctx, id)
}

// Update renames a live role and sets what it adds, by who, and gives the
// rows that carry it its floor (floor), in one transaction.
func Update(ctx context.Context, id uuid.UUID, name string, adds []string, floor string, who uuid.UUID) (*Role, error) {
	var n int64
	err := pgexec.InTx(ctx, func(ctx context.Context) error {
		var err error
		if n, err = pgexec.Exec(ctx, domain.Update, id, name, pq.StringArray(adds), who); err != nil || n == 0 {
			return err
		}
		_, err = pgexec.Exec(ctx, domain.Refloor, id, floor)
		return err
	})
	switch {
	case helpers.IsUniqueViolation(err):
		return nil, ErrNameTaken
	case err != nil:
		return nil, err
	case n == 0:
		return nil, ErrNotFound
	}
	return Get(ctx, id)
}

// Seams for tests: where Remove's statements run.
var (
	exec = pgexec.Exec
	inTx = pgexec.InTx
)

// Remove takes a live role away, by who, and out of every status rule that
// names it (domain.Unrule), in one transaction; the role is kept, marked.
func Remove(ctx context.Context, id, who uuid.UUID) error {
	var n int64
	err := inTx(ctx, func(ctx context.Context) error {
		var err error
		if n, err = exec(ctx, domain.Remove, id, who); err != nil || n == 0 {
			return err
		}
		_, err = exec(ctx, domain.Unrule, id.String(), who)
		return err
	})
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}
