package domain

// The query text of a chat thread's follow choice (store audit F5): the
// choice is business/Follow's resource_follows row, kind "thread", the
// thread's id, or none. models/postgres/Thread runs it.

// ThreadFollowKind is a chat thread's kind in resource_follows.
const ThreadFollowKind = "thread"

// A thread's choice as its menu says it: auto (no row) follows while taking
// part, on ("all") whatever their part, off ("none") never.
const (
	ThreadFollowAuto = "auto"
	ThreadFollowOn   = "on"
	ThreadFollowOff  = "off"
)

// FollowJoin is p's (a thread_participants row's) own choice for its thread,
// f, by resource_follows' primary key (user_uuid, resource_kind,
// resource_uuid): f.mode is NULL when they made none.
const FollowJoin = ` LEFT JOIN resource_follows f ON f.user_uuid = p.user_uuid AND f.resource_kind = '` + ThreadFollowKind + `' AND f.resource_uuid = p.thread_id::text `

// tookPart is whether p took part in its thread beyond reading: wrote it,
// replied or was mentioned. The one list of those roles: /follows' default
// (TookPart) and who follows (Following) are both built from it.
const tookPart = `p.role IN ('author', 'replier', 'mentioned')`

// Following is the rule for who follows a thread, as SQL over p and f
// (FollowJoin): "all" follows, "none" never, and "mentions" or no choice
// follows while taking part (business/Follow's "replies and mentions": on
// what one takes part in, which for a thread is its auto rule). Never NULL.
const Following = `(CASE COALESCE(f.mode, '') WHEN 'all' THEN true WHEN 'none' THEN false ELSE ` + tookPart + ` END)`

// ChoiceOf is f's mode as the thread's menu says it: "mentions" is no menu
// choice and follows as auto does, so it reads as auto.
const ChoiceOf = `(CASE f.mode WHEN 'all' THEN '` + ThreadFollowOn + `' WHEN 'none' THEN '` + ThreadFollowOff + `' ELSE '` + ThreadFollowAuto + `' END)`

// JoinThread makes user $2 one of thread $1's people if they weren't: a
// reader read to $3. One of its people keeps their role and read.
const JoinThread = `INSERT INTO thread_participants (thread_id, user_uuid, role, last_read_at) VALUES ($1, $2, 'reader', $3)
	ON CONFLICT (thread_id, user_uuid) DO NOTHING`

// TookPart is whether user $2 took part in thread $1 beyond reading: no row
// when they are none of its people.
const TookPart = `SELECT ` + tookPart + ` FROM thread_participants p WHERE p.thread_id = $1 AND p.user_uuid = $2`
