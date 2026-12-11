package models

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// RowTemplate is a table's named row template (airtable-17, migration 647):
// the cells a new row starts with, by field id, as a row's values hold them.
// Each statement here is one of domain/DataTable rowTemplates.go.
type RowTemplate struct {
	Id        uuid.UUID       `json:"id"`
	TableId   uuid.UUID       `json:"table_id"`
	Name      string          `json:"name"`
	Cells     json.RawMessage `json:"cells"`
	Position  float64         `json:"position"`
	CreatedBy uuid.UUID       `json:"created_by"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// RowTemplateChange is what a change gives of a template: nil keeps each.
// Cells are encoded, as a row's values are stored.
type RowTemplateChange struct {
	Name     *string
	Cells    *string
	Position *float64
}

func scanRowTemplate(r pgexec.Row) (*RowTemplate, error) {
	t := &RowTemplate{}
	var cells []byte
	err := r.Scan(&t.Id, &t.TableId, &t.Name, &cells, &t.Position, &t.CreatedBy, &t.CreatedAt, &t.UpdatedAt)
	t.Cells = cells
	return t, err
}

// RowTemplates is table's live templates in their order, at most limit.
func RowTemplates(ctx context.Context, table uuid.UUID, limit int) ([]*RowTemplate, error) {
	return pgexec.Query(ctx, tableDomain.RowTemplatesSQL, scanRowTemplate, table, limit)
}

// RowTemplateOf is template id of table, live; nil when there is none.
func RowTemplateOf(ctx context.Context, table, id uuid.UUID) (*RowTemplate, error) {
	t, _, err := pgexec.QueryOne(ctx, tableDomain.RowTemplateSQL, scanRowTemplate, id, table)
	return t, err
}

// MakeRowTemplate stores t (cells encoded; position nil for after the others)
// unless its table has max live templates or one of t's name, counted in the
// same statement: the template made, or nil and the live count.
func MakeRowTemplate(ctx context.Context, t RowTemplate, position *float64, max int) (*RowTemplate, int, error) {
	type made struct {
		t *RowTemplate
		n int
	}
	got, _, err := pgexec.QueryOne(ctx, tableDomain.RowTemplateMakeSQL, func(r pgexec.Row) (o made, err error) {
		var id, table, by uuid.NullUUID
		var name sql.NullString
		var cells []byte
		var pos sql.NullFloat64
		var at, changed sql.NullTime
		if err = r.Scan(&id, &table, &name, &cells, &pos, &by, &at, &changed, &o.n); err == nil && id.Valid {
			o.t = &RowTemplate{Id: id.UUID, TableId: table.UUID, Name: name.String, Cells: cells, Position: pos.Float64,
				CreatedBy: by.UUID, CreatedAt: at.Time, UpdatedAt: changed.Time}
		}
		return o, err
	}, t.Id, t.TableId, t.Name, string(t.Cells), position, t.CreatedBy, max)
	return got.t, got.n, err
}

// ChangeRowTemplate changes what c gives of template id of table: the
// template, or nil when there is no such live template.
func ChangeRowTemplate(ctx context.Context, table, id uuid.UUID, c RowTemplateChange) (*RowTemplate, error) {
	t, _, err := pgexec.QueryOne(ctx, tableDomain.RowTemplateChangeSQL, scanRowTemplate, id, table, c.Name, c.Cells, c.Position)
	return t, err
}

// DeleteRowTemplate deletes, softly, template id of table, by whom: the
// template, or nil when there is no such live template.
func DeleteRowTemplate(ctx context.Context, table, id, by uuid.UUID) (*RowTemplate, error) {
	t, _, err := pgexec.QueryOne(ctx, tableDomain.RowTemplateDeleteSQL, scanRowTemplate, id, table, by)
	return t, err
}
