package business

// CODE-REVIEWER-885 (AT17 R1) proofs: search finds a table for exactly who
// opens it (canView), base included. Pure.

import (
	"testing"

	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// finds is whether a's search finds t's entry by its reach (public, or its
// one finder), as GlobalSearch's tableReach filter reads it, admins aside.
func finds(t *model.DataTable, a Actor) bool {
	e := tableSearchEntryOf(t)
	return e.TablePublic || (e.CreatedBy != "" && e.CreatedBy == a.UserID.String())
}

func TestR885SearchFindsATableForWhoOpensIt(t *testing.T) {
	owner, maker, member := uuid.New(), uuid.New(), uuid.New()
	cases := []struct {
		name string
		t    *model.DataTable
	}{
		{"workspace table by another, in the owner's closed base", &model.DataTable{Id: uuid.New(), Name: "Budget", Visibility: model.VisibilityWorkspace, CreatedBy: maker, BaseClosed: true, BaseOwner: owner}},
		{"workspace table by the owner, in their closed base", &model.DataTable{Id: uuid.New(), Name: "Plan", Visibility: model.VisibilityWorkspace, CreatedBy: owner, BaseClosed: true, BaseOwner: owner}},
		{"private table by another, in the owner's closed base", &model.DataTable{Id: uuid.New(), Name: "Notes", Visibility: model.VisibilityPrivate, CreatedBy: maker, BaseClosed: true, BaseOwner: owner}},
		{"workspace table in an open base", &model.DataTable{Id: uuid.New(), Name: "Open", Visibility: model.VisibilityWorkspace, CreatedBy: maker}},
		{"private table in an open base", &model.DataTable{Id: uuid.New(), Name: "Mine", Visibility: model.VisibilityPrivate, CreatedBy: maker}},
	}
	for _, c := range cases {
		for _, who := range []uuid.UUID{owner, maker, member} {
			a := Actor{UserID: who}
			if got, want := finds(c.t, a), canView(c.t, a); got != want {
				t.Errorf("%s: %s finds it %v, opens it %v", c.name, map[uuid.UUID]string{owner: "base owner", maker: "maker", member: "member"}[who], got, want)
			}
		}
		// Its rows' entries reach exactly as the table's.
		r := rowSearchEntryOf(c.t, nil, &model.Row{Id: uuid.New()}, "")
		e := tableSearchEntryOf(c.t)
		if r.TablePublic != e.TablePublic || r.TableCreatedBy != e.CreatedBy {
			t.Errorf("%s: a row's reach (public %v, by %q) isn't its table's (public %v, by %q)", c.name, r.TablePublic, r.TableCreatedBy, e.TablePublic, e.CreatedBy)
		}
	}
}
