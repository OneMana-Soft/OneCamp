package models

// A table's edit rules (migration 618; the rule is business/DataTable
// editRules.go): who edits its rows, and who edits each locked column. The
// statements are tableDomain's; a write's reads run in the write's own
// transaction, handed to its Committing.

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// Who edits a table's rows (EditRules.RowsBy).
const (
	// RowsByAnyone is whoever edits the table's rows, any of them.
	RowsByAnyone = "anyone"
	// RowsByOwner is a row's own: whoever added it, and the people in its
	// assignee column.
	RowsByOwner = "owner_or_assignee"
)

// EditRules is a table's edit rules. Columns names, for each locked column by
// its field's id, the members who edit it besides the table's owner and
// admins (none: only they do).
type EditRules struct {
	RowsBy        string                 `json:"rows_by"`
	AssigneeField *uuid.UUID             `json:"assignee_field,omitempty"`
	Columns       map[string][]uuid.UUID `json:"columns"`
}

// NoEditRules is a table's rules before anyone sets them: every row and
// column to whoever edits its rows.
func NoEditRules() EditRules {
	return EditRules{RowsBy: RowsByAnyone, Columns: map[string][]uuid.UUID{}}
}

// Empty is rules that rule nothing.
func (r *EditRules) Empty() bool {
	return r == nil || (r.RowsBy != RowsByOwner && len(r.Columns) == 0)
}

// Same is whether r and o rule the same: the people named for a column in
// any order.
func (r EditRules) Same(o EditRules) bool {
	if r.RowsBy != o.RowsBy || (r.AssigneeField == nil) != (o.AssigneeField == nil) ||
		(r.AssigneeField != nil && *r.AssigneeField != *o.AssigneeField) || len(r.Columns) != len(o.Columns) {
		return false
	}
	for f, ids := range r.Columns {
		other, ok := o.Columns[f]
		if !ok || len(other) != len(ids) {
			return false
		}
		a, b := slices.Clone(ids), slices.Clone(other)
		cmp := func(x, y uuid.UUID) int { return slices.Compare(x[:], y[:]) }
		slices.SortFunc(a, cmp)
		slices.SortFunc(b, cmp)
		if !slices.Equal(a, b) {
			return false
		}
	}
	return true
}

// tableRules is one table's rules, as EditRulesSQL reads them.
type tableRules struct {
	table uuid.UUID
	rules EditRules
}

func scanEditRules(r pgexec.Row) (tableRules, error) {
	t := tableRules{rules: NoEditRules()}
	e := &t.rules
	var field uuid.NullUUID
	var columns []byte
	if err := r.Scan(&t.table, &e.RowsBy, &field, &columns); err != nil {
		return t, err
	}
	if field.Valid {
		f := field.UUID
		e.AssigneeField = &f
	}
	if err := json.Unmarshal(columns, &e.Columns); err != nil {
		return t, err
	}
	if e.Columns == nil {
		e.Columns = map[string][]uuid.UUID{}
	}
	return t, nil
}

// EditRulesOf is table's rules, nil for none: one read by its key.
func EditRulesOf(ctx context.Context, table uuid.UUID) (*EditRules, error) {
	got, err := EditRulesOfTables(ctx, nil, []uuid.UUID{table})
	return got[table], err
}

// EditRulesOfTables is, in a write's transaction (a nil tx reads on the
// pool, or in the transaction ctx carries), the rules of each of tables that
// has any, by table: one read by their keys (= ANY), however many tables.
func EditRulesOfTables(ctx context.Context, tx *sql.Tx, tables []uuid.UUID) (map[uuid.UUID]*EditRules, error) {
	out := make(map[uuid.UUID]*EditRules, len(tables))
	if len(tables) == 0 {
		return out, nil
	}
	got, err := pgexec.Query(pgexec.WithTx(ctx, tx), tableDomain.EditRulesSQL, scanEditRules, tables)
	if err != nil {
		return nil, err
	}
	for i := range got {
		out[got[i].table] = &got[i].rules
	}
	return out, nil
}

// RowOwner is who a row rule leaves a row to: whoever added it, and its cell
// in the assignee column (JSON as stored; nil for none).
type RowOwner struct {
	CreatedBy *uuid.UUID
	Assignee  json.RawMessage
}

// RowsAsked is the rows of Table whose owners a row rule asks about, and the
// table's assignee column (nil for none).
type RowsAsked struct {
	Table    uuid.UUID
	Rows     []uuid.UUID
	Assignee *uuid.UUID
}

// RowOwnersOfTables is, in a write's transaction (a nil tx reads on the
// pool, as an AI fill asks before it writes), by table, each of the rows
// asked of it that is there (deleted or not) with who added it and its cell
// in that table's assignee column: one read, however many rows of however
// many tables.
func RowOwnersOfTables(ctx context.Context, tx *sql.Tx, asked []RowsAsked) (map[uuid.UUID]map[uuid.UUID]RowOwner, error) {
	out := make(map[uuid.UUID]map[uuid.UUID]RowOwner, len(asked))
	var ids, tables []uuid.UUID
	var fields []string
	for _, a := range asked {
		field := ""
		if a.Assignee != nil {
			field = a.Assignee.String()
		}
		out[a.Table] = make(map[uuid.UUID]RowOwner, len(a.Rows))
		for _, row := range a.Rows {
			ids, tables, fields = append(ids, row), append(tables, a.Table), append(fields, field)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	type owned struct {
		table, id uuid.UUID
		owner     RowOwner
	}
	got, err := pgexec.Query(pgexec.WithTx(ctx, tx), tableDomain.RowOwnersSQL, func(r pgexec.Row) (owned, error) {
		var o owned
		var by uuid.NullUUID
		var cell []byte
		if err := r.Scan(&o.table, &o.id, &by, &cell); err != nil {
			return o, err
		}
		if by.Valid {
			b := by.UUID
			o.owner.CreatedBy = &b
		}
		if len(cell) > 0 {
			o.owner.Assignee = cell
		}
		return o, nil
	}, ids, tables, fields)
	if err != nil {
		return nil, err
	}
	for _, o := range got {
		out[o.table][o.id] = o.owner
	}
	return out, nil
}

// SetEditRules makes table's rules after, by by, in one transaction that
// locks the table's row FOR NO KEY UPDATE (tableDomain.EditRulesLockSQL). It
// returns the rules before, and whether they changed; record, when they did,
// writes the change down before the transaction commits, and its error rolls
// the change back. A table that's gone is ErrTableGone.
func SetEditRules(ctx context.Context, table, by uuid.UUID, after EditRules, record func(before, after EditRules) error) (before EditRules, changed bool, err error) {
	err = pgexec.InTx(ctx, func(ctx context.Context) error {
		_, found, err := pgexec.QueryOne(ctx, tableDomain.EditRulesLockSQL, scanOne, table)
		if err != nil {
			return err
		}
		if !found {
			return ErrTableGone
		}
		was, err := EditRulesOf(ctx, table)
		if err != nil {
			return err
		}
		before = NoEditRules()
		if was != nil {
			before = *was
		}
		if before.Same(after) {
			return nil
		}
		columns := after.Columns
		if columns == nil {
			columns = map[string][]uuid.UUID{}
		}
		blob, err := json.Marshal(columns)
		if err != nil {
			return err
		}
		if _, err := pgexec.Exec(ctx, tableDomain.SetEditRulesSQL, table, after.RowsBy, after.AssigneeField, string(blob), by); err != nil {
			return err
		}
		changed = true
		return record(before, after)
	})
	return before, changed, err
}

// CreatedCells is a row made by a WholeRow change: its cells by field id, as
// it was made. Nil for any other change.
func (c Change) CreatedCells() map[string]json.RawMessage {
	if c.RowEvent() != RowCreated {
		return nil
	}
	var made wholeRow
	if json.Unmarshal(c.After, &made) != nil {
		return nil
	}
	var cells map[string]json.RawMessage
	_ = json.Unmarshal(made.Values, &cells)
	return cells
}
