package domain

// KindTask is a task as resource_follows names it (business/Access KindTask).
const KindTask = "task"

// FollowedOfKind is the things of kind $2 person $1 follows (mode all or
// mentions; a kept unfollow is mode none): My work's Following view. The
// primary key's prefix (user_uuid, resource_kind) serves it.
const FollowedOfKind = `SELECT resource_uuid FROM resource_follows
	 WHERE user_uuid = $1 AND resource_kind = $2 AND mode IN ('all', 'mentions')`

// FollowIfNone follows thing $3 of kind $2 for each person of $1 in the mode
// at the same place in $4, in one statement, leaving any row already there as
// it is: an auto-follow never overwrites a choice, an unfollow included.
const FollowIfNone = `INSERT INTO resource_follows (user_uuid, resource_kind, resource_uuid, mode)
	SELECT f.u, $2, $3, f.m FROM unnest($1::uuid[], $4::text[]) AS f(u, m)
	ON CONFLICT (user_uuid, resource_kind, resource_uuid) DO NOTHING`
