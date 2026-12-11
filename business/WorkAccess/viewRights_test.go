package business

import (
	"testing"

	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/google/uuid"
)

// The one rule for a saved view (viewRights.go), row by row: who reads,
// changes, deletes and makes default each kind of view, and what each may
// save in a list.
func TestASavedViewIsReadAndChangedByItsOneRule(t *testing.T) {
	me, other := uuid.New(), uuid.New()
	scope := ViewScopeProject + uuid.NewString()
	at := func(r Role) *Standing { return &Standing{Role: r} }
	reader := ViewReader{Person: me}
	admin := ViewReader{Person: me, Admin: true}
	guest := ViewReader{Person: me, External: true}
	project := func(owner uuid.UUID) taskViewModel.Owner {
		return taskViewModel.Owner{Person: owner, Scope: scope, Visibility: taskViewModel.Project}
	}
	workspace := func(owner uuid.UUID) taskViewModel.Owner {
		return taskViewModel.Owner{Person: owner, Scope: ViewScopeMine, Visibility: taskViewModel.Workspace}
	}
	for _, c := range []struct {
		name    string
		me      ViewReader
		view    taskViewModel.Owner
		project *Standing
		want    ViewRights
	}{
		{"my personal view", reader, taskViewModel.Owner{Person: me, Visibility: taskViewModel.Personal}, nil, ViewRights{Read: true, Change: true, Delete: true}},
		{"someone's personal view, even to an admin", admin, taskViewModel.Owner{Person: other, Visibility: taskViewModel.Personal}, at(RoleAdmin), ViewRights{}},
		{"a project view to a viewer", reader, project(other), at(RoleViewer), ViewRights{Read: true}},
		{"a project view to a member who edits", reader, project(other), at(RoleMember), ViewRights{Read: true, Change: true}},
		{"a project view to its admin", reader, project(other), at(RoleAdmin), ViewRights{Read: true, Change: true, Delete: true, MakeDefault: true}},
		{"my project view while I view the project", reader, project(me), at(RoleViewer), ViewRights{Read: true, Change: true, Delete: true}},
		{"a project view to someone outside it", reader, project(other), nil, ViewRights{}},
		{"my project view after I left it", reader, project(me), nil, ViewRights{}},
		{"a workspace view to a member", reader, workspace(other), nil, ViewRights{Read: true}},
		{"a workspace view to an admin", admin, workspace(other), nil, ViewRights{Read: true, Change: true, Delete: true}},
		{"a workspace view to a guest", guest, workspace(other), nil, ViewRights{}},
	} {
		if got := RightsOnView(c.me, c.view, c.project); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}

	for _, c := range []struct {
		name        string
		me          ViewReader
		scope       string
		project     *Standing
		read        bool
		save        []string
		makeDefault bool
	}{
		{"a project's list to its viewer", reader, scope, at(RoleViewer), true, []string{taskViewModel.Personal}, false},
		{"a project's list to its member", reader, scope, at(RoleMember), true, []string{taskViewModel.Personal, taskViewModel.Project}, false},
		{"a project's list to its admin", reader, scope, at(RoleAdmin), true, []string{taskViewModel.Personal, taskViewModel.Project}, true},
		{"a project's list to someone outside it", reader, scope, nil, false, nil, false},
		{"My Tasks to a member", reader, ViewScopeMine, nil, true, []string{taskViewModel.Personal}, false},
		{"My Tasks to an admin", admin, ViewScopeMine, nil, true, []string{taskViewModel.Personal, taskViewModel.Workspace}, false},
	} {
		got := RightsInList(c.me, c.scope, c.project)
		read, save, makeDefault := got.Read, got.Save, got.MakeDefault
		saves := 0
		for _, ok := range save {
			if ok {
				saves++
			}
		}
		if read != c.read || makeDefault != c.makeDefault || saves != len(c.save) {
			t.Errorf("%s: read %v save %v default %v", c.name, read, save, makeDefault)
		}
		for _, v := range c.save {
			if !save[v] {
				t.Errorf("%s: can't save %s", c.name, v)
			}
		}
	}
}
