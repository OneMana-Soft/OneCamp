package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	fieldTypes "github.com/akashc777/OneCamp/business/FieldTypes"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// Record templates (airtable-17, tables B15, migration 647): a table's named
// row templates, each the cells a new row starts with (by field id), in an
// order of their own.
//
// Who may: list and use them, whoever edits the table's rows (loadEditable,
// CreateRow's own rule); make, change and delete them, whoever manages the
// table (canManage: its creator or an admin, in a base that opens to them),
// the actor and AlsoFor's person each (manages). A table someone can't open
// answers as every table route does (403, or 404 for none), and nothing of
// its templates is said. A token acts as its member.
//
// A template's cells are checked as a row write checks them when it is made
// or changed (storedCells: each field's kind, the table's files, a row's
// size; links to rows, formulas and rollups are worked out, so left out), and
// again when a row is made from it: that is CreateRow, as the person using
// it, so a field gone since is left out, an edit rule applies to them, and
// what they give besides is written over the template's.

const (
	// maxRowTemplates is the live templates a table keeps: an abuse bound,
	// counted in the making statement (two at the same moment may each pass
	// by one); listRowTemplates is the most a list reads, room for those.
	maxRowTemplates  = 50
	listRowTemplates = 2 * maxRowTemplates
)

var (
	errRowTemplateNotFound = errors.New("template not found")
	errRowTemplatesFull    = badInput("A table keeps %d row templates at most: delete one you no longer need, then make this one", maxRowTemplates)
	errRowTemplateNamed    = badInput("Another template of this table has that name")
	errRowTemplatesManaged = fmt.Errorf("only who manages the table changes its templates: %w", errForbidden)
)

// IsRowTemplateNotFound is errRowTemplateNotFound: no such template of the
// table, or one deleted already (404).
func IsRowTemplateNotFound(err error) bool { return errors.Is(err, errRowTemplateNotFound) }

// RowTemplateInput is a template as it is made or changed: its name, its
// cells by field id, and its place (left out, a new one goes after the
// others). A change changes what it gives.
type RowTemplateInput struct {
	Name     *string        `json:"name"`
	Cells    map[string]any `json:"cells"`
	Position *float64       `json:"position"`
}

// managedTable loads a table whose templates actor changes: loadEditable's
// answers (one who manages a table edits its rows), then
// errRowTemplatesManaged for one they don't manage.
func managedTable(ctx context.Context, id uuid.UUID, actor Actor) (*model.DataTable, error) {
	t, err := loadEditable(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	if !manages(ctx, t, actor) {
		return nil, errRowTemplatesManaged
	}
	return t, nil
}

// templateCells is a template's cells as a row write stores them, encoded
// (storedCells, without a new row's defaults: those the row gets when it is
// made).
func templateCells(ctx context.Context, t *model.DataTable, cells map[string]any) (string, error) {
	fields, err := model.ListFields(ctx, t.Id)
	if err != nil {
		return "", storeFailed("failed to load fields")
	}
	if cells == nil {
		cells = map[string]any{}
	}
	return storedCells(fields, cells, fieldTypes.Input{Files: filesOf(ctx, t.Id)})
}

// ListRowTemplates is a table's templates in their order, for whoever edits
// its rows.
func ListRowTemplates(ctx context.Context, tableId uuid.UUID, actor Actor) ([]*model.RowTemplate, error) {
	if _, err := loadEditable(ctx, tableId, actor); err != nil {
		return nil, err
	}
	out, err := model.RowTemplates(ctx, tableId, listRowTemplates)
	if err != nil {
		return nil, storeFailed("failed to load the templates")
	}
	return out, nil
}

// CreateRowTemplate makes a template of a table, for whoever manages it.
func CreateRowTemplate(ctx context.Context, tableId uuid.UUID, in RowTemplateInput, actor Actor) (*model.RowTemplate, error) {
	t, err := managedTable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	var name string
	if in.Name != nil {
		name = *in.Name
	}
	if name, err = itemName("template", name); err != nil {
		return nil, err
	}
	cells, err := templateCells(ctx, t, in.Cells)
	if err != nil {
		return nil, err
	}
	made, n, err := model.MakeRowTemplate(ctx, model.RowTemplate{Id: uuid.New(), TableId: tableId, Name: name, Cells: json.RawMessage(cells), CreatedBy: actor.UserID}, in.Position, maxRowTemplates)
	switch {
	case err != nil:
		return nil, storeFailed("failed to make the template")
	case made != nil:
		return made, nil
	case n >= maxRowTemplates:
		return nil, errRowTemplatesFull
	}
	return nil, errRowTemplateNamed
}

// UpdateRowTemplate changes what in gives of a table's template, for whoever
// manages the table.
func UpdateRowTemplate(ctx context.Context, tableId, templateId uuid.UUID, in RowTemplateInput, actor Actor) (*model.RowTemplate, error) {
	t, err := managedTable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	c := model.RowTemplateChange{Position: in.Position}
	if in.Name != nil {
		name, err := itemName("template", *in.Name)
		if err != nil {
			return nil, err
		}
		c.Name = &name
	}
	if in.Cells != nil {
		cells, err := templateCells(ctx, t, in.Cells)
		if err != nil {
			return nil, err
		}
		c.Cells = &cells
	}
	changed, err := model.ChangeRowTemplate(ctx, tableId, templateId, c)
	switch {
	case helpers.IsUniqueViolation(err):
		return nil, errRowTemplateNamed
	case err != nil:
		return nil, storeFailed("failed to change the template")
	case changed == nil:
		return nil, errRowTemplateNotFound
	}
	return changed, nil
}

// DeleteRowTemplate deletes a table's template, softly, for whoever manages
// the table.
func DeleteRowTemplate(ctx context.Context, tableId, templateId uuid.UUID, actor Actor) (*model.RowTemplate, error) {
	if _, err := managedTable(ctx, tableId, actor); err != nil {
		return nil, err
	}
	gone, err := model.DeleteRowTemplate(ctx, tableId, templateId, actor.UserID)
	switch {
	case err != nil:
		return nil, storeFailed("failed to delete the template")
	case gone == nil:
		return nil, errRowTemplateNotFound
	}
	return gone, nil
}

// UseRowTemplate makes a row of a table from one of its templates, for
// whoever edits its rows: CreateRow with the template's cells, and over them
// the cells in gives (its place too), checked as the table is now.
func UseRowTemplate(ctx context.Context, tableId, templateId uuid.UUID, in RowInput, actor Actor) (*Written, error) {
	ctx = asViewer(ctx, actor)
	t, err := loadEditable(ctx, tableId, actor)
	if err != nil {
		return nil, err
	}
	tpl, err := model.RowTemplateOf(ctx, tableId, templateId)
	switch {
	case err != nil:
		return nil, storeFailed("failed to load the template")
	case tpl == nil:
		return nil, errRowTemplateNotFound
	}
	values := map[string]any{}
	if err := json.Unmarshal(tpl.Cells, &values); err != nil {
		return nil, storeFailed("failed to read the template")
	}
	for k, v := range in.Values {
		values[k] = v
	}
	return createRow(ctx, t, RowInput{Values: values, Position: in.Position}, actor)
}
