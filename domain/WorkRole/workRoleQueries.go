// Package domain holds the query text over work_roles (migration 638) that
// models/postgres/WorkRole runs through models/pgexec, and the statement
// models/postgres/ProjectRole runs to give someone one of them. Every read
// sees live roles only (deleted_at IS NULL, as softDelete.Live writes it).
package domain

// Columns is what every read of a role selects, in WorkRole's scan order. Its
// adds come as their text ({a,b}), which pq.StringArray reads however the row
// is read.
const Columns = `id, name, adds::text, updated_by, updated_at`

// List is the workspace's live roles by name, bounded by $1.
const List = `SELECT ` + Columns + ` FROM work_roles WHERE deleted_at IS NULL ORDER BY lower(name), id LIMIT $1`

// One is the live role with id $1.
const One = `SELECT ` + Columns + ` FROM work_roles WHERE id = $1 AND deleted_at IS NULL`

// CountLive is how many live roles there are, for the most a create holds.
const CountLive = `SELECT count(*) FROM work_roles WHERE deleted_at IS NULL`

// Insert makes a role: $1 id, $2 name, $3 adds, $4 who.
const Insert = `INSERT INTO work_roles (id, name, adds, created_by, updated_by) VALUES ($1, $2, $3, $4, $4)`

// Update renames a live role and sets what it adds: $1 id, $2 name, $3 adds,
// $4 who. No row changed means there is no such live role.
const Update = `UPDATE work_roles SET name = $2, adds = $3, updated_by = $4, updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL`

// Refloor sets the role of every live row carrying role $1 to its floor $2
// (business/WorkAccess.FloorOf), once the role's capabilities change.
const Refloor = `UPDATE project_roles SET role = $2 WHERE custom_role_id = $1 AND role <> $2 AND deleted_at IS NULL`

// Remove takes a live role away, kept (deleted_at): those who held it hold
// their row's role again, since every read joins live roles only. $1 id, $2
// who.
const Remove = `UPDATE work_roles SET deleted_at = NOW(), deleted_by = $2 WHERE id = $1 AND deleted_at IS NULL`

// Unrule takes the role being removed ($1, its id as text) out of every
// status rule that names it, by $2, in Remove's transaction: a rule names
// live roles only, so its editor can save it as it reads, and a rule left
// naming none lets in the project's admins alone, which it now says (who
// 'admins', as migration 638's down does). Kept rules too: PutRule brings one
// back with what it is given. Few rows (a project's statuses), and a removal
// is rare, so no index on roles.
const Unrule = `UPDATE status_rules SET roles = array_remove(roles, $1::text),
	who = CASE WHEN who = 'roles' AND cardinality(array_remove(roles, $1::text)) = 0 THEN 'admins' ELSE who END,
	updated_by = $2, updated_at = NOW()
	WHERE $1::text = ANY(roles)`

// GiveCustom gives someone in a project a live custom role: the row's role is
// the role's floor ($3) and custom_role_id the role ($4), by $5, on a project
// that has its row ($1) and a role that is live. A row taken away earlier
// comes back live. No row changed means the role isn't live, the project has
// no row, or they hold it already.
const GiveCustom = `INSERT INTO project_roles (project_id, user_id, role, custom_role_id, granted_by, granted_at)
	SELECT $1, $2, $3, w.id, $5, NOW() FROM work_roles w
	 WHERE w.id = $4 AND w.deleted_at IS NULL AND EXISTS (SELECT 1 FROM projects WHERE id = $1)
	ON CONFLICT (project_id, user_id) DO UPDATE SET role = EXCLUDED.role, custom_role_id = EXCLUDED.custom_role_id,
	 granted_by = EXCLUDED.granted_by, granted_at = NOW(), deleted_at = NULL, deleted_by = NULL
	 WHERE project_roles.role <> EXCLUDED.role OR project_roles.custom_role_id IS DISTINCT FROM EXCLUDED.custom_role_id
	    OR project_roles.deleted_at IS NOT NULL`
