package tableDomain

// Named versions (tables B1, migration 629): a name on a time of a table's row
// ledger, run by models/postgres/DataTable versions.go. Every statement names
// the table the route names (a version id from the client is never trusted on
// its own: another table's answers as none) and the versions not deleted.

// VersionNameSQL names a version ($1 id, $2 table, $3 name, $4 at, $5 by,
// $8 the base snapshot it is one of, NULL for the table's own) in
// one statement that counts both caps inside it: fewer than $6 live versions
// (idx_data_table_versions_live) and fewer than $7 in all, deleted ones too
// (idx_fk_data_table_versions_table_id), each count bounded by its LIMIT. It
// always answers one row: the version made, or NULLs and the two counts, so a
// refusal can say which cap it met. Under READ COMMITTED two names at the
// same moment may both pass a cap by one each: the caps bound abuse, they are
// not an invariant.
const VersionNameSQL = `
WITH live AS (
	SELECT count(*) AS n FROM (SELECT 1 FROM data_table_versions WHERE table_id = $2 AND deleted_at IS NULL LIMIT $6) l
), every AS (
	SELECT count(*) AS n FROM (SELECT 1 FROM data_table_versions WHERE table_id = $2 LIMIT $7) e
), made AS (
	INSERT INTO data_table_versions (id, table_id, name, at, created_by, snapshot_id)
	SELECT $1::uuid, $2::uuid, $3::text, $4::timestamptz, $5::uuid, $8::uuid FROM live, every WHERE live.n < $6 AND every.n < $7
	RETURNING id, table_id, name, at, created_by, created_at
)
SELECT m.id, m.table_id, m.name, m.at, m.created_by, m.created_at, live.n, every.n
FROM live CROSS JOIN every LEFT JOIN made m ON true`

// versionCols are a version's columns, as every read and write returns them.
const versionCols = `id, table_id, name, at, created_by, created_at`

// versionsWhere and versionsOrder are a page's table, live rows and order,
// newest first, on idx_data_table_versions_live; VersionsSQL is the first
// page ($1 table, $2 limit), VersionsBeforeSQL the one after ($3 at, $4 id),
// the last version of the page before as the cursor carries it. Nothing is
// looked up: a version deleted since still marks where its page ended, and a
// cursor from another table only says where to start within this one.
const (
	versionsWhere = `WHERE table_id = $1 AND deleted_at IS NULL`
	versionsOrder = ` ORDER BY at DESC, id DESC LIMIT $2`

	VersionsSQL       = `SELECT ` + versionCols + ` FROM data_table_versions ` + versionsWhere + versionsOrder
	VersionsBeforeSQL = `SELECT ` + versionCols + ` FROM data_table_versions ` + versionsWhere + `
	AND (at, id) < ($3::timestamptz, $4::uuid)` + versionsOrder
)

// versionMayChange is a rename's or a delete's rule, in its WHERE: version $1
// of table $2, not deleted, which the actor ($3 manages the table, or $4
// named it) AND AlsoFor's person ($5 manages, or $6 named it) may each
// change. A NULL namer names nobody.
const versionMayChange = `WHERE id = $1 AND table_id = $2 AND deleted_at IS NULL
	AND ($3::boolean OR created_by = $4) AND ($5::boolean OR created_by = $6)`

// VersionRenameSQL renames ($7) a version versionMayChange allows.
const VersionRenameSQL = `UPDATE data_table_versions SET name = $7 ` + versionMayChange + ` RETURNING ` + versionCols

// VersionDeleteSQL deletes, softly, a version versionMayChange allows.
const VersionDeleteSQL = `UPDATE data_table_versions SET deleted_at = NOW() ` + versionMayChange + ` RETURNING ` + versionCols

// VersionLiveSQL is whether version $1 of table $2 is there, not deleted: read
// only when a rename or delete changed nothing, to answer "not yours" (403)
// rather than "no such version" (404).
const VersionLiveSQL = `SELECT id FROM data_table_versions WHERE id = $1 AND table_id = $2 AND deleted_at IS NULL`
