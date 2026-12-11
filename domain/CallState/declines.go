package domain

// DeclinesQuery is who declined the call $1 (uuid), first declined first:
// every one of them, since who missed the call is read against them all
// (business/Huddle). It is a conversation's people at most: call_declines
// keeps one row per call and person, and only a DM's or group's members can
// decline its call.
const DeclinesQuery = `SELECT user_uuid FROM call_declines WHERE session_id = $1 ORDER BY declined_at, user_uuid`
