package tableDomain

// What a rows query reads of its table before its window, in one round
// trip: its live fields, its cell index's state, and whether a live row
// waits for its place key. models/postgres/DataTable runs them through
// pgexec (ReadQueryState); the first two also run alone (LiveFields,
// CellIndexState).

// LiveFieldsSQL reads the live fields of the table $1, in its order.
const LiveFieldsSQL = `SELECT id, table_id, name, type, config, position, description, required, default_value, is_primary, created_at, updated_at, deleted_at
	FROM data_table_fields WHERE table_id = $1 AND deleted_at IS NULL ORDER BY position ASC, created_at ASC`

// CellIndexStateSQL reads when the table $1's cell index was made whole
// (NULL while it isn't) and the version that made it so.
const CellIndexStateSQL = `SELECT cell_index_at, cell_index_version FROM data_tables WHERE id = $1`

// HasUnkeyedRowsSQL is whether a live row of the table $1 has no place key
// yet (a row a server from before the keys made; StartLinkUpkeep keys them):
// one lookup of the partial index on data_table_rows (table_id) WHERE
// position_key IS NULL, which is empty almost always.
const HasUnkeyedRowsSQL = `SELECT EXISTS (SELECT 1 FROM data_table_rows
		WHERE table_id = $1 AND position_key IS NULL AND deleted_at IS NULL)`

// LiveTableIDsAfterSQL reads up to $2 live tables' ids after the id $1, in
// id order: global search's pass over every table (business/DataTable
// searchEntries.go), a page at a time.
const LiveTableIDsAfterSQL = `SELECT id FROM data_tables WHERE id > $1 AND deleted_at IS NULL ORDER BY id LIMIT $2`

// SearchRowsAfterSQL reads up to $2 live rows after the id $1, whole, in id
// order, of every table: global search's pass over every row (business/
// DataTable searchEntries.go), a page at a time along the primary key. Its
// columns are the model's rowColumns, in their order.
const SearchRowsAfterSQL = `SELECT id, table_id, values, position, row_no, created_by, created_at, updated_at, deleted_at, version, position_key, updated_by, deleted_by
	FROM data_table_rows WHERE id > $1 AND deleted_at IS NULL ORDER BY id LIMIT $2`

// TableSearchRowsAfterSQL is SearchRowsAfterSQL for table $3's rows alone: a
// table's own change writes its rows' entries again.
const TableSearchRowsAfterSQL = `SELECT id, table_id, values, position, row_no, created_by, created_at, updated_at, deleted_at, version, position_key, updated_by, deleted_by
	FROM data_table_rows WHERE table_id = $3 AND id > $1 AND deleted_at IS NULL ORDER BY id LIMIT $2`

// RowFindSQL is a view's find of one word, ahead of its pattern's parameter
// (business/RowQuery searchSQL): the word is in a row's cells as one
// lower-case text (data_table_row_text, migration 639), which the find's
// trigram index (migration 641) answers. Its text is the same for every
// table and every word, so models/postgres/DataTable plans a read whose
// condition holds it for its own run (rowQueryModel.go plannedForItsFind).
const RowFindSQL = `data_table_row_text(r."values") LIKE `

// FindIndexedSQL is whether the find's trigram index (migration 641) is
// there and valid: a database whose CONCURRENTLY build of it failed has an
// invalid one, and its finds read the rows (business/RowQuery FindIndexed).
const FindIndexedSQL = `SELECT EXISTS (SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = 'idx_table_rows_find' AND i.indisvalid)`
