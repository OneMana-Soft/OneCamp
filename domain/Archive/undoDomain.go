// Package domain is the Archive's query text that models/postgres/Archive
// runs (helpers layeringGuard: query text in domain, run in models).
package domain

import "fmt"

// RestoreDeletedBetween is the statement that brings back those of the rows
// $1 of table, marked live by set, whose deletion time falls from $2 to $3,
// both included: what an archive run of that window holds deleted still. It
// answers how many of the others are deleted, at another time: restored and
// deleted again since, by a later run or by hand, they stay deleted. Its count
// reads the rows as they were before its update, and takes none the update
// brings back. The primary key finds them.
func RestoreDeletedBetween(table, set string) string {
	return fmt.Sprintf(`
		WITH back AS (
			UPDATE %[1]s SET %[2]s WHERE id = ANY($1::uuid[]) AND deleted_at BETWEEN $2 AND $3 RETURNING id
		)
		SELECT count(*) FROM %[1]s WHERE id = ANY($1::uuid[]) AND deleted_at NOT BETWEEN $2 AND $3`, table, set)
}
