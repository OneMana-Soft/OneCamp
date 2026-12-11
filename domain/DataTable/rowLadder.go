package tableDomain

import "fmt"

// RowLadderSQL is the id of every every-th row of table $1's live rows that
// meet where, in order (a view's order, as the one query sorts it): the
// rungs a jump walks from (business/RowQuery ladder.go), read by
// models/postgres/DataTable QueryRowLadder. joins, where and order are the
// one query's own compiled text (business/RowQuery compile.go), and where's
// arguments follow $1.
func RowLadderSQL(joins, where, order string, every int) string {
	return fmt.Sprintf(`SELECT id FROM (SELECT r.id, row_number() OVER (%s) AS rn FROM data_table_rows r %s
		WHERE r.table_id = $1 AND r.deleted_at IS NULL AND (%s)) s WHERE rn %% %d = 0 ORDER BY rn`, order, joins, where, max(every, 1))
}
