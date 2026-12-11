package business

import (
	"context"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// A table names itself only to who may open it (chat B16's tabs, chips and
// ReadableTitles read it so): by its name and icon when they may, gone once
// deleted, and nothing at all otherwise.
func TestATableNamesItselfOnlyToWhoMayOpenIt(t *testing.T) {
	icon := "📊"
	budget := &model.DataTable{Name: "Launch budget", Icon: &icon}
	e, ok := tableEntity(budget, accessBusiness.Decision{Level: accessBusiness.LevelView})
	if !ok || e.Access != entityLinkBusiness.AccessOK || e.Title != "Launch budget" || e.Data["icon"] != icon {
		t.Fatalf("a reader: %+v %v", e, ok)
	}
	if e, ok := tableEntity(budget, accessBusiness.Decision{}); ok || e.Title != "" {
		t.Fatalf("someone who can't open it: %+v %v, want nothing", e, ok)
	}
	now := time.Now()
	gone := &model.DataTable{Name: "Old budget", DeletedAt: &now}
	if e, ok := tableEntity(gone, accessBusiness.Decision{Level: accessBusiness.LevelFull}); !ok || e.Access != entityLinkBusiness.AccessGone || e.Title != "" {
		t.Fatalf("deleted: %+v %v", e, ok)
	}
}

// A row (a form's answer among them) names itself only to who may open it,
// as the Access Resolver's "table_row" decides, every row in one call: by its
// title and its table's name when they may, gone once in the trash (to those
// who could open it) or deleted, and nothing at all otherwise.
func TestARowNamesItselfOnlyToWhoMayOpenIt(t *testing.T) {
	open, trashed, hidden, deleted := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	table := uuid.New()
	calls := 0
	keep := rowDecides
	keepNames := rowEntityNames
	t.Cleanup(func() { rowDecides, rowEntityNames = keep, keepNames })
	rowDecides = func(_ context.Context, _ accessBusiness.Subject, res []accessBusiness.Resource) (map[accessBusiness.Resource]accessBusiness.Decision, error) {
		calls++
		out := map[accessBusiness.Resource]accessBusiness.Decision{}
		for _, r := range res {
			if r.Kind != tableAccess.KindTableRow {
				t.Errorf("decided as %q", r.Kind)
			}
			switch r.UUID {
			case open.String(), deleted.String():
				out[r] = accessBusiness.Decision{Level: accessBusiness.LevelView}
			case trashed.String():
				out[r] = accessBusiness.Decision{Was: accessBusiness.LevelView}
			}
		}
		return out, nil
	}
	rowEntityNames = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]RowTitle, error) {
		out := map[uuid.UUID]RowTitle{}
		for _, id := range ids {
			if id == hidden || id == trashed {
				t.Errorf("named %s, which they can't open", id)
			}
			out[id] = RowTitle{Table: table, TableName: "Beta sign-ups", Title: "Acme's answer", Deleted: id == deleted}
		}
		return out, nil
	}
	got, err := readRowEntities(context.Background(), accessBusiness.Subject{UserUUID: uuid.NewString()},
		[]string{open.String(), trashed.String(), hidden.String(), deleted.String(), "not a row"})
	if err != nil || calls != 1 {
		t.Fatalf("%v, %d decisions", err, calls)
	}
	if e := got[open.String()]; e.Access != entityLinkBusiness.AccessOK || e.Title != "Acme's answer" || e.Data["table_name"] != "Beta sign-ups" || e.Data["table_id"] != table.String() {
		t.Errorf("a row they may open: %+v", e)
	}
	for _, gone := range []uuid.UUID{trashed, deleted} {
		if e := got[gone.String()]; e.Access != entityLinkBusiness.AccessGone || e.Title != "" {
			t.Errorf("a row in the trash: %+v", e)
		}
	}
	if e, ok := got[hidden.String()]; ok {
		t.Errorf("a row they can't open: %+v", e)
	}
}
