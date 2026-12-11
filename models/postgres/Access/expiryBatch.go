package models

import (
	"context"
	"time"

	accessDomain "github.com/akashc777/OneCamp/domain/Access"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// GrantEnd is when one principal's grant ends, and at what level it is held
// until then (SetExpiries).
type GrantEnd struct {
	Level string
	At    time.Time
}

// SetExpiries is SetExpiry for many principals of one kind on one resource,
// set by one person (nil: no one), in one statement whatever their number
// (domain/Access SetExpiries). No ends, no statement.
func SetExpiries(ctx context.Context, kind string, resource uuid.UUID, principalKind string, by *uuid.UUID, ends map[uuid.UUID]GrantEnd) error {
	if len(ends) == 0 {
		return nil
	}
	ids := make([]string, 0, len(ends))
	levels := make([]string, 0, len(ends))
	ats := make([]string, 0, len(ends))
	for p, e := range ends {
		ids = append(ids, p.String())
		levels = append(levels, e.Level)
		ats = append(ats, e.At.UTC().Format(time.RFC3339Nano))
	}
	defer wroteExpiry()
	_, err := pgexec.Exec(ctx, accessDomain.SetExpiries, kind, resource, principalKind,
		pgexec.Array(ids), pgexec.Array(levels), pgexec.Array(ats), by)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Access SetExpiries err: %+v", err)
	}
	return err
}
