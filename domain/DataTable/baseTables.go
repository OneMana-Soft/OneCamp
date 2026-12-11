package tableDomain

// The tables side of bases (airtable-17): a base's tables, and its
// snapshots, which are the named versions one take made on its tables
// (data_table_versions.snapshot_id, migration 644).

// TablesInBaseSQL is base $1's live tables, by name, at most $2, each read
// as cols (the tables model's columns).
func TablesInBaseSQL(cols string) string {
	return `SELECT ` + cols + ` FROM data_tables WHERE base_id = $1 AND deleted_at IS NULL ORDER BY lower(name), id LIMIT $2`
}

// SnapshotsSQL is the base snapshots among the versions of tables $1 (those
// a reader opens), newest first, at most $2: each one's id, name, time, who
// took it and how many of those tables it named. Each table's snapshot
// versions are read through idx_data_table_versions_snapshot_of.
const SnapshotsSQL = `SELECT v.snapshot_id, min(v.name), min(v.at), (array_agg(v.created_by))[1], count(*)
	FROM data_table_versions v
	WHERE v.table_id = ANY($1) AND v.snapshot_id IS NOT NULL AND v.deleted_at IS NULL
	GROUP BY v.snapshot_id ORDER BY min(v.at) DESC, v.snapshot_id DESC LIMIT $2`

// SnapshotVersionsSQL is snapshot $1's live versions: each table and its
// time, through idx_data_table_versions_snapshot (at most a base's tables).
const SnapshotVersionsSQL = `SELECT table_id, at, name FROM data_table_versions
	WHERE snapshot_id = $1 AND deleted_at IS NULL ORDER BY table_id LIMIT $2`

// ViewsOfTablesSQL is the live views of tables $1 that reader $2 sees
// (shared, and their own), each table's in their order, at most $3 in all (a
// copy of a base's tables), each read as cols (the views model's columns).
func ViewsOfTablesSQL(cols string) string {
	return `SELECT ` + cols + ` FROM data_table_views WHERE table_id = ANY($1) AND deleted_at IS NULL AND (owner_id IS NULL OR owner_id = $2)
	ORDER BY table_id, position ASC, created_at ASC LIMIT $3`
}

// TableCountOpenToSQL counts base $1's live tables that open to $2 (every
// one when $3, an admin), in a base that opens to them: shown to the
// workspace, or theirs (canView's table half), through idx_fk_data_tables_base_id.
const TableCountOpenToSQL = `SELECT count(*) FROM data_tables WHERE base_id = $1 AND deleted_at IS NULL
	AND ($3 OR visibility = 'workspace' OR created_by = $2)`

// DeletedTablesWhere is the tables' trash a person ($1) may bring back: an
// admin ($2) every table in it; anyone else their own, while its base opens
// to them (BaseOpensToFirst), so the trash names no table they can't open.
const DeletedTablesWhere = `deleted_at IS NOT NULL AND purge_at IS NULL AND ($2 OR (created_by = $1 AND ` + BaseOpensToFirst + `))`

// RestoreTableIntoSQL brings deleted table $1 back into live base $2, holding
// the base (FOR SHARE) until it commits, as MoveTableSQL does: a delete of
// the base waits for it and then counts the table (baseDomain.LockSQL). The
// table's id comes back when it did; nothing when the base is gone.
const RestoreTableIntoSQL = `WITH b AS (SELECT id FROM bases WHERE id = $2 AND deleted_at IS NULL FOR SHARE)
	UPDATE data_tables t SET deleted_at = NULL, deleted_by = NULL, base_id = b.id, updated_at = NOW() FROM b
	WHERE t.id = $1 AND t.deleted_at IS NOT NULL AND t.purge_at IS NULL RETURNING t.id`
