package domain

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/models/pgexec"
)

// readNotices marks one person's unread notices about one resource read.
const readNotices = `
	UPDATE resource_notices SET read_at = $4
	 WHERE user_uuid = $1 AND resource_kind = $2 AND resource_uuid = $3 AND read_at IS NULL AND created_at <= $4`

// ReadNotices marks user's own unread Inbox notices about one resource (a doc
// or a board, by its kind and uuid) read at at: they opened it
// (business/ResourceView Opened, after its caller's access check). Only
// their rows, and only those that came by at; the Inbox's rule then counts
// them read (business/Activity unreadInInbox). With nothing unread it is one
// probe of resource_notices_unread_idx (migration 614) and writes nothing.
// Answers how many it marked.
func ReadNotices(ctx context.Context, user uuid.UUID, resourceKind, resourceUUID string, at time.Time) (int64, error) {
	return pgexec.Exec(ctx, readNotices, user, resourceKind, resourceUUID, at)
}
