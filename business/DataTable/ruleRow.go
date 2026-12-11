package business

// A row as a table's rule reads it (business/Workflow rowTrigger.go): as the
// rule's owner, every run, so an owner who can't open the table any more
// reads nothing and the rule stops.

import (
	"context"

	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// RowAs is one of a table's rows read as actor, with its title as its links
// name it: forbidden or not found (IsForbidden, IsNotFound) for a table actor
// can't open, IsRowNotFound for a row that isn't this table's or is gone.
func RowAs(ctx context.Context, tableID, rowID uuid.UUID, actor Actor) (*model.Row, string, error) {
	if _, err := loadViewable(ctx, tableID, actor); err != nil {
		return nil, "", err
	}
	row, err := model.GetRowByID(ctx, tableID, rowID)
	if err != nil || row == nil || row.TableId != tableID {
		return nil, "", errRowNotFound
	}
	titles, err := RowTitles(ctx, []uuid.UUID{rowID})
	if err != nil {
		return nil, "", err
	}
	return row, titles[rowID].Title, nil
}
