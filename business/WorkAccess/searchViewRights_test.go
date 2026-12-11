package business

import (
	"testing"

	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/google/uuid"
)

// A saved search is its owner's unless shared; shared with the workspace by
// any member, read by every member and never a guest or a bot, changed and
// deleted by its owner or an admin. My Tasks' workspace views keep their
// admins-only rule.
func TestASavedSearchIsItsOwnersUnlessShared(t *testing.T) {
	owner, other := uuid.New(), uuid.New()
	member := ViewReader{Person: other}
	guest := ViewReader{Person: other, External: true}
	admin := ViewReader{Person: other, Admin: true}
	ownerReads := ViewReader{Person: owner}

	in := RightsInList(member, ViewScopeSearch, nil)
	if !in.Read || !in.Save[taskViewModel.Personal] || !in.Save[taskViewModel.Workspace] || in.Save[taskViewModel.Project] || in.MakeDefault {
		t.Errorf("a member's saved searches: %+v", in)
	}
	if g := RightsInList(guest, ViewScopeSearch, nil); !g.Read || !g.Save[taskViewModel.Personal] || g.Save[taskViewModel.Workspace] {
		t.Errorf("a guest saves their own searches and shares none: %+v", g)
	}
	if n := RightsInList(ViewReader{}, ViewScopeSearch, nil); n.Read || n.Save[taskViewModel.Personal] {
		t.Errorf("nobody signed in: %+v", n)
	}

	personal := taskViewModel.Owner{Person: owner, Scope: ViewScopeSearch, Visibility: taskViewModel.Personal}
	for name, me := range map[string]ViewReader{"a member": member, "a guest": guest, "an admin": admin} {
		if r := RightsOnView(me, personal, nil); r.Read || r.Change || r.Delete {
			t.Errorf("%s on someone's own search: %+v", name, r)
		}
	}
	if r := RightsOnView(ownerReads, personal, nil); !r.Read || !r.Change || !r.Delete || r.MakeDefault {
		t.Errorf("the owner on their own search: %+v", r)
	}

	shared := taskViewModel.Owner{Person: owner, Scope: ViewScopeSearch, Visibility: taskViewModel.Workspace}
	for name, tc := range map[string]struct {
		me                   ViewReader
		read, change, delete bool
	}{
		"a member":  {member, true, false, false},
		"a guest":   {guest, false, false, false},
		"an admin":  {admin, true, true, true},
		"its owner": {ownerReads, true, true, true},
	} {
		r := RightsOnView(tc.me, shared, nil)
		if r.Read != tc.read || r.Change != tc.change || r.Delete != tc.delete || r.MakeDefault {
			t.Errorf("%s on a shared search: %+v", name, r)
		}
	}
	mine := taskViewModel.Owner{Person: owner, Scope: ViewScopeMine, Visibility: taskViewModel.Workspace}
	if r := RightsOnView(ownerReads, mine, nil); !r.Read || r.Change || r.Delete {
		t.Errorf("My Tasks' workspace view stays its admins' to change: %+v", r)
	}
}
