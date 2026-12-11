package domain

// FollowersOfMany is who follows each of many things of kind $1 (ids $2) with
// mode $3: one read by resource_follows_resource_idx (resource_kind,
// resource_uuid, mode), so a change to rows nobody follows costs one probe a
// row of the index and reads no table row.
const FollowersOfMany = `SELECT resource_uuid, user_uuid FROM resource_follows
	 WHERE resource_kind = $1 AND resource_uuid = ANY($2) AND mode = $3`

// MoveThreadChoices moves every chat-thread follow choice made before a
// thread's choice was a resource_follows row (store audit F5) into
// resource_follows, kind 'thread', the thread's id: 'on' is 'all', 'off' is
// 'none', and 'auto' is no row. One set-based statement; a choice already
// there (made after the upgrade) wins, so it can run any number of times.
const MoveThreadChoices = `INSERT INTO resource_follows (user_uuid, resource_kind, resource_uuid, mode, created_at, updated_at)
	 SELECT p.user_uuid, 'thread', p.thread_id::text, CASE p.follow WHEN 'on' THEN 'all' ELSE 'none' END, NOW(), NOW()
	   FROM thread_participants p WHERE p.follow <> 'auto'
	 ON CONFLICT (user_uuid, resource_kind, resource_uuid) DO NOTHING`
