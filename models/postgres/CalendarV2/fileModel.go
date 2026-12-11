package models

// An event's files (migrations/575_calendar_event_files, gcal-1a head B; a
// task since 591): the OneCamp docs, boards and tasks an event carried, by
// reference, before they were links on its CalEvent node (business/EntityLink,
// store audit D3). Nothing writes the table now: its live rows are read a
// page at a time, once, by the move (business/Calendar MoveEventFiles), and
// it stays for the old migrations an upgrade runs.

import (
	"context"
	"time"

	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// EventFile is one OneCamp doc, board or task an event carries, by reference.
type EventFile struct {
	EventID uuid.UUID
	Kind    string
	Ref     uuid.UUID
	AddedBy uuid.UUID
	AddedAt time.Time
}

// LiveFilesAfter is up to n live rows of calendar_event_files after after
// (nil: from the start), in (event, kind, ref) order: one read.
func LiveFilesAfter(ctx context.Context, after *EventFile, n int) ([]EventFile, error) {
	var from EventFile
	if after != nil {
		from = *after
	}
	return pgexec.Query(ctx, `SELECT event_id, ref_kind, ref_uuid, added_by, added_at FROM calendar_event_files
		WHERE deleted_at IS NULL AND (event_id, ref_kind, ref_uuid) > ($1, $2, $3)
		ORDER BY event_id, ref_kind, ref_uuid LIMIT $4`,
		func(r pgexec.Row) (EventFile, error) {
			var f EventFile
			err := r.Scan(&f.EventID, &f.Kind, &f.Ref, &f.AddedBy, &f.AddedAt)
			f.AddedAt = f.AddedAt.UTC()
			return f, err
		}, from.EventID, from.Kind, from.Ref, n)
}
