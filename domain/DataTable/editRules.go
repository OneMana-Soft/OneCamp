package tableDomain

// A table's edit rules (business/DataTable editRules.go, migration 618): one
// row per table, read by its key on every row write, in the write's own
// transaction, and the rows a row rule decides, read once per write.

// EditRulesSQL is the rules of each of tables $1 that has any, by its key:
// who edits its rows, its assignee column and its locked columns. No row is
// no rules. One table's rules, or several tables' at once (a link's two ends,
// the rows of many tables), are one read.
const EditRulesSQL = `SELECT table_id, rows_by, assignee_field, columns FROM data_table_edit_rules WHERE table_id = ANY($1)`

// EditRulesLockSQL starts a change to table $1's rules: it locks the table's
// row FOR NO KEY UPDATE, as a change to who edits it does, so two changes to
// one table's rules run one after the other, each reading what the other
// left, while its rows are still written meanwhile. No row: the table is gone.
const EditRulesLockSQL = `SELECT 1 FROM data_tables WHERE id = $1 AND deleted_at IS NULL FOR NO KEY UPDATE`

// SetEditRulesSQL writes table $1's rules, by $5: one row, made or changed.
const SetEditRulesSQL = `INSERT INTO data_table_edit_rules (table_id, rows_by, assignee_field, columns, changed_by, changed_at)
	VALUES ($1, $2, $3, $4, $5, NOW())
	ON CONFLICT (table_id) DO UPDATE SET rows_by = EXCLUDED.rows_by, assignee_field = EXCLUDED.assignee_field,
		columns = EXCLUDED.columns, changed_by = EXCLUDED.changed_by, changed_at = NOW()`

// RowOwnersSQL is, for each row $1[i] asked of table $2[i] (deleted ones
// too: a restore brings one back), its table, who added it and its cell in
// column $3[i] (that table's assignee column; empty for none, read as
// NULL), by its key: one read, however many rows of however many tables. A row that
// isn't in the table it's asked of isn't one of them.
const RowOwnersSQL = `SELECT r.table_id, r.id, r.created_by, r.values->NULLIF(a.field, '')
	FROM unnest($1::uuid[], $2::uuid[], $3::text[]) AS a(id, table_id, field)
	JOIN data_table_rows r ON r.id = a.id AND r.table_id = a.table_id`
