package tableDomain

// A table's base (migration 644, airtable-17): the base it lives in, read with
// the table, and whether the base is closed to members (not shown to the
// workspace, or deleted) and who owns it, for the rule that a table opens only
// when its base does (business/TableAccess base.go). Each base is read by its
// primary key: two index lookups per table read, never a scan.

// BaseColumns follows a table's own columns read FROM data_tables unaliased:
// its base_id, the base being closed (true for a base not there), and its
// owner (NULL for none).
const BaseColumns = `data_tables.base_id,
	COALESCE((SELECT b.visibility <> 'workspace' OR b.deleted_at IS NOT NULL FROM bases b WHERE b.id = data_tables.base_id), true),
	(SELECT b.created_by FROM bases b WHERE b.id = data_tables.base_id)`

// BaseColumnsOfT is BaseColumns for a statement that names data_tables t.
const BaseColumnsOfT = `t.base_id,
	COALESCE((SELECT b.visibility <> 'workspace' OR b.deleted_at IS NOT NULL FROM bases b WHERE b.id = t.base_id), true),
	(SELECT b.created_by FROM bases b WHERE b.id = t.base_id)`

// BaseOpensToFirst is the list's half of the rule, for a member ($1) who
// isn't an admin: the table's base is shown to the workspace and not deleted,
// or is theirs.
const BaseOpensToFirst = `EXISTS (SELECT 1 FROM bases b WHERE b.id = data_tables.base_id
		AND ((b.visibility = 'workspace' AND b.deleted_at IS NULL) OR b.created_by = $1))`

// InsertTableSQL makes a table in base $8.
const InsertTableSQL = `INSERT INTO data_tables (id, name, description, icon, visibility, created_by, general_level, base_id)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`
