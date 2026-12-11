package models

// Calendar sync's conflict record (gcal-8 H3a): an owner's losing version of
// an event, kept when the provider's later change replaced it. The text is
// domain/CalendarV2's (syncConflictDomain.go).

import (
	"context"
	"encoding/json"
	"time"

	calendarV2Domain "github.com/akashc777/OneCamp/domain/CalendarV2"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// SyncConflict is one conflict: the event, its owner, the link and provider
// whose change won, the owner's losing version (as the event edit takes it),
// and when the winning change was made (nil when the provider didn't say).
type SyncConflict struct {
	ID, EventID, OwnerID uuid.UUID
	LinkID               uuid.NullUUID
	Provider             string
	Losing               json.RawMessage
	WonAt                *time.Time
	CreatedAt            time.Time
}

func scanSyncConflict(s pgexec.Row) (SyncConflict, error) {
	var c SyncConflict
	var losing []byte
	err := s.Scan(&c.ID, &c.EventID, &c.OwnerID, &c.LinkID, &c.Provider, &losing, &c.WonAt, &c.CreatedAt)
	c.Losing = losing
	return c, err
}

// KeepSyncConflicts keeps a pull page's conflicts, one per event, in one
// statement, superseding those events' open ones.
func KeepSyncConflicts(ctx context.Context, cs []SyncConflict) error {
	if len(cs) == 0 {
		return nil
	}
	cols := make([][]string, 8)
	for _, c := range cs {
		link, won := "", ""
		if c.LinkID.Valid {
			link = c.LinkID.UUID.String()
		}
		if c.WonAt != nil {
			won = c.WonAt.UTC().Format(time.RFC3339Nano)
		}
		for i, v := range []string{c.ID.String(), c.EventID.String(), c.OwnerID.String(), link, c.Provider, string(c.Losing), won, c.CreatedAt.UTC().Format(time.RFC3339Nano)} {
			cols[i] = append(cols[i], v)
		}
	}
	args := make([]any, len(cols))
	for i, col := range cols {
		args[i] = pq.Array(col)
	}
	_, err := pgexec.Exec(ctx, calendarV2Domain.KeepSyncConflicts, args...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.KeepSyncConflicts err: %+v", err)
	}
	return err
}

// SyncConflictsOf is a page of owner's open conflicts, newest first.
func SyncConflictsOf(ctx context.Context, owner uuid.UUID, limit, offset int) ([]SyncConflict, error) {
	out, err := pgexec.Query(ctx, calendarV2Domain.SyncConflictsOf, scanSyncConflict, owner, limit, offset)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/CalendarV2.SyncConflictsOf err: %+v", err)
	}
	return out, err
}

// OpenSyncConflict is owner's open conflict id; nil for another's, or one
// resolved.
func OpenSyncConflict(ctx context.Context, id, owner uuid.UUID) (*SyncConflict, error) {
	c, ok, err := pgexec.QueryOne(ctx, calendarV2Domain.OpenSyncConflict, scanSyncConflict, id, owner)
	if err != nil || !ok {
		return nil, err
	}
	return &c, nil
}

// ResolveSyncConflict resolves owner's open conflict id as how, and says
// whether there was one.
func ResolveSyncConflict(ctx context.Context, id, owner uuid.UUID, how string) (bool, error) {
	_, ok, err := pgexec.QueryOne(ctx, calendarV2Domain.ResolveSyncConflict, pgexec.Text, id, owner, how)
	return ok, err
}
