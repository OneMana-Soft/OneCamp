package domain

// Calendar sync's conflict record (gcal-8 H3a, migration 610): the text
// models/postgres/CalendarV2 (syncConflictModel.go) runs.

// SyncConflictColumns are a conflict's columns, as a read scans them.
const SyncConflictColumns = `c.id, c.event_id, c.owner_id, c.link_id, c.provider, c.losing, c.won_at, c.created_at`

// KeepSyncConflicts keeps a pull page's losing versions, one per event, in
// one statement: $1 ids, $2 events, $3 owners, $4 links (” none), $5
// providers, $6 losing versions, $7 the winning changes' times (” unsaid),
// $8 created at, all text arrays in step. The events' open conflicts are
// superseded first: the insert reads the update's rows, so it runs after it,
// and the one-open-per-event index sees the old rows resolved.
const KeepSyncConflicts = `WITH superseded AS (
		UPDATE calendar_sync_conflicts SET resolved_at = NOW(), resolved_how = 'superseded'
		WHERE event_id = ANY($2::uuid[]) AND resolved_at IS NULL RETURNING id)
	INSERT INTO calendar_sync_conflicts (id, event_id, owner_id, link_id, provider, losing, won_at, created_at)
	SELECT u.id::uuid, u.event_id::uuid, u.owner_id::uuid, NULLIF(u.link_id, '')::uuid, u.provider, u.losing::jsonb,
		NULLIF(u.won_at, '')::timestamptz, u.created_at::timestamptz
	FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[])
		AS u(id, event_id, owner_id, link_id, provider, losing, won_at, created_at),
		(SELECT count(*) FROM superseded) s`

// SyncConflictsOf is a page of an owner's ($1) open conflicts, newest first:
// $2 after the first $3. An event deleted since has none.
const SyncConflictsOf = `SELECT ` + SyncConflictColumns + ` FROM calendar_sync_conflicts c
		WHERE c.owner_id = $1 AND c.resolved_at IS NULL
		  AND EXISTS (SELECT 1 FROM events e WHERE e.id = c.event_id AND e.deleted_at IS NULL)
		ORDER BY c.created_at DESC, c.id DESC LIMIT $2 OFFSET $3`

// OpenSyncConflict is the open conflict $1 of the owner $2; no row for
// another's, or one resolved.
const OpenSyncConflict = `SELECT ` + SyncConflictColumns + ` FROM calendar_sync_conflicts c
		WHERE c.id = $1 AND c.owner_id = $2 AND c.resolved_at IS NULL`

// ResolveSyncConflict resolves the open conflict $1 of the owner $2 as $3
// (kept or dismissed); no row for another's, or one resolved already.
const ResolveSyncConflict = `UPDATE calendar_sync_conflicts SET resolved_at = NOW(), resolved_how = $3
		WHERE id = $1 AND owner_id = $2 AND resolved_at IS NULL RETURNING id`
