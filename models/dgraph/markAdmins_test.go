package models

import "testing"

// MarkAdmins marks by set: the admins list is filtered on its own (a
// deactivated admin, an external one) and sorted its own way, so walking the
// two lists side by side put the marks on the wrong people.
func TestMarkAdminsMarksByPersonNotByPlace(t *testing.T) {
	ann, gone, zed := &DgraphUser{Uuid: "ann"}, &DgraphUser{Uuid: "gone"}, &DgraphUser{Uuid: "zed"}
	members := []*DgraphUser{ann, nil, zed}
	// The admins as their own read gives them: an admin the members list left
	// out (deactivated) first, one with no uuid, then the live admin.
	MarkAdmins(members, []*DgraphUser{gone, nil, {Uuid: ""}, {Uuid: "zed"}})
	if !zed.IsAdmin {
		t.Errorf("the live admin is not marked an admin")
	}
	if ann.IsAdmin {
		t.Errorf("a member who is no admin is marked one")
	}
	if gone.IsAdmin {
		t.Errorf("an admin outside the members list was marked")
	}

	solo := &DgraphUser{Uuid: "solo"}
	MarkAdmins([]*DgraphUser{solo}, nil)
	if solo.IsAdmin {
		t.Errorf("with no admins, a member is marked one")
	}
}
