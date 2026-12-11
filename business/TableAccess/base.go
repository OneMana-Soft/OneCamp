package business

import "github.com/google/uuid"

// Bases (airtable-17, PROGRAM.md A5 and B15; migration 644): every table lives
// in a base, and the base's audience is the first half of who opens a table.
// The rule is here, beside the table's, so business/DataTable (which decides
// tables) and business/Base (which keeps bases) ask the same words without
// either importing the other.
//
// WHO OPENS A BASE: its owner, admins, and every member when it is shown to
// the workspace. A deleted base opens to its owner and admins alone. An open
// base asks nothing of who: whoever reaches a table today (a member, a token
// as its member, a form's or an automation's owner) reaches it as before, and
// the member routes' own middleware keeps everyone else out, as it does for a
// table shown to the workspace.
// WHO ADDS A TABLE TO IT (makes one there, moves one in): its owner, admins,
// and every member of a workspace base whose level is edit.
// WHO CHANGES IT (renames it, shares it, deletes it, restores its snapshots'
// tables they manage): its owner and admins. A base with no owner (the
// workspace's "Tables" base) is the admins' to change, as a table with no
// creator is.
//
// NO BACK DOOR EITHER WAY: a table opens when its base opens AND its own rule
// does. A base never opens a private table of someone else, and opening a
// table never opens its base. The "Tables" base is shown to the workspace at
// the edit level, and its audience can't be changed, so it narrows nothing
// anyone opened before bases.

// Base levels: what a workspace base's members do with it.
const (
	BaseLevelEdit = "edit"
	BaseLevelView = "view"
)

// Base visibilities, as a table's.
const (
	BaseVisibilityPrivate   = "private"
	BaseVisibilityWorkspace = "workspace"
)

// BaseAudience is what the rule reads of a base.
type BaseAudience struct {
	// Closed is a base not shown to the workspace, or deleted: its owner and
	// admins open it alone. The zero value is open, as the "Tables" base is.
	Closed bool
	// Level is a workspace base's level: BaseLevelEdit adds tables.
	Level string
	// Owner made the base; uuid.Nil for none (the admins').
	Owner uuid.UUID
	// Deleted is a base in the trash: nobody adds to it.
	Deleted bool
}

// owns is who's base it is: its owner, never anybody signed out.
func (b BaseAudience) owns(who Who) bool {
	return who.User != uuid.Nil && b.Owner == who.User
}

// BaseOpens is whether who opens base b: what its tables and snapshots are
// listed to, and the first half of opening any of its tables.
func BaseOpens(b BaseAudience, who Who) bool {
	return who.Admin || b.owns(who) || !b.Closed
}

// BaseAdds is whether who may make a table in base b or move one into it.
func BaseAdds(b BaseAudience, who Who) bool {
	if b.Deleted {
		return false
	}
	return who.Admin || b.owns(who) || (!b.Closed && b.Level == BaseLevelEdit)
}

// BaseChanges is whether who may rename, share or delete base b.
func BaseChanges(b BaseAudience, who Who) bool {
	return who.Admin || b.owns(who)
}

// DefaultBase is the workspace's "Tables" base (migration 644): every table
// made before bases, and every one made without naming a base, lives in it.
// business/Base answers it as its DefaultBase.
var DefaultBase = uuid.MustParse("7ab1e5ba-5e00-4000-8000-000000000001")
