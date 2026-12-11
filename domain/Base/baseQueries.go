// Package baseDomain holds the statements of bases (migration 644,
// airtable-17): models/postgres/Base runs them through pgexec.
package baseDomain

// Columns is a base as models/postgres/Base scans it.
const Columns = `id, name, description, icon, visibility, general_level, created_by, created_at, updated_at, deleted_at`

// InsertSQL makes a base.
const InsertSQL = `INSERT INTO bases (id, name, description, icon, visibility, general_level, created_by)
	VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING ` + Columns

// GetSQL reads a live base.
const GetSQL = `SELECT ` + Columns + ` FROM bases WHERE id = $1 AND deleted_at IS NULL`

// ListOpenSQL reads the live bases that open to member $1 (all of them when
// $2, an admin), by name, at most $3: shown to the workspace, or theirs.
const ListOpenSQL = `SELECT ` + Columns + ` FROM bases
	WHERE deleted_at IS NULL AND ($2 OR visibility = 'workspace' OR created_by = $1)
	ORDER BY lower(name), id LIMIT $3`

// UpdateSQL changes what a change names of live base $1 (a NULL leaves it;
// $4 and $6 say whether to set the description and icon, NULL clearing
// them), and returns it with what its audience was.
const UpdateSQL = `WITH was AS (SELECT id, visibility, general_level FROM bases WHERE id = $1 AND deleted_at IS NULL FOR UPDATE)
	UPDATE bases b SET name = COALESCE($2, b.name),
		description = CASE WHEN $3 THEN $4 ELSE b.description END,
		icon = CASE WHEN $5 THEN $6 ELSE b.icon END,
		visibility = COALESCE($7, b.visibility),
		general_level = COALESCE($8, b.general_level),
		updated_at = NOW()
	FROM was WHERE b.id = was.id
	RETURNING b.id, b.name, b.description, b.icon, b.visibility, b.general_level, b.created_by, b.created_at, b.updated_at, b.deleted_at, was.visibility`

// LockSQL holds live base $1 for its delete (FOR UPDATE): it waits for every
// move, restore or table made into the base that holds it (FOR SHARE, or the
// foreign key's FOR KEY SHARE) to commit, and stops new ones until the delete
// does. Its id comes back while the base is live.
const LockSQL = `SELECT id FROM bases WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`

// HoldSQL holds live base $1 (FOR SHARE) while a table is made in it: a
// delete of the base waits, then counts the table. Its id comes back while
// the base is live.
const HoldSQL = `SELECT id FROM bases WHERE id = $1 AND deleted_at IS NULL FOR SHARE`

// SoftDeleteSQL puts live base $1 in the trash, by $2, only while it holds no
// live table; the row count says whether it did. It runs after LockSQL, in
// the same transaction, as a statement of its own: in READ COMMITTED a
// statement reads what committed before it began, so its NOT EXISTS sees a
// move that committed while LockSQL waited. (One UPDATE alone would not: a
// FOR SHARE lock is no update to recheck, so it would count the base's
// tables as they were when it started.)
const SoftDeleteSQL = `UPDATE bases SET deleted_at = NOW(), deleted_by = $2, updated_at = NOW()
	WHERE id = $1 AND deleted_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM data_tables WHERE base_id = $1 AND deleted_at IS NULL)`

// MoveTableSQL moves live table $1 into live base $2, holding the base
// (FOR SHARE) until it commits: a delete of the base (LockSQL first) waits
// for it, and its SoftDeleteSQL then sees the table there. A move that comes
// after a delete's LockSQL waits, and then finds the base gone. The table's
// id comes back when it moved.
const MoveTableSQL = `WITH b AS (SELECT id FROM bases WHERE id = $2 AND deleted_at IS NULL FOR SHARE)
	UPDATE data_tables t SET base_id = b.id, updated_at = NOW() FROM b
	WHERE t.id = $1 AND t.deleted_at IS NULL RETURNING t.id`

// TableCountSQL counts base $1's live tables, at most $2.
const TableCountSQL = `SELECT count(*) FROM (SELECT 1 FROM data_tables WHERE base_id = $1 AND deleted_at IS NULL LIMIT $2) n`
