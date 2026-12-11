// Package domain holds the board versions' query text (board_snapshots,
// migration 85); models/postgres/BoardSnapshot runs it.
package domain

// PruneBoard removes board $1's versions past what it keeps, answering their
// object keys so the caller removes the stored blobs. A board keeps its $2
// newest versions and, of every earlier day (UTC) that has one, the newest of
// that day, so the per-board cap never hollows out the days the retention
// window keeps (miro-35); the window itself is the daily age sweep's
// (ListExpiredSnapshots). The newest 'guests' version of the last day is
// spared too: a long call's versions would otherwise push out what "Undo
// guests' drawing" goes back to. One statement over the board's rows
// (idx_board_snapshots_board_created), never a loop over versions.
const PruneBoard = `
	DELETE FROM board_snapshots
	 WHERE id IN (
	       SELECT id FROM (
	              SELECT id,
	                     row_number() OVER (ORDER BY created_at DESC, id) AS newest,
	                     row_number() OVER (PARTITION BY (created_at AT TIME ZONE 'UTC')::date
	                                        ORDER BY created_at DESC, id) AS of_day
	                FROM board_snapshots
	               WHERE board_uuid = $1) v
	        WHERE v.newest > $2 AND v.of_day > 1)
	   AND id IS DISTINCT FROM (
	       SELECT id FROM board_snapshots
	        WHERE board_uuid = $1 AND reason = 'guests' AND created_at > now() - interval '1 day'
	        ORDER BY created_at DESC
	        LIMIT 1)
	RETURNING object_key`

// ListBoard is board $1's versions newest first, $2 of them; ListBoardBefore
// is the next page, those older than $2 ($3 of them), as a doc's history
// pages (models/postgres/DocSnapshot ListSnapshots). Both read
// idx_board_snapshots_board_created.
const (
	ListBoard = `
	SELECT id, board_uuid, object_key, element_count, state_bytes, reason, contributor_uuids, created_at
	  FROM board_snapshots
	 WHERE board_uuid = $1
	 ORDER BY created_at DESC
	 LIMIT $2`
	ListBoardBefore = `
	SELECT id, board_uuid, object_key, element_count, state_bytes, reason, contributor_uuids, created_at
	  FROM board_snapshots
	 WHERE board_uuid = $1 AND created_at < $2
	 ORDER BY created_at DESC
	 LIMIT $3`
)
