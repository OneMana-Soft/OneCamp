package models

import (
	"context"

	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// TablesByIDs is the tables among ids, deleted ones too (their DeletedAt
// says so), in no particular order: what a decision about many tables reads
// at once, in the transaction ctx carries (pgexec.WithTx), else on the pool.
// The ids go to pgx as they are (CellsOfMany says why).
func TablesByIDs(ctx context.Context, ids []uuid.UUID) ([]*DataTable, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return pgexec.Query(ctx, `SELECT `+tableColumns+` FROM data_tables WHERE id = ANY($1)`,
		func(r pgexec.Row) (*DataTable, error) { return scanTable(r) }, ids)
}

// FieldsOfTables is the live fields of the tables among ids, by table, each
// table's in ListFields' order, in one read.
func FieldsOfTables(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID][]*Field, error) {
	out := map[uuid.UUID][]*Field{}
	if len(ids) == 0 {
		return out, nil
	}
	fields, err := pgexec.Query(ctx, `SELECT `+fieldColumns+` FROM data_table_fields
		WHERE table_id = ANY($1) AND deleted_at IS NULL ORDER BY table_id, position ASC, created_at ASC`,
		func(r pgexec.Row) (*Field, error) { return scanField(r) }, ids)
	for _, f := range fields {
		out[f.TableId] = append(out[f.TableId], f)
	}
	return out, err
}

// CountRowsOfTables is how many live rows the tables among ids hold together,
// counting at most limit+1, so a count past limit says it is, in one read.
func CountRowsOfTables(ctx context.Context, ids []uuid.UUID, limit int) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	return pgexec.Scalar[int](ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM data_table_rows
		WHERE table_id = ANY($1) AND deleted_at IS NULL LIMIT $2) n`, ids, limit+1)
}
