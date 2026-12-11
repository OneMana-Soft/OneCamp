// Package domain holds the Inbox notices' query text; models/postgres/Follow
// runs it.
package domain

// A page of person $1's notices from before $2, leaving out the reasons in $3,
// newest first, at most $4. resource_notices_user_idx (user_uuid,
// created_at DESC) serves it and stops at the LIMIT. The parameters run in the
// order the text meets them, so noticeColumns alone is a statement Postgres can
// type (TestEveryStatementsParametersHaveATypePostgresCanTell prepares it inside
// NoticePage and UnreadNoticePage, which hold it).
const (
	noticeColumns = `SELECT id, user_uuid, kind, resource_kind, resource_uuid, COALESCE(actor_uuid::text, ''), COALESCE(agent_uuid::text, ''),
	        reason, data, created_at, read_at
	   FROM resource_notices WHERE user_uuid = $1 AND created_at < $2 AND reason <> ALL($3)`
	noticeOrder = `
	  ORDER BY created_at DESC LIMIT $4`
)

// NoticePage is the Inbox's page of notices, read and unread.
const NoticePage = noticeColumns + noticeOrder

// UnreadNoticePage is the badge's page: only the unread ones, the same the
// badge's bound counts (CountNoticesSince), so an unread notice older than read
// ones stays on it. The same index with a filter, still stopped by the LIMIT.
const UnreadNoticePage = noticeColumns + ` AND read_at IS NULL` + noticeOrder

// UnreadReturned makes person $1's notices $2 unread again: a snooze of them
// came back (business/SavedItem comeBack), so each is a new arrival, as
// unread in the badge's page (UnreadNoticePage) as in the Inbox, and opening
// its resource reads it again (domain/Activity ReadNotices writes only an
// unread one). Only their own rows; a read-state reset, nothing deleted.
const UnreadReturned = `UPDATE resource_notices SET read_at = NULL
	 WHERE user_uuid = $1 AND id = ANY($2::uuid[]) AND read_at IS NOT NULL`
