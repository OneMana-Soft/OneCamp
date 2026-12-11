package business

import (
	"testing"

	"github.com/google/uuid"
)

// Every role against every audience: who opens, adds to and changes a base.
func TestTheBaseRuleForEveryRoleAndAudience(t *testing.T) {
	owner, member := uuid.New(), uuid.New()
	asOwner, asMember, asAdmin := Who{User: owner}, Who{User: member}, Who{User: uuid.New(), Admin: true}
	nobody := Who{}
	cases := []struct {
		name               string
		b                  BaseAudience
		who                Who
		opens, adds, edits bool
	}{
		{"owner, private", BaseAudience{Closed: true, Owner: owner, Level: BaseLevelEdit}, asOwner, true, true, true},
		{"member, private", BaseAudience{Closed: true, Owner: owner, Level: BaseLevelEdit}, asMember, false, false, false},
		{"admin, private", BaseAudience{Closed: true, Owner: owner}, asAdmin, true, true, true},
		{"member, workspace at edit", BaseAudience{Owner: owner, Level: BaseLevelEdit}, asMember, true, true, false},
		{"member, workspace at view", BaseAudience{Owner: owner, Level: BaseLevelView}, asMember, true, false, false},
		{"owner, workspace at view", BaseAudience{Owner: owner, Level: BaseLevelView}, asOwner, true, true, true},
		{"member, the Tables base (open, edit, no owner)", BaseAudience{Level: BaseLevelEdit}, asMember, true, true, false},
		{"admin, the Tables base", BaseAudience{Level: BaseLevelEdit}, asAdmin, true, true, true},
		{"nobody signed in, private with no owner", BaseAudience{Closed: true}, nobody, false, false, false},
		{"owner, deleted", BaseAudience{Closed: true, Deleted: true, Owner: owner, Level: BaseLevelEdit}, asOwner, true, false, true},
		{"member, deleted", BaseAudience{Closed: true, Deleted: true, Owner: owner, Level: BaseLevelEdit}, asMember, false, false, false},
	}
	for _, c := range cases {
		if got := BaseOpens(c.b, c.who); got != c.opens {
			t.Errorf("%s: opens %v, want %v", c.name, got, c.opens)
		}
		if got := BaseAdds(c.b, c.who); got != c.adds {
			t.Errorf("%s: adds %v, want %v", c.name, got, c.adds)
		}
		if got := BaseChanges(c.b, c.who); got != c.edits {
			t.Errorf("%s: changes %v, want %v", c.name, got, c.edits)
		}
	}
}

// A base that isn't anyone's (the "Tables" base, Owner uuid.Nil) never takes
// someone signed out for its owner.
func TestNobodyOwnsABaseWithNoOwner(t *testing.T) {
	b := BaseAudience{Closed: true}
	if BaseOpens(b, Who{}) || BaseChanges(b, Who{}) {
		t.Error("an unsigned actor matched a base with no owner")
	}
}
