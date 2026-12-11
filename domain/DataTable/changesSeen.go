package tableDomain

// What changed in a table since a person last looked (claude-sheets-02,
// migration 636), run by models/postgres/DataTable changesSeen.go: the cells
// OneCamp's AI, an agent or an automation changed after the person's seen
// point, read from the row ledger (data_table_change_sets, data_table_changes)
// as it stands. Every statement names the table the route names and the
// person asking, so a change set or a seen point of another table, or of
// another person, answers as none.
//
// The seen point each read compares with is changeSince: the person's
// data_table_change_seen row, but never further back than the window ($3,
// seconds), and the window alone for a person with no row, so a table someone
// asked the AI to change, and never opened, still shows what it changed.
//
// A change shows only on a field the table has now ($5, the live fields'
// ids): its cell (field = the field's id), its links ('#links:' and the id),
// or a whole row made, deleted or brought back (field ''). A move
// ('#position') and a column's own change ('#column') show nowhere, and a
// field in the trash shows nothing until it's brought back, as a row's
// history leaves it out.

// changeSince is the seen point, as a one-row CTE named since ($1 table, $2
// person, $3 window in seconds).
const changeSince = `since AS (
	SELECT GREATEST(
		COALESCE((SELECT seen_at FROM data_table_change_seen WHERE table_id = $1 AND user_id = $2), '-infinity'::timestamptz),
		NOW() - make_interval(secs => $3::int)) AS at
)`

// changeShown is a change to a field the table has now ($5), or to a whole
// row: c is data_table_changes.
const changeShown = `(c.field = '' OR c.field = ANY($5::text[]) OR (left(c.field, 7) = '#links:' AND substr(c.field, 8) = ANY($5::text[])))`

// ChangesUnseenSQL is a page of the changes made since the seen point by the
// kinds that are marked ($4), newest first: one row a change, with its change
// set's who, how and when, and the seen point. $6 is the page's size; $7 and
// $8 the last change of the page before (its change set and seq), or NULLs
// for the first page. The table's change sets after the point come from
// idx_data_table_change_sets_table_at, their changes from the changes' key.
// A cursor of another table's change set finds no time and reads nothing.
const ChangesUnseenSQL = `WITH ` + changeSince + `, cursor AS (
	SELECT at FROM data_table_change_sets WHERE id = $7::uuid AND table_id = $1
)
SELECT s.id, s.actor, s.actor_kind, s.kind, s.at, c.seq, c.row_id, c.field, c.before, c.after
FROM since
JOIN data_table_change_sets s ON s.table_id = $1 AND s.at > since.at
JOIN data_table_changes c ON c.change_set = s.id
WHERE s.actor_kind = ANY($4::text[]) AND ` + changeShown + `
	AND ($7::uuid IS NULL OR (s.at, s.id, c.seq) < ((SELECT at FROM cursor), $7::uuid, $8::int))
ORDER BY s.at DESC, s.id DESC, c.seq DESC
LIMIT $6`

// ChangesUnseenCountSQL is the seen point and how many changes ChangesUnseenSQL
// would list ($1-$5 as it), counted no further than $6: always one row.
const ChangesUnseenCountSQL = `WITH ` + changeSince + `
SELECT since.at, (SELECT count(*) FROM (
	SELECT 1 FROM data_table_change_sets s
	JOIN data_table_changes c ON c.change_set = s.id
	WHERE s.table_id = $1 AND s.at > since.at AND s.actor_kind = ANY($4::text[]) AND ` + changeShown + `
	LIMIT $6) n)
FROM since`

// ChangeMarksSQL is the cells to mark among rows $6 (the rows a page shows):
// each cell's (row, field) latest change since the seen point, kept when it
// was made by a kind that is marked ($4), so a person's own edit after an
// agent's clears the mark. One statement for the rows, on
// idx_data_table_changes_row (row_id, at): a change is stored at its change
// set's time or later. A whole row's change marks the row (field ”).
const ChangeMarksSQL = `WITH ` + changeSince + `
SELECT m.row_id, m.field, m.actor, m.actor_kind, m.at FROM (
	SELECT DISTINCT ON (c.row_id, c.field) c.row_id, c.field, s.actor, s.actor_kind, s.at
	FROM since
	JOIN data_table_changes c ON c.row_id = ANY($6::uuid[]) AND c.table_id = $1 AND c.at > since.at
	JOIN data_table_change_sets s ON s.id = c.change_set AND s.at > since.at
	WHERE ` + changeShown + `
	ORDER BY c.row_id, c.field, s.at DESC, s.id DESC, c.seq DESC
) m
WHERE m.actor_kind = ANY($4::text[])`

// ChangesSeenSQL moves person $2's seen point on table $1 to the time of
// change set $3, the newest change the person was shown (MAIN R2, 6 Dec: not
// the moment they clicked, so a change made after the list was read stays
// marked), never past now and never back: a point already later stays. A
// change set of another table, or none, finds no row and moves nothing. It
// answers the point as it is, or no row.
const ChangesSeenSQL = `INSERT INTO data_table_change_seen (table_id, user_id, seen_at)
SELECT $1, $2, LEAST(NOW(), s.at) FROM data_table_change_sets s WHERE s.id = $3 AND s.table_id = $1
ON CONFLICT (table_id, user_id) DO UPDATE SET seen_at = GREATEST(data_table_change_seen.seen_at, EXCLUDED.seen_at)
RETURNING seen_at`
