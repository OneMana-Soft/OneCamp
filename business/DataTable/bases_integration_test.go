//go:build integration

package business

// Bases (airtable-17, migration 644) narrow nothing anyone opens today: every
// table there is lives in the "Tables" base, shown to the workspace at the
// edit level, and every access path to it answers as the day-0 rule (LIVE
// B349: shown to the workspace, or the creator's, or an admin's) did before
// the migration, for a member, an admin, a token (which acts as its member),
// someone who isn't a member, and a guest holding a direct link to the table.
// A table in a NEW private base is closed to the workspace, and a private
// table in a workspace base stays closed to the base's owner.

import (
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/akashc777/OneCamp/helpers"
	baseModel "github.com/akashc777/OneCamp/models/postgres/Base"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	"github.com/google/uuid"
)

// dayZeroOpens is the rule before bases (dataTableBusiness.go canView at
// B349), the answer every path gave.
func dayZeroOpens(t *model.DataTable, a Actor) bool {
	return t.Visibility == model.VisibilityWorkspace || helpers.OwnerOrAdmin(&t.CreatedBy, a.UserID, a.IsAdmin)
}

func dayZeroManages(t *model.DataTable, a Actor) bool {
	return helpers.OwnerOrAdmin(&t.CreatedBy, a.UserID, a.IsAdmin)
}

func TestTheTablesBaseNarrowsNothingOnAnyPath(t *testing.T) {
	t.Setenv("GUEST_ACCESS_ENABLED", "true") // guest links are made only while the workspace lets guests in
	w := newRelationWorld(t)
	ctx := w.ctx
	shown, _ := w.table("Shown to all")
	own, err := CreateTable(ctx, TableInput{Name: "Mine alone", Visibility: model.VisibilityPrivate}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	for _, tb := range []*model.DataTable{shown, own} {
		if tb.BaseID != tableAccess.DefaultBase || tb.BaseClosed || tb.BaseOwner != uuid.Nil {
			t.Fatalf("%s is in base %v (closed %v, owner %v), want the open Tables base", tb.Name, tb.BaseID, tb.BaseClosed, tb.BaseOwner)
		}
	}
	admin := Actor{UserID: uuid.New(), IsAdmin: true}
	actors := map[string]Actor{
		"creator":    w.me,
		"member":     w.member,
		"admin":      admin,
		"token":      {UserID: admin.UserID}, // an admin's token acts as a member (ActorFor)
		"non-member": {UserID: uuid.New()},
		"nobody":     {},
	}
	for name, a := range actors {
		for _, tb := range []*model.DataTable{shown, own} {
			want := dayZeroOpens(tb, a)
			if got, err := ViewableBy(ctx, a, tb.Id); err != nil || got != want {
				t.Errorf("%s on %s: ViewableBy %v (%v), day 0 %v", name, tb.Name, got, err, want)
			}
			if got := CanManage(ctx, tb.Id, a) == nil; got != (want && dayZeroManages(tb, a)) {
				t.Errorf("%s on %s: CanManage %v, day 0 %v", name, tb.Name, got, want && dayZeroManages(tb, a))
			}
			got, err := tableKind{}.DecideMany(ctx, accessBusiness.Subject{UserUUID: a.UserID.String(), Admin: a.IsAdmin}, []string{tb.Id.String()})
			if err != nil {
				t.Fatal(err)
			}
			if opens := got[tb.Id.String()].Level != accessBusiness.LevelNone; opens != want {
				t.Errorf("%s on %s: the Access Resolver opens %v, day 0 %v", name, tb.Name, opens, want)
			}
		}
		if a.UserID == uuid.Nil {
			continue
		}
		listed, err := ListTables(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[uuid.UUID]bool{}
		for _, tb := range listed {
			seen[tb.Id] = true
		}
		for _, tb := range []*model.DataTable{shown, own} {
			if seen[tb.Id] != dayZeroOpens(tb, a) {
				t.Errorf("%s: listed %s %v, day 0 %v", name, tb.Name, seen[tb.Id], dayZeroOpens(tb, a))
			}
		}
	}
	// Search finds them as before: shown to everyone, or by its creator.
	if e := tableSearchEntryOf(shown); !e.TablePublic || e.CreatedBy != w.me.UserID.String() {
		t.Errorf("search entry of a workspace table: public %v by %q", e.TablePublic, e.CreatedBy)
	}
	if e := tableSearchEntryOf(own); e.TablePublic || e.CreatedBy != w.me.UserID.String() {
		t.Errorf("search entry of a private table: public %v by %q", e.TablePublic, e.CreatedBy)
	}
	// A guest holding a direct link to each reads it, as before.
	for _, tb := range []*model.DataTable{shown, own} {
		link, err := guestBusiness.CreateResourceGrant(ctx, w.me.UserID, guestModel.ResourceTable, tb.Id.String(), guestModel.CapabilityView, 0, true)
		if err != nil {
			t.Fatal(err)
		}
		grant, err := guestBusiness.ValidateResourceGrant(ctx, link.Token, guestModel.ResourceTable)
		if err != nil || grant.ResourceID != tb.Id.String() {
			t.Fatalf("the guest's link to %s: %v", tb.Name, err)
		}
		if b, err := GetGuestBundle(ctx, tb.Id); err != nil || b == nil {
			t.Errorf("the guest reads %s: %v", tb.Name, err)
		}
	}
}

// A NEW private base closes a workspace table in it to the workspace, on every
// path; its owner and admins open it. A private table in a workspace base
// stays its creator's: the base's owner doesn't open it.
func TestABaseAndATableNeverOpenEachOther(t *testing.T) {
	w := newRelationWorld(t)
	ctx := w.ctx
	private, err := baseModel.Create(ctx, baseModel.Base{Id: uuid.New(), Name: "Finance", Visibility: tableAccess.BaseVisibilityPrivate,
		GeneralLevel: tableAccess.BaseLevelEdit, CreatedBy: w.me.UserID})
	if err != nil {
		t.Fatal(err)
	}
	inPrivate, err := CreateTable(ctx, TableInput{Name: "Budget", Visibility: model.VisibilityWorkspace, BaseID: private.Id}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	if !inPrivate.BaseClosed || inPrivate.BaseOwner != w.me.UserID {
		t.Fatalf("made in a private base, read as closed %v owner %v", inPrivate.BaseClosed, inPrivate.BaseOwner)
	}
	// The member can't make a table in it either: it isn't there for them.
	if _, err := CreateTable(ctx, TableInput{Name: "Sneak", BaseID: private.Id}, w.member); !IsBaseNotFound(err) {
		t.Errorf("a member made a table in someone's private base: %v", err)
	}
	if ok, _ := ViewableBy(ctx, w.member, inPrivate.Id); ok {
		t.Error("a member opens a workspace table in someone's private base")
	}
	if _, err := GetBundle(ctx, inPrivate.Id, w.member); !IsForbidden(err) {
		t.Errorf("a member read its bundle: %v", err)
	}
	listed, _ := ListTables(ctx, w.member)
	for _, tb := range listed {
		if tb.Id == inPrivate.Id {
			t.Error("a member's list names a table in someone's private base")
		}
	}
	got, _ := tableKind{}.DecideMany(ctx, accessBusiness.Subject{UserUUID: w.member.UserID.String()}, []string{inPrivate.Id.String()})
	if got[inPrivate.Id.String()].Level != accessBusiness.LevelNone {
		t.Errorf("the Access Resolver gives a member %v", got[inPrivate.Id.String()].Level)
	}
	if e := tableSearchEntryOf(inPrivate); e.TablePublic {
		t.Error("search shows a table in a private base to everyone")
	}
	for _, a := range []Actor{w.me, {UserID: uuid.New(), IsAdmin: true}} {
		if ok, _ := ViewableBy(ctx, a, inPrivate.Id); !ok {
			t.Errorf("%v doesn't open a table in their (or an admin's) base", a.UserID)
		}
	}

	// A workspace base of the member's: the owner's private table in it stays
	// the owner's, and the base's owner (the member) doesn't open it.
	theirs, err := baseModel.Create(ctx, baseModel.Base{Id: uuid.New(), Name: "Shared", Visibility: tableAccess.BaseVisibilityWorkspace,
		GeneralLevel: tableAccess.BaseLevelEdit, CreatedBy: w.member.UserID})
	if err != nil {
		t.Fatal(err)
	}
	mine, err := CreateTable(ctx, TableInput{Name: "Notes", Visibility: model.VisibilityPrivate, BaseID: theirs.Id}, w.me)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := ViewableBy(ctx, w.member, mine.Id); ok {
		t.Error("a base's owner opens someone's private table in it")
	}
	if err := CanManage(ctx, mine.Id, w.member); err == nil {
		t.Error("a base's owner manages someone's table in it")
	}
	if ok, _ := ViewableBy(ctx, w.me, mine.Id); !ok {
		t.Error("the creator lost their private table in a workspace base")
	}
}
