package tableDomain

// Putting rows back from the row ledger (business/DataTable putBack.go): the
// reads that find what a table or a row held at a point, and the writes that
// put it back, each one statement however many rows a batch holds. A table's
// changes after a time are found through its change sets by time
// (idx_data_table_change_sets_table_at, migration 616), then the changes of
// each by their key.
//
// The count and the read reach a set's changes through CROSS JOIN LATERAL
// (... WHERE c.change_set = s.id ... OFFSET 0): OFFSET 0 keeps the planner
// from pulling the subquery up into a plain join, so each set is one lookup
// on data_table_changes' key (change_set, seq) and no plan can hash-join a
// scan of every table's changes instead. A plain join did, custom and
// generic, once the ledger held 1.5M changes: 83-122 ms of a read that
// returns 20,000, growing with the whole ledger (CR-576 FIX-1).

// putBackSetsWhere and putBackSetsOrder are the sets' table, time and order,
// one text that PutBackCountSQL and PutBackChangesSQL both put together from
// (Go constant concatenation), so the read can never take a form the count
// doesn't: PutBackCountSQL's comment says why it is ANY of one and the order
// (table_id, at) (CR-590 FIX-1). They are two pieces because the read's
// EXISTS sits between its WHERE and its ORDER BY.
const (
	putBackSetsWhere = `WHERE s.table_id = ANY(ARRAY[$1]::uuid[]) AND s.at > $2`
	putBackSetsOrder = `ORDER BY s.table_id, s.at LIMIT $3`
)

// PutBackCountSQL counts what changed in table $1 after $2, bounded: the
// changes to its rows (cells, whole rows, places and links; never a
// column's) up to $3, earliest first, and the rows among those up to $4. A
// table put back asks it first, so one past either cap is refused before
// anything more is read.
//
// Earliest first is the order the (table_id, at) index hands a table's sets
// in, so every plan, the generic one a cached prepared statement may keep
// too, reads that index as a range the LIMIT ends at $3. Without it the
// generic plan read every table's change sets (a Seq Scan, 166-182 ms at
// 750,000 sets, growing with the whole ledger). It isn't a total order (a
// set's changes share its time), and a total one would sort every change
// since $2 before the LIMIT on Postgres 12: the business checks the changes'
// cap first instead, and at or under it the CTE holds every change, so the
// rows count is exact under any plan.
//
// The table is table_id = ANY(ARRAY[$1]) and the order (table_id, at), so
// that only the (table_id, at) index hands the order, priced by at > $2 too.
// Not table_id = $1: the planner drops a constant table_id from the order,
// and the ledger's index by time alone (idx_data_table_change_sets_at) then
// hands it as well. When another table wrote most of the ledger since $2,
// the planner overestimates this table's sets and walks that index through
// every table's sets (CR-576 FIX-3; run 1's generic count, 473-1002 ms). Not
// a range of one (table_id >= $1 AND <= $1): Postgres prices an index's
// bounds only up to its first column without an equality, so at > $2 never
// bounded the (table_id, at) index, and the time index won on a small ledger
// (the V-1429 plan test, 24 Nov). ANY of one counts as an equality there but
// not in the order, and on the index's first column keeps the scan in order.
const PutBackCountSQL = `WITH ch AS (
		SELECT c.row_id FROM data_table_change_sets s CROSS JOIN LATERAL (
			SELECT c.row_id FROM data_table_changes c WHERE c.change_set = s.id AND c.field <> '#column' OFFSET 0
		) c
		` + putBackSetsWhere + ` ` + putBackSetsOrder + `
	)
	SELECT (SELECT COUNT(*) FROM ch), (SELECT COUNT(*) FROM (SELECT DISTINCT row_id FROM ch LIMIT $4) r)`

// PutBackChangesSQL is every change to table $1's rows after $2, earliest
// first (its change set's time, the set, its place in the set), at most $3.
//
// It takes the table's sets from the (table_id, at) index, earliest first
// (the count's table and order, for the count's reasons), and stops at $3
// sets that change a row. EXISTS keeps a set of column
// changes alone from using up that bound, and its OFFSET 0 keeps it a lookup
// on each set's key, never a join over every table's changes. Without the
// stop, the planner overestimated the table's sets whenever another table
// wrote most of the ledger since $2, and took every table's sets in a Seq
// Scan (run 1: 346,494 expected where there were 10,000, 423-538 ms; CR-576
// FIX-3). The bound cuts nothing the put back keeps. The count runs first,
// so fewer than $3 changes (and so sets) are since $2. If writes land in
// between, $3 sets hold at least $3 changes, which the business refuses.
// The outer ORDER BY gives the total order.
const PutBackChangesSQL = `SELECT c.row_id, c.field, c.before, c.after
	FROM (
		SELECT s.id, s.at FROM data_table_change_sets s
		` + putBackSetsWhere + `
			AND EXISTS (SELECT 1 FROM data_table_changes x WHERE x.change_set = s.id AND x.field <> '#column' OFFSET 0)
		` + putBackSetsOrder + `
	) s CROSS JOIN LATERAL (
		SELECT c.row_id, c.field, c.before, c.after, c.seq FROM data_table_changes c
		WHERE c.change_set = s.id AND c.field <> '#column' OFFSET 0
	) c
	ORDER BY s.at, s.id, c.seq LIMIT $3`

// PutBackRowChangesSQL is row $2's changes in table $1 from change set $3 on,
// earliest first, each saying whether it is $3's own: at most $4. The row's
// history index (row_id, at) finds them.
const PutBackRowChangesSQL = `WITH x AS (SELECT id, at FROM data_table_change_sets WHERE id = $3 AND table_id = $1)
	SELECT c.change_set = x.id, c.field, c.before, c.after
	FROM x, data_table_changes c JOIN data_table_change_sets s ON s.id = c.change_set
	WHERE c.row_id = $2 AND c.at >= x.at AND s.table_id = $1 AND (s.at, s.id) >= (x.at, x.id) AND c.field <> '#column'
	ORDER BY s.at, s.id, c.seq LIMIT $4`

// PutBackRowsNowSQL is table $1's rows $2 as they are now: their cells,
// whether each is in the trash, and its place. A preview compares a put
// back with it.
const PutBackRowsNowSQL = `SELECT id, values, deleted_at IS NOT NULL, COALESCE(position_key, '')
	FROM data_table_rows WHERE table_id = $1 AND id = ANY($2)`

// PutBackCellsSQL sets the cells $3[i] names (a JSON object, null for no
// cell) in table $1's live row $2[i], whatever it holds now, in id order,
// marking the AI columns among $5 whose cell it changes as a person's ($6 is
// the key that keeps them). A row it would leave as it is, or whose cells
// would come to over $7 bytes, isn't written. It gives back each row written
// with its cells before and after; $4 wrote them.
const PutBackCellsSQL = `WITH p AS (
		SELECT * FROM unnest($2::uuid[], $3::text[]) AS p(id, cells)
	), c AS (
		SELECT r.id, r.values AS old FROM data_table_rows r
		WHERE r.table_id = $1 AND r.deleted_at IS NULL AND r.id IN (SELECT id FROM p)
		ORDER BY r.id FOR UPDATE
	), n AS (
		SELECT c.id, c.old,
			(c.old - ARRAY(SELECT e.k FROM jsonb_each(p.cells::jsonb) AS e(k, v) WHERE jsonb_typeof(e.v) = 'null'))
			|| COALESCE((SELECT jsonb_object_agg(e.k, e.v) FROM jsonb_each(p.cells::jsonb) AS e(k, v) WHERE jsonb_typeof(e.v) <> 'null'), '{}'::jsonb) AS cells,
			COALESCE(c.old -> $6::text, '[]'::jsonb) AS kept
		FROM c JOIN p ON p.id = c.id
	), m AS (
		SELECT id, old, cells, kept || COALESCE((SELECT jsonb_agg(f) FROM unnest($5::text[]) f
			WHERE (cells -> f) IS DISTINCT FROM (old -> f) AND NOT kept ? f), '[]'::jsonb) AS kept
		FROM n WHERE cells IS DISTINCT FROM old
	)
	UPDATE data_table_rows r SET
		values = CASE WHEN jsonb_array_length(m.kept) = 0 THEN m.cells - $6::text
			ELSE m.cells || jsonb_build_object($6::text, m.kept) END,
		version = r.version + 1, updated_by = $4, updated_at = NOW()
	FROM m WHERE r.id = m.id AND octet_length(m.cells::text) <= $7
	RETURNING r.id, m.old, r.values`

// PutBackKeysSQL gives table $1's live rows $2[i] the places $3[i], each only
// where it isn't there already, in id order, and gives back each row moved
// with its place before (” for none) and after; $4 moved them.
const PutBackKeysSQL = `WITH p AS (
		SELECT * FROM unnest($2::uuid[], $3::text[]) AS p(id, key)
	), l AS (
		SELECT r.id, r.position_key AS was FROM data_table_rows r JOIN p ON p.id = r.id
		WHERE r.table_id = $1 AND r.deleted_at IS NULL AND r.position_key IS DISTINCT FROM p.key
		ORDER BY r.id FOR UPDATE OF r
	)
	UPDATE data_table_rows r SET position_key = p.key, version = r.version + 1, updated_by = $4, updated_at = NOW()
	FROM p JOIN l ON l.id = p.id WHERE r.id = p.id
	RETURNING r.id, COALESCE(l.was, ''), p.key`
