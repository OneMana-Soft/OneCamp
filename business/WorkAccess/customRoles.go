package business

// A workspace's own project roles (jira-14, WA2d; design/projects-vs-asana-
// jira/WA2_PLAN.md step 4). A custom role is reading plus some of what a
// member does, picked by name (Capabilities). Each need it adds is judged as
// a member's (Can, CanOnTask), so a project's own rules bind it as they bind
// its members: "Who can change tasks", the field rules, being archived. It
// never reaches past a member: no settings, no people, no archiving, and no
// way into a restricted task (LetIn lets in admins, not roles). The row that
// carries it holds its floor (FloorOf), so a check that reads the role alone
// answers no more than reading, or commenting when the role comments.

import "slices"

// Needs is a set of needs, as a custom role adds them.
type Needs uint32

// Has is whether n is in the set. Pure.
func (ns Needs) Has(n Need) bool { return n > 0 && ns&(1<<uint(n)) != 0 }

// with is the set and n. Pure.
func (ns Needs) with(n Need) Needs { return ns | 1<<uint(n) }

// Capability is one need a custom role may add, by the name the API and the
// rows spell.
type Capability struct {
	Name string
	Need Need
}

// Capabilities is every need a custom role may add, in the order the app
// lists them: a member's, never an admin's.
var Capabilities = []Capability{
	{"comment", NeedComment},
	{"create_tasks", NeedCreateTask},
	{"edit_tasks", NeedEditTask},
	{"set_status", NeedSetStatus},
	{"set_dates", NeedSetDates},
	{"set_assignee", NeedSetAssignee},
	{"set_fields", NeedSetFields},
	{"set_plan", NeedSetPlan},
	{"set_content", NeedSetContent},
	{"delete_tasks", NeedDeleteTask},
	{"log_time", NeedLogTime},
	{"post_updates", NeedPostUpdate},
	{"add_files", NeedAddFiles},
}

// CapabilityNamed is the capability spelled name, and whether there is one.
// Pure.
func CapabilityNamed(name string) (Capability, bool) {
	i := slices.IndexFunc(Capabilities, func(c Capability) bool { return c.Name == name })
	if i < 0 {
		return Capability{}, false
	}
	return Capabilities[i], true
}

// NeedsOf is the set a role's names add; a name that isn't a capability adds
// nothing. Pure.
func NeedsOf(names []string) Needs {
	var ns Needs
	for _, name := range names {
		if c, ok := CapabilityNamed(name); ok {
			ns = ns.with(c.Need)
		}
	}
	return ns
}

// FloorOf is the role a row carrying a custom role that adds names holds on
// its own: a commenter when it comments, else a viewer. Pure.
func FloorOf(names []string) Role {
	if NeedsOf(names).Has(NeedComment) {
		return RoleCommenter
	}
	return RoleViewer
}

// partOfEditing is whether n is one part of changing a task, which a role
// that adds NeedEditTask adds with it. Pure.
func partOfEditing(n Need) bool {
	switch n {
	case NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent:
		return true
	}
	return false
}

// adds is whether the custom role in standing s adds n: named, or a part of
// changing a task when it adds changing tasks. Only someone in the project
// below a member holds one. Pure.
func (s Standing) adds(n Need) bool {
	if s.Adds == 0 || s.Role == RoleNone || rank[s.Role] >= rank[RoleMember] {
		return false
	}
	return s.Adds.Has(n) || (partOfEditing(n) && s.Adds.Has(NeedEditTask))
}

// asMember is standing s judged as a member's, with nothing added: what an
// added need is decided by. Pure.
func (s Standing) asMember() Standing {
	s.Role, s.Adds = RoleMember, 0
	return s
}
