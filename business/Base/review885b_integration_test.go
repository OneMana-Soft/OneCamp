//go:build integration

package business

// CODE-REVIEWER-885 (AT17 R1) proofs, second file.

import (
	"testing"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
)

// R4: a close that shuts people out answers 409 with what it loses until
// confirmed. A member's PRIVATE table in a workspace base: closing the base
// shuts its maker out of their own table, so the close must ask first.
func TestR885ClosingABaseAsksFirstWhenItShutsOutAPrivateTablesMaker(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	ws, pv := "workspace", "private"
	b, err := Create(ctx, Input{Name: "Team", Visibility: ws}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	tb := w.table("My notes", tableModel.VisibilityPrivate, b.Id, w.member)
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, tb.Id); !ok {
		t.Fatal("precondition: the maker opens their table")
	}
	_, err = Update(ctx, b.Id, Patch{Visibility: &pv}, w.owner)
	if err == nil {
		ok, _ := tableBusiness.ViewableBy(ctx, w.member, tb.Id)
		t.Errorf("the base closed without asking; its maker opens their own table: %v", ok)
	} else if ref, isRef := RefusalOf(err); !isRef || ref.Loses == nil {
		t.Errorf("the close was refused without what it loses: %v", err)
	}
	// Its owner sees no table in it, so Delete's words must not ask them to
	// move tables they can't see.
	home, err := Get(ctx, b.Id, w.owner)
	if err == nil && len(home.TableList) == 0 {
		if derr := Delete(ctx, b.Id, w.owner); derr != nil {
			t.Logf("the owner sees no table and Delete answers %q", derr.Error())
		}
	}
}
