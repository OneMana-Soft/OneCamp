// Package domain (Approvals) is the query text for a client's verdicts, which
// models/postgres/Approvals runs (store audit F3). A client's answer through
// their link is a decision on one of the item's approval requests: the one
// ledger. client_reviews kept them too until then; it is read only by the
// move below, until a later migration drops it.
package domain

// itemKey is an approval's item id, whatever its kind; it matches the
// expression index idx_approvals_resource (migration 495).
const itemKey = `COALESCE(a.resource_id, a.task_id::text)`

// AskedSQL holds for a request someone asked for, on the approvals table
// unaliased. A client's answer that no open request names opens a request
// born settled: OpenDecided writes its decided_at as its created_at, one
// statement's NOW(), and MoveClientReviewsSQL writes both from the review's
// created_at. A request anyone asked is settled by a later statement, in a
// later transaction, so its decided_at is later. The team's approvals view
// shows only asked requests: its card says "<requester> asked for approval"
// of each (store audit F3, CR-783 F1). The client's verdict is read by
// LatestClientVerdictsSQL, for the link's page and the task panel.
const AskedSQL = `NOT (state <> 'pending' AND decided_at IS NOT DISTINCT FROM created_at)`

// LatestClientVerdictsSQL is the newest client decision on each of an item
// kind's items ($1 the kind, $2 the ids): the verdict the link's page, the
// team's task panel and the doc show. One statement for a whole page of
// items, on the resource index.
const LatestClientVerdictsSQL = `SELECT DISTINCT ON (` + itemKey + `) ` + itemKey + `, d.verdict, d.name, d.comment, d.decided_at
	  FROM approvals a JOIN approval_decisions d ON d.approval_id = a.id AND d.grant_id IS NOT NULL
	 WHERE a.resource_kind = $1 AND ` + itemKey + ` = ANY($2::text[])
	 ORDER BY ` + itemKey + `, d.decided_at DESC`

// GrantDecisionSQL is a link's answer on a request: one row per link, its
// newest answer standing.
const GrantDecisionSQL = `INSERT INTO approval_decisions (approval_id, grant_id, name, verdict, comment, body_hash, version) VALUES ($1, $2, $3, $4, $5, $6, $7)
	 ON CONFLICT (approval_id, grant_id) WHERE grant_id IS NOT NULL DO UPDATE SET name = EXCLUDED.name, verdict = EXCLUDED.verdict,
	 comment = EXCLUDED.comment, body_hash = EXCLUDED.body_hash, version = EXCLUDED.version, decided_at = NOW()`

// reviewVerdict is a client_reviews decision in the decisions' words.
const reviewVerdict = `CASE r.decision WHEN 'approved' THEN 'approve' ELSE 'changes' END`

// reviewItem is a client_reviews row's item id, whatever its kind.
const reviewItem = `COALESCE(r.task_uuid::text, r.doc_uuid)`

// MoveClientReviewsSQL copies every client_reviews verdict that has no
// decision yet into the one ledger, in one statement: each becomes a request
// of its own, settled by that verdict, as a verdict with no open request is
// now (business/Approvals clientVerdict). The moved request takes the
// review's own id, so a review already moved is found by that id exactly,
// and a second run adds nothing (the primary key refuses a second copy).
// A review the live path also counted on an open request (the two writes of
// one answer: the review, then the decision, ms apart) is kept by that
// decision, one to one: the request was open before the review, the
// decision has its verdict and was made within the minute after it, and no
// later answer by the link on the item came before the decision, so a
// decision stands for the newest answer at its time only. Two answers
// inside one minute are never one decision.
const MoveClientReviewsSQL = `WITH todo AS MATERIALIZED (
	SELECT r.id AS approval_id, r.resource_kind, ` + reviewItem + ` AS resource_id,
	       r.project_uuid, r.task_uuid, g.created_by, r.grant_id, r.name, r.note, r.created_at, ` + reviewVerdict + ` AS verdict,
	       CASE r.decision WHEN 'approved' THEN 'approved' ELSE 'changes' END AS state
	  FROM client_reviews r JOIN guest_grants g ON g.id = r.grant_id
	 WHERE NOT EXISTS (SELECT 1 FROM approvals m WHERE m.id = r.id)
	   AND NOT EXISTS (SELECT 1 FROM approval_decisions d JOIN approvals a ON a.id = d.approval_id
	        WHERE d.grant_id = r.grant_id AND a.resource_kind = r.resource_kind
	          AND ` + itemKey + ` = ` + reviewItem + ` AND d.verdict = ` + reviewVerdict + `
	          AND a.created_at < r.created_at
	          AND d.decided_at >= r.created_at AND d.decided_at < r.created_at + interval '1 minute'
	          AND NOT EXISTS (SELECT 1 FROM client_reviews n
	                WHERE n.grant_id = r.grant_id AND n.resource_kind = r.resource_kind
	                  AND COALESCE(n.task_uuid::text, n.doc_uuid) = ` + reviewItem + `
	                  AND (n.created_at, n.id) > (r.created_at, r.id) AND n.created_at <= d.decided_at))
), opened AS (
	INSERT INTO approvals (id, resource_kind, resource_id, project_id, task_id, requested_by, approvers, needed, client_grants, state, created_at, decided_at)
	SELECT approval_id, resource_kind, resource_id, project_uuid, task_uuid, created_by, '{}', 0, ARRAY[grant_id], state, created_at, created_at FROM todo
	RETURNING id
)
INSERT INTO approval_decisions (approval_id, grant_id, name, verdict, comment, decided_at)
SELECT t.approval_id, t.grant_id, t.name, t.verdict, t.note, t.created_at FROM todo t JOIN opened o ON o.id = t.approval_id`
