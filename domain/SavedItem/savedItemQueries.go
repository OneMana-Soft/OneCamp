// Package domain holds what an Inbox snooze is in Later (business/SavedItem),
// the query text Later's items are read and written by
// (models/postgres/SavedItem), and the text domain/ReadState reads the
// snoozes by.
package domain

// InboxType is the item type of an Inbox snooze (linear-45 #1): a notice's own
// Later entry, its item_id the key the feed sends with the notice
// (business/Activity itemKey), its remind_at when the notice comes back.
//
// A snooze can be a folded row's (linear-45 P2): the Inbox folds one
// person's mentions in one thread, or their doc shares in a day, into one
// row, and snoozing the row snoozes every notice in it. Each notice keeps its
// own entry, and the row's entries share a group_id (made by the server,
// never the app's); an entry saved alone, or before groups, is its own group
// (COALESCE(group_id, id)). Later lists, changes, ends and brings back a
// group as one.
const InboxType = "inbox"

// Columns are an item's columns, in models/postgres/SavedItem's scan order.
const Columns = `id, user_id, item_type, item_id, link, title, context, remind_at, reminded_at, done_at, created_at, updated_at, group_id`

// SnoozeMarks is person $1's notices snoozed from their Inbox that are still
// to come back: each one's feed key with the time it comes back, as a row of
// domain/ReadState's marks (kind 's'). Served by saved_items' unique
// (user_id, item_type, item_id). Bound by the cap on open Later entries
// (business/SavedItem maxOpenItems, 1,000), each an Inbox snooze of one
// folded row, a group of up to helpers.MaxFeedItemKeys (20) notices: at most
// 20,000 rows for one person.
const SnoozeMarks = `SELECT 's', item_id, remind_at, 0::bigint, NULL::timestamptz FROM saved_items
		 WHERE user_id = $1 AND item_type = '` + InboxType + `' AND done_at IS NULL AND remind_at > NOW()`

// ReturnedMarks is person $1's notices whose snooze came back at its time
// (EndGroup stamps reminded_at) after their Inbox's last look: each one's feed
// key with the time it came back, as a row of domain/ReadState's marks (kind
// 'b'). The Inbox and its badge count such a notice unread from then, as a
// new arrival, on every device, until the next look or a read of it
// (business/Activity unreadInInbox; a notice's own read mark is cleared when
// it comes back, business/SavedItem comeBack). A snooze ended by hand (Remove,
// or a cleared time) has no reminded_at and comes back as it was. Served by
// saved_items_returned_idx (migration 627: the person's ended Inbox snoozes by
// the time each came back): a range over what came back since the last look,
// never every snooze the person ever ended.
const ReturnedMarks = `SELECT 'b', item_id, reminded_at, 0::bigint, NULL::timestamptz FROM saved_items
		 WHERE user_id = $1 AND item_type = '` + InboxType + `' AND done_at IS NOT NULL
		   AND reminded_at > COALESCE((SELECT user_last_seen FROM last_seen_activity WHERE user_id = $1), '-infinity'::timestamptz)`

// group is the group of the item $1 of person $2 (none when it isn't theirs).
const group = `COALESCE(group_id, id) = (SELECT COALESCE(group_id, id) FROM saved_items WHERE id = $1 AND user_id = $2)`

// SaveGroup snoozes person $1's notices, the keys $8 with the new ids $7 (each
// key once), as one group $6: link $2, title $3, context $4, back at $5. A key
// already saved is refreshed and reopened into this group, leaving any group
// it was in. Rows are written in key order, so two saves at once naming the
// same keys wait for each other instead of deadlocking. One statement.
const SaveGroup = `INSERT INTO saved_items (id, user_id, item_type, item_id, link, title, context, remind_at, group_id)
		SELECT k.id, $1, '` + InboxType + `', k.key, $2, $3, $4, $5, $6
		  FROM unnest($7::uuid[], $8::text[]) AS k(id, key) ORDER BY k.key
		ON CONFLICT (user_id, item_type, item_id) DO UPDATE SET
			link = EXCLUDED.link, title = EXCLUDED.title, context = EXCLUDED.context, remind_at = EXCLUDED.remind_at,
			reminded_at = NULL, done_at = NULL, group_id = EXCLUDED.group_id, updated_at = NOW()
		RETURNING ` + Columns

// listed is person $1's items that match where, ONE per group: the group's
// first entry by key, with every key of the group (keys, in key order).
func listed(where string) string {
	return `WITH mine AS (
			SELECT ` + Columns + `, COALESCE(group_id, id) AS g FROM saved_items WHERE user_id = $1 AND ` + where + `
		), grouped AS (
			SELECT mine.*, array_agg(item_id) OVER (PARTITION BY g ORDER BY item_id ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING) AS keys,
			       row_number() OVER (PARTITION BY g ORDER BY item_id) AS n
			  FROM mine)
		SELECT ` + Columns + `, keys FROM grouped WHERE n = 1`
}

// ListOpen is person $1's open items, one per group, at most $3: the ones due
// at $2 first, soonest due first, then the rest newest first.
var ListOpen = listed(`done_at IS NULL`) + `
		ORDER BY (remind_at IS NOT NULL AND remind_at <= $2) DESC,
		         CASE WHEN remind_at IS NOT NULL AND remind_at <= $2 THEN remind_at END ASC,
		         created_at DESC
		LIMIT $3`

// ListDone is person $1's finished items, one per group, newest first, at
// most $3. An ended snooze is listed for 30 days from $2 (N5); its row is
// kept.
var ListDone = listed(`done_at IS NOT NULL AND (item_type <> '`+InboxType+`' OR done_at > $2::timestamptz - interval '30 days')`) + `
		ORDER BY done_at DESC
		LIMIT $3`

// Counts is how many groups of person $1 are open, and how many are due at $2.
const Counts = `SELECT COUNT(DISTINCT COALESCE(group_id, id)),
		       COUNT(DISTINCT COALESCE(group_id, id)) FILTER (WHERE remind_at IS NOT NULL AND remind_at <= $2)
		FROM saved_items WHERE user_id = $1 AND done_at IS NULL`

// SetReminder gives the group of item $1 of person $2 the reminder $3 (NULL
// clears it) and reopens it.
const SetReminder = `UPDATE saved_items SET remind_at = $3, reminded_at = NULL, done_at = NULL, updated_at = NOW()
		WHERE user_id = $2 AND ` + group + ` RETURNING ` + Columns

// SetDone finishes the group of item $1 of person $2, clearing its reminder so
// it never bubbles up again; Reopen reopens it.
const (
	SetDone = `UPDATE saved_items SET done_at = NOW(), remind_at = NULL, updated_at = NOW()
		WHERE user_id = $2 AND ` + group + ` RETURNING ` + Columns
	Reopen = `UPDATE saved_items SET done_at = NULL, updated_at = NOW()
		WHERE user_id = $2 AND ` + group + ` RETURNING ` + Columns
)

// Delete removes item $1 of person $2: an Inbox snooze's whole group is
// ended, kept and done with its time cleared (so it hides nothing), as every
// snooze ends; anything else saved is deleted, as Later's Remove always has.
// It answers how many rows it touched.
const Delete = `WITH ended AS (
			UPDATE saved_items SET done_at = COALESCE(done_at, NOW()), remind_at = NULL, updated_at = NOW()
			 WHERE user_id = $2 AND item_type = '` + InboxType + `' AND ` + group + `
			RETURNING id),
		removed AS (
			DELETE FROM saved_items WHERE id = $1 AND user_id = $2 AND item_type <> '` + InboxType + `'
			RETURNING id)
		SELECT (SELECT COUNT(*) FROM ended) + (SELECT COUNT(*) FROM removed)`

// EndGroup brings back person $1's snoozed group $2 whose time $3 has come:
// every snooze in it ends, kept and done, and is stamped with the time it
// came back (reminded_at, which ReturnedMarks reads). It matches only while
// the group is still open with that time and not yet brought back, so a group
// moved, ended or already brought back by another worker answers no rows.
// One statement for the whole group.
const EndGroup = `UPDATE saved_items SET reminded_at = NOW(), done_at = NOW(), remind_at = NULL, updated_at = NOW()
		WHERE user_id = $1 AND COALESCE(group_id, id) = $2 AND item_type = '` + InboxType + `'
		  AND done_at IS NULL AND remind_at = $3 AND reminded_at IS NULL
		RETURNING ` + Columns
