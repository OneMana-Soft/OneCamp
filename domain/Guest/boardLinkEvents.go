package domain

// BoardLinkEvents picks one board's link history in the admin audit log, $1
// the board's uuid: its links' and invites' rows (board.guest_*: made,
// changed, turned off, invited) and their uses (guest.resource.access), each
// naming the board in its metadata (controllers/Guest recordItemLinkRow,
// recordGuestAccess). Its first test is migration 631's partial index
// predicate word for word and its second that index's key, so the planner
// reads one board's rows off idx_admin_audit_log_board_events newest first
// by seq, never walking the log; the action test filters those rows.
// models/postgres/AdminAudit ListBoardLinkEvents runs it.
const BoardLinkEvents = `(metadata ->> 'resource_type') = 'board' AND (metadata ->> 'resource_id') = $1
		AND (action LIKE 'board.guest\_%' OR action = 'guest.resource.access')`
