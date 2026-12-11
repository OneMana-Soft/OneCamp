// Package domain (NotificationEmailQueue) is the query text of the email
// queue's claim and outcomes, and of its log: business/Notification owns
// their rules, and models/postgres/NotificationEmailQueue and
// models/postgres/NotificationEmailLog run the text.
package domain

import (
	"fmt"
	"strings"
)

// claimed is a queue row as the claim reads it, in the order the model scans
// it, with who it is for as they stand now: removed when they are no longer
// in the workspace (no user row, or deleted_at set), requested when the row
// says they asked for it by itself (its metadata's "requested": true, or, for
// a row queued before rows said so, its empty "unsubscribe_token": the
// enqueue gives every other email its settings row's token, a NOT NULL
// UNIQUE column; containment tests, so no stored value can fail the
// statement), and their
// preference row as JSON keyed by column (NULL when they have none: the
// defaults), its unsubscribe token left out. Both joins are by key (users'
// id, the preferences' unique user_id), in the claim's own statement.
const claimed = `SELECT q.id, q.user_id, q.to_email, q.event_type, q.subject, q.html_body, q.text_body,
	q.cta_url, q.dedup_key, q.status, q.attempts, q.next_retry_at, q.error_message,
	q.metadata, q.created_at, q.updated_at,
	(u.id IS NULL OR u.deleted_at IS NOT NULL) AS removed,
	(q.metadata @> '{"requested": true}' OR q.metadata @> '{"unsubscribe_token": ""}') AS requested,
	CASE WHEN p.user_id IS NULL THEN NULL ELSE to_jsonb(p) - 'unsubscribe_token' END AS prefs
	FROM notification_email_queue q
	LEFT JOIN users u ON u.id = q.user_id
	LEFT JOIN users_notification_preferences p ON p.user_id = q.user_id`

// Due is up to $1 pending rows due now, oldest first, skipping any another
// worker holds; the claim's tx locks them.
const Due = claimed + `
	WHERE q.status = 'pending'
	  AND (q.next_retry_at IS NULL OR q.next_retry_at <= NOW())
	ORDER BY q.created_at ASC
	LIMIT $1
	FOR UPDATE OF q SKIP LOCKED`

// WindowMates is, in the claim's tx, the window-mates of the rows it claimed:
// the pending rows of the people $1 (uuid[]) of the kinds $2 (text[]) due
// within $4 (an interval) from now, but for the rows $3 (uuid[]) already
// claimed; at most $5, oldest first, skipping any another worker holds.
// A person's rows are found by idx_notification_email_queue_user.
const WindowMates = claimed + `
	WHERE q.status = 'pending'
	  AND q.user_id = ANY($1::uuid[])
	  AND q.event_type = ANY($2::text[])
	  AND q.id <> ALL($3::uuid[])
	  AND COALESCE(q.next_retry_at, NOW()) <= NOW() + $4::interval
	ORDER BY q.created_at ASC
	LIMIT $5
	FOR UPDATE OF q SKIP LOCKED`

// Claim settles the rows $1 (uuid[]) the claim read, each by its why in $2
// (text[], in step): an empty why takes it for a send, counting the attempt;
// any other closes it, suppressed, saying why (the person it is for no longer
// wants it).
const Claim = `UPDATE notification_email_queue q
	SET status = CASE WHEN r.why = '' THEN 'processing' ELSE 'suppressed' END,
	    attempts = q.attempts + CASE WHEN r.why = '' THEN 1 ELSE 0 END,
	    error_message = CASE WHEN r.why = '' THEN q.error_message ELSE r.why END,
	    updated_at = NOW()
	FROM unnest($1::uuid[], $2::text[]) AS r(id, why)
	WHERE q.id = r.id`

// Sent closes the rows $1 (uuid[]) as sent.
const Sent = `UPDATE notification_email_queue
	SET status = 'sent', error_message = NULL, updated_at = NOW()
	WHERE id = ANY($1::uuid[])`

// Closed closes the rows $1 (uuid[]) as $2 ('failed' or 'suppressed'),
// saying why in $3.
const Closed = `UPDATE notification_email_queue
	SET status = $2, error_message = $3, updated_at = NOW()
	WHERE id = ANY($1::uuid[])`

// Later puts the rows $1 (uuid[]) back to wait until $3, saying why in $2.
const Later = `UPDATE notification_email_queue
	SET status = 'pending', error_message = $2, next_retry_at = $3, updated_at = NOW()
	WHERE id = ANY($1::uuid[])`

// LogParams is how many parameters each row of Log takes.
const LogParams = 9

// Log writes rows rows to the email log. Each row's parameters, in order:
// the person (NULL for none), the address, the kind, the subject, the
// status, the provider's message id, the error, the queue row (each NULL for
// none) and the attempts.
func Log(rows int) string {
	values := make([]string, rows)
	for i := range values {
		n := i * LogParams
		values[i] = fmt.Sprintf("($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d)", n+1, n+2, n+3, n+4, n+5, n+6, n+7, n+8, n+9)
	}
	return `INSERT INTO notification_email_log
		(user_id, to_email, event_type, subject, status, provider_message_id, error_message, queue_id, attempts)
		VALUES ` + strings.Join(values, ", ")
}
