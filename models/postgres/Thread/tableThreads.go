package models

import (
	"context"
	"time"

	threadDomain "github.com/akashc777/OneCamp/domain/Thread"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// OpenCommentCountsByCell is, for each of the resources of one kind, how many
// live comments its open threads hold, by the field of the cell they're on
// ("" for the resource's own threads); a resource with none is left out.
// Counted for many resources in one read (a page of a table's rows).
func OpenCommentCountsByCell(ctx context.Context, kind string, resourceUUIDs []string) (map[string]map[string]int, error) {
	out := map[string]map[string]int{}
	if len(resourceUUIDs) == 0 {
		return out, nil
	}
	type count struct {
		id, field string
		n         int
	}
	got, err := pgexec.Query(ctx, threadDomain.OpenCommentCountsByCell, func(r pgexec.Row) (count, error) {
		var c count
		err := r.Scan(&c.id, &c.field, &c.n)
		return c, err
	}, kind, pgexec.Array(resourceUUIDs))
	if err != nil {
		return nil, err
	}
	for _, c := range got {
		if out[c.id] == nil {
			out[c.id] = map[string]int{}
		}
		out[c.id][c.field] = c.n
	}
	return out, nil
}

// TableThread is a thread on one of a table's rows as its list shows it: where
// it is, its first live comment and how many live comments it holds.
type TableThread struct {
	ID        uuid.UUID
	Row       uuid.UUID
	Field     string // "" for a thread on the whole row
	Status    string
	TaskUUID  string
	CreatedAt time.Time
	Body      string
	Author    uuid.UUID
	Comments  int
}

// TableThreadsPage is a page of a table's threads on its live rows whose
// status is among statuses, newest first, after (before, beforeID) when before
// isn't zero, at most limit: one read.
func TableThreadsPage(ctx context.Context, table uuid.UUID, statuses []string, before time.Time, beforeID uuid.UUID, limit int) ([]TableThread, error) {
	var at any
	if !before.IsZero() {
		at = before
	}
	return pgexec.Query(ctx, threadDomain.TableThreadsPage, func(r pgexec.Row) (TableThread, error) {
		var t TableThread
		err := r.Scan(&t.ID, &t.Row, &t.Field, &t.Status, &t.TaskUUID, &t.CreatedAt, &t.Body, &t.Author, &t.Comments)
		return t, err
	}, table, pgexec.Array(statuses), at, beforeID, limit)
}
