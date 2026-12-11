// Package domain holds the query text over task_views (migrations 176, 561-564,
// 637) that models/postgres/TaskView runs through models/pgexec. Every read
// but OwnersOf sees live views only (deleted_at IS NULL, as softDelete.Live
// writes it).
package domain

// Columns is what every read of a view selects, in TaskView's scan order.
const Columns = `id, user_id, scope, name, state, visibility, is_default, updated_at`

// Visible is a list's views a person may read, by name: their own in scope $1
// (any visibility) and everyone else's shared there ($2 the person; $3 false
// leaves out the workspace's, for a member outside it). Two index reads: the
// person's own through uq_task_views_name_live (user_id, scope, name), the
// shared through idx_task_views_shared_live (scope). Bounded by $4.
const Visible = `SELECT ` + Columns + ` FROM (
	SELECT ` + Columns + ` FROM task_views WHERE user_id = $2 AND scope = $1 AND deleted_at IS NULL
	UNION ALL
	SELECT ` + Columns + ` FROM task_views WHERE scope = $1 AND visibility <> 'personal' AND user_id <> $2 AND deleted_at IS NULL
	   AND octet_length(scope) <= 64 AND ($3 OR visibility <> 'workspace')
) v ORDER BY lower(name), id LIMIT $4`

// CountOwn is how many live views the person $1 has in scope $2.
const CountOwn = `SELECT COUNT(*) FROM task_views WHERE user_id = $1 AND scope = $2 AND deleted_at IS NULL`

// Save makes the person's view of a name in a scope ($1 person, $2 scope, $3
// name, $4 state, $5 visibility), or replaces the state and visibility of the
// live one they have of that name. The conflict names the unique among live
// views (uq_task_views_name_live), so a deleted view's name makes a new one.
const Save = `INSERT INTO task_views (user_id, scope, name, state, visibility) VALUES ($1, $2, $3, $4, $5)
	ON CONFLICT (user_id, scope, name) WHERE deleted_at IS NULL
	DO UPDATE SET state = EXCLUDED.state, visibility = EXCLUDED.visibility,
	    is_default = task_views.is_default AND EXCLUDED.visibility = 'project', updated_at = NOW()
	RETURNING ` + Columns

// ExistsOwn says whether the person $1 has a live view named $3 in scope $2.
const ExistsOwn = `SELECT EXISTS (SELECT 1 FROM task_views WHERE user_id = $1 AND scope = $2 AND name = $3 AND deleted_at IS NULL)`

// Update changes a live view by its id ($1): its name ($2, kept when NULL),
// state ($3, kept when NULL) and visibility ($4, kept when NULL). A view that
// stops being its project's stops being its default. The caller has decided
// who may (business/TaskView).
const Update = `UPDATE task_views SET
	    name = COALESCE($2, name), state = COALESCE($3, state), visibility = COALESCE($4, visibility),
	    is_default = is_default AND COALESCE($4, visibility) = 'project', updated_at = NOW()
	WHERE id = $1 AND deleted_at IS NULL
	RETURNING ` + Columns

// Delete takes a live view away by its id ($1), kept, marked by $2 and when.
const Delete = `UPDATE task_views SET deleted_at = NOW(), deleted_by = $2, is_default = false, updated_at = NOW()
	WHERE id = $1 AND deleted_at IS NULL`

// SetDefault makes the live project view $2 its scope's ($1) default, and no
// other; $2 NULL leaves the scope with none. One statement, so the unique
// default (uq_task_views_default_live) never sees two. A $2 that isn't a live
// project view of $1 (a personal view, another list's) is refused (no row)
// and clears nothing: the old default stays.
const SetDefault = `WITH cleared AS (
	UPDATE task_views SET is_default = false, updated_at = NOW()
	 WHERE scope = $1 AND is_default AND deleted_at IS NULL AND octet_length(scope) <= 64 AND id IS DISTINCT FROM $2
	   AND ($2::uuid IS NULL OR EXISTS (SELECT 1 FROM task_views t
	        WHERE t.id = $2 AND t.scope = $1 AND t.visibility = 'project' AND t.deleted_at IS NULL))
	 RETURNING id
)
UPDATE task_views SET is_default = true, updated_at = NOW()
 WHERE id = $2 AND scope = $1 AND visibility = 'project' AND deleted_at IS NULL
   AND (SELECT COUNT(*) FROM cleared) >= 0
 RETURNING id`

// DefaultOf is the live default view of scope $1, if it has one: one probe of
// uq_task_views_default_live (its predicate repeated, so the planner uses it).
const DefaultOf = `SELECT id FROM task_views WHERE scope = $1 AND is_default AND deleted_at IS NULL AND octet_length(scope) <= 64`

// OwnersOf is each view of ids $1 (uuid[]), live or deleted: its owner, scope,
// visibility and whether it is deleted, for the access rule.
const OwnersOf = `SELECT id, user_id, scope, visibility, deleted_at IS NOT NULL FROM task_views WHERE id = ANY($1)`

// LiveByID is each live view of ids $1 (uuid[]).
const LiveByID = `SELECT ` + Columns + ` FROM task_views WHERE id = ANY($1) AND deleted_at IS NULL`

// IsExternal says whether the member $1 is outside the workspace (a guest or
// a bot, users.is_external / is_bot), or gone (no live row): the
// workspace's views aren't theirs.
const IsExternal = `SELECT COALESCE(bool_or(is_external OR is_bot), true) FROM users WHERE id = $1 AND deleted_at IS NULL`
