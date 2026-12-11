package domain

// ListActionable is the read of the memory items worth a reminder, across
// every owner, for the nudge pass and the digest;
// models/postgres/WorkspaceMemory.ListActionableForDigest runs it. OPEN
// items ($1) of the owners from $2 to $10 in uuid order, that are commitments
// ($3) due before $5, or of the kinds in $6 (text[]) untouched since before
// $8; $4 and $7, when set, are how far back each reaches (the nudge pass's
// age bound). The digest's $6 is commitments and questions; the nudge
// pass's is questions alone, as it nudges of a commitment by its due date
// only. At most $9 of them. Ordered by owner first, so a read cut at its
// limit read every owner before the last one whole; within an owner, by due
// date, then age. idx_workspace_memory_owner (owner_user_id, status, live
// rows) serves the owner range in its order; one person's read ($2 = $10,
// the test digest) is that person's rows alone.
const ListActionable = `SELECT id, kind, content, status, owner_user_id, due_at,
	       channel_uuid, project_uuid, chat_grp_id, team_uuid,
	       source_type, source_uuid, confidence, created_by_user_id,
	       created_at, updated_at
	FROM workspace_memory_items
	WHERE deleted_at IS NULL
	  AND status = $1
	  AND owner_user_id >= $2
	  AND owner_user_id <= $10
	  AND ((kind = $3 AND due_at < $5 AND ($4::timestamptz IS NULL OR due_at >= $4))
	    OR (kind = ANY($6::text[]) AND updated_at < $8 AND ($7::timestamptz IS NULL OR updated_at >= $7)))
	ORDER BY owner_user_id, due_at NULLS LAST, created_at
	LIMIT $9`
