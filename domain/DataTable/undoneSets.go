package tableDomain

// An undone change set takes no more (models/postgres/DataTable ErrUndone):
// a column's fill or a write's autofill adds its changes to its change set
// as they come, turn by turn, and the undo of it, or of the write that made
// the autofill's rows (MarkUndoneSQL), stops it. The mark is read in the
// statement a turn reads or writes through, never in a read of its own.

// AppendToChangeSetSQL counts a write's changes into change set $1 of table
// $4 while it isn't undone: $2 more rows, and the fields $3 it doesn't name
// yet, after those it names, each once; it returns when the set was made.
// No row is a change set undone (or none): the write rolls back with it. It
// locks the set as the undo's mark does, so a write and the undo take
// turns, and one that waited for the undo reads the mark the undo left.
const AppendToChangeSetSQL = `UPDATE data_table_change_sets SET rows = rows + $2,
	fields = (SELECT COALESCE(array_agg(u.f ORDER BY u.o), '{}') FROM (
		SELECT f, MIN(o) AS o FROM unnest(fields || $3::text[]) WITH ORDINALITY AS a(f, o) GROUP BY f) u)
	WHERE id = $1 AND table_id = $4 AND undone_by IS NULL RETURNING at`

// RowToRefillSQL is live row $1 of table $2 unless change set $3 (NULL:
// none) was undone: the row a turn of a write's autofill fills into $3, read
// with the mark, so a turn queued before the undo reads no row and asks no
// model. Its columns are the model's rowColumns, in their order.
const RowToRefillSQL = `SELECT id, table_id, values, position, row_no, created_by, created_at, updated_at, deleted_at, version, position_key, updated_by, deleted_by
	FROM data_table_rows WHERE id = $1 AND table_id = $2 AND deleted_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM data_table_change_sets WHERE id = $3 AND undone_by IS NOT NULL)`
