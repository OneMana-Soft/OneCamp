package tableDomain

// Deleting rows from the row ledger's writes (models/postgres/DataTable
// deleteRowsAt): a delete of many rows, an undo of a write that made them
// and a table put back delete each row only at the version they name, in one
// statement however many rows.

// DeleteRowsAtSQL deletes the live rows of table $1 among $2, each only at
// its version in $4 (0: any), as $3, adding one to each version, and returns
// what each held: id, values, place, number and its version now. A row's
// writes in change set $5 count as none: a row the undo of a write made goes
// while the only writes to it since are that write's own autofill (CR-644
// F1), whose every write is one change and one version (WriteAICell writes a
// cell a write). uuid.Nil names none.
//
// The count reads the change set's changes by its key, the primary key
// (change_set, seq), for the rows in $2. It is read as the statement starts:
// the caller locks the rows first (LockLiveRowsSQL) when $5 names a change
// set, so that no write to them lands between the count and the delete.
// Rows are locked in id order, as every write of many rows locks them.
const DeleteRowsAtSQL = `WITH p AS (SELECT * FROM unnest($2::uuid[], $4::bigint[]) AS p(id, want)),
	ai AS (SELECT row_id AS id, COUNT(*) AS n FROM data_table_changes WHERE change_set = $5 AND row_id = ANY($2) GROUP BY row_id),
	l AS (SELECT r.id FROM data_table_rows r JOIN p ON p.id = r.id WHERE r.table_id = $1 AND r.deleted_at IS NULL
		ORDER BY r.id FOR UPDATE OF r)
	UPDATE data_table_rows r SET deleted_at = NOW(), deleted_by = $3, updated_at = NOW(), version = r.version + 1
	FROM p JOIN l ON l.id = p.id LEFT JOIN ai ON ai.id = p.id
	WHERE r.id = p.id AND (p.want = 0 OR r.version = p.want + COALESCE(ai.n, 0))
	RETURNING r.id, r.values, r.position_key, r.row_no, r.version`

// LockLiveRowsSQL locks the live rows of table $1 among $2, in id order: a
// write to them in flight commits first, and a later one waits for the
// locker's transaction.
const LockLiveRowsSQL = `SELECT id FROM data_table_rows WHERE table_id = $1 AND id = ANY($2::uuid[]) AND deleted_at IS NULL
	ORDER BY id FOR UPDATE`

// MarkUndoneSQL marks change set $1 undone by $2, and change set $3 too
// unless it was undone already: the undo of a write that made rows stops
// that write's autofill ($3) with it, so each turn of it still queued is
// refused (ErrUndone) and writes nothing. uuid.Nil for $3 names none.
const MarkUndoneSQL = `UPDATE data_table_change_sets SET undone_by = $2
	WHERE id = $1 OR (id = $3 AND undone_by IS NULL)`
