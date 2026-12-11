package business

import "testing"

// The assignee's own-task rights (P1-A): a project's commenter who is a task's
// assignee changes that task's status, dates, assignee and field values where
// the project's members may work, and nothing else; a commenter never exceeds
// a member, so under "Admins only" they gain nothing. Everyone else stands as
// before: these four are NeedEditTask for them.
func TestACommenterAssigneeWorksTheirOwnTask(t *testing.T) {
	own := []Need{NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields}
	assigned := TaskFacts{Assignee: true}
	for _, c := range []struct {
		name  string
		s     Standing
		facts TaskFacts
		own   bool // the four
		edit  bool // NeedEditTask, unchanged
	}{
		{"a commenter assignee, members work", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}, assigned, true, false},
		{"a commenter assignee, members on their tasks", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditAssigned}, assigned, true, false},
		{"a commenter assignee of a restricted task (let in as its assignee)", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}, TaskFacts{Assignee: true, Restricted: true}, true, false},
		{"a commenter assignee, admins only", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditAdmins}, assigned, false, false},
		{"a commenter assignee of an archived project", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers, Archived: true}, assigned, false, false},
		{"a commenter, not the assignee", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}, TaskFacts{Creator: true}, false, false},
		{"a commenter, not let into a restricted task", Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}, TaskFacts{Restricted: true}, false, false},
		{"a viewer assignee", Standing{ProjectUUID: "p", Role: RoleViewer, EditWho: EditMembers}, assigned, false, false},
		{"an assignee outside the project", Standing{ProjectUUID: "p", EditWho: EditMembers}, assigned, false, false},
		{"a steward, not in the project", Standing{ProjectUUID: "p", Steward: true, EditWho: EditMembers}, assigned, false, false},
		{"an assignee of a task in no project", Standing{}, assigned, false, false},
		{"a member, members work", Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditMembers}, TaskFacts{}, true, true},
		{"a member, not the assignee, members on their tasks", Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditAssigned}, TaskFacts{}, false, false},
		{"a member assignee, admins only", Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditAdmins}, assigned, false, false},
		{"an admin, admins only", Standing{ProjectUUID: "p", Role: RoleAdmin, EditWho: EditAdmins}, TaskFacts{}, true, true},
	} {
		for _, n := range own {
			if got := c.s.CanOnTask(n, c.facts); got != c.own {
				t.Errorf("%s: need %d is %v, want %v", c.name, n, got, c.own)
			}
		}
		if got := c.s.CanOnTask(NeedEditTask, c.facts); got != c.edit {
			t.Errorf("%s: edits %v, want %v", c.name, got, c.edit)
		}
		if c.s.Role == RoleCommenter && c.s.CanOnTask(NeedDeleteTask, TaskFacts{Assignee: true, Creator: true}) {
			t.Errorf("%s: deletes", c.name)
		}
		// The level ladder is unchanged: a commenter assignee is still "comment".
		if c.s.Role == RoleCommenter && c.facts.Assignee && c.s.TaskLevel(c.facts) != (Standing{ProjectUUID: "p", Role: RoleCommenter}).TaskLevel(TaskFacts{}) {
			t.Errorf("%s: level %v", c.name, c.s.TaskLevel(c.facts))
		}
	}
}

// A refusal of one of the four names what the person can't do in words, as
// every refusal does: a commenter who isn't the assignee reads and comments.
func TestARefusalOfTheAssigneesRightsSaysWhy(t *testing.T) {
	s := Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}
	for _, n := range []Need{NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields} {
		err := s.checkTask(n, TaskFacts{})
		if err == nil || err.Error() != "You can see this task but not change it." {
			t.Errorf("need %d: %v", n, err)
		}
	}
	if err := (Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditAdmins}).checkTask(NeedSetStatus, TaskFacts{Assignee: true}); err == nil || err.Error() != "Only this project's admins change its tasks." {
		t.Errorf("admins only: %v", err)
	}
}

// TaskAccess shows the four to the web app (P1-AW reads them): edit implies
// all four; a commenter assignee has the four and not edit; anyone else none.
func TestTaskAccessShowsTheAssigneesOwnRights(t *testing.T) {
	a := Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}.TaskAccess(TaskFacts{Assignee: true})
	if a.Edit || a.Delete || !a.Comment || !a.SetStatus || !a.SetDates || !a.SetAssignee || !a.SetFields {
		t.Errorf("a commenter assignee: %+v", a)
	}
	a = Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditMembers}.TaskAccess(TaskFacts{})
	if !a.Edit || !a.SetStatus || !a.SetDates || !a.SetAssignee || !a.SetFields {
		t.Errorf("a member: %+v", a)
	}
	a = Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers}.TaskAccess(TaskFacts{})
	if a.Edit || a.SetStatus || a.SetDates || a.SetAssignee || a.SetFields {
		t.Errorf("a commenter, not the assignee: %+v", a)
	}
	a = Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditAdmins}.TaskAccess(TaskFacts{Assignee: true})
	if a.SetStatus || a.SetDates || a.SetAssignee || a.SetFields {
		t.Errorf("a commenter assignee under admins only: %+v", a)
	}
}
