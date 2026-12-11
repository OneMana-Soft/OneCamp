// Package domain holds the query text of threads on a table's rows: the
// grid's comment counts and the table's one list of comments.
// models/postgres/Thread runs it.
package domain

// cellOf is the field a thread on a cell is on, or "" for a thread on the
// whole row.
const cellOf = `CASE WHEN t.anchor_kind = 'cell' THEN COALESCE(t.anchor_meta->>'field', '') ELSE '' END`

// OpenCommentCountsByCell is, for each resource of kind $1 among $2, how many
// live comments its open threads hold, by the cell they're on: one read for a
// page of a grid. idx_thread_comments_resource (resource_kind, resource_uuid,
// created_at) finds the comments, and each one's thread is read by its key.
const OpenCommentCountsByCell = `SELECT c.resource_uuid, ` + cellOf + `, count(*)
	  FROM thread_comments c JOIN threads t ON t.id = c.thread_id AND t.status = 'open'
	 WHERE c.resource_kind = $1 AND c.resource_uuid = ANY($2) AND c.deleted_at IS NULL
	 GROUP BY 1, 2`

// TableThreadsPage is a page of table $1's threads on its live rows whose
// status is among $2, newest first, before ($3, $4) when $3 is given, at most
// $5: each with its first live comment and how many live comments it holds;
// a thread with none is left out (its first-comment read finds no row). The table's live rows come from
// idx_data_table_rows_order (table_id, position_key, id) WHERE deleted_at IS
// NULL, each one's threads from idx_threads_resource (resource_kind,
// resource_uuid, status), and each thread's comments from
// idx_thread_comments_thread (thread_id, created_at).
const TableThreadsPage = `SELECT t.id, r.id, ` + cellOf + `, t.status, COALESCE(t.task_uuid::text, ''), t.created_at,
	       f.body, f.author_uuid, k.n
	  FROM data_table_rows r
	  JOIN threads t ON t.resource_kind = 'table_row' AND t.resource_uuid = r.id::text AND t.status = ANY($2)
	 CROSS JOIN LATERAL (
	       SELECT c.body, c.author_uuid FROM thread_comments c
	        WHERE c.thread_id = t.id AND c.deleted_at IS NULL
	        ORDER BY c.created_at, c.id LIMIT 1) f
	 CROSS JOIN LATERAL (
	       SELECT count(*) AS n FROM thread_comments c
	        WHERE c.thread_id = t.id AND c.deleted_at IS NULL) k
	 WHERE r.table_id = $1 AND r.deleted_at IS NULL
	   AND ($3::timestamptz IS NULL OR (t.created_at, t.id) < ($3::timestamptz, $4::uuid))
	 ORDER BY t.created_at DESC, t.id DESC
	 LIMIT $5`
