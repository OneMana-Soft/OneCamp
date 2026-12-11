package business

import (
	"context"
	"slices"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	"github.com/google/uuid"
)

// custom is a standing in a live project with a custom role adding names, on
// its floor.
func custom(names ...string) Standing {
	return Standing{ProjectUUID: "p", Role: FloorOf(names), EditWho: EditMembers, Adds: NeedsOf(names), Custom: "r", CustomName: "QA"}
}

func TestACustomRoleAddsWhatItNamesAndNothingElse(t *testing.T) {
	someone := TaskFacts{}
	qa := custom("comment", "set_status")
	if qa.Role != RoleCommenter {
		t.Fatalf("a role that comments holds a commenter's row, got %q", qa.Role)
	}
	for n, want := range map[Need]bool{
		NeedView: true, NeedComment: true, NeedSetStatus: true,
		NeedEditTask: false, NeedSetContent: false, NeedSetDates: false, NeedCreateTask: false, NeedDeleteTask: false,
		NeedManage: false, NeedManagePeople: false, NeedArchive: false,
	} {
		if got := qa.CanOnTask(n, someone); got != want {
			t.Errorf("QA (comment, status) on someone's task, need %d: %v, want %v", n, got, want)
		}
	}
	reporter := custom("create_tasks")
	if reporter.Role != RoleViewer {
		t.Fatalf("a role that doesn't comment holds a viewer's row, got %q", reporter.Role)
	}
	if !reporter.Can(NeedCreateTask) || reporter.Can(NeedComment) || reporter.CanOnTask(NeedEditTask, someone) {
		t.Errorf("a reporter makes tasks and does nothing else: create %v comment %v edit %v",
			reporter.Can(NeedCreateTask), reporter.Can(NeedComment), reporter.CanOnTask(NeedEditTask, someone))
	}
	// Changing tasks carries its parts; deleting is a member's: their own.
	editor := custom("edit_tasks", "delete_tasks")
	for _, n := range []Need{NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent} {
		if !editor.CanOnTask(n, someone) {
			t.Errorf("a role that changes tasks changes their part %d", n)
		}
	}
	if editor.CanOnTask(NeedDeleteTask, someone) || !editor.CanOnTask(NeedDeleteTask, TaskFacts{Creator: true}) {
		t.Error("a role that deletes deletes only the tasks its holder made, as a member does")
	}
	if editor.ProjectLevel() != levelBy(func(n Need) bool {
		return n != NeedManage && n != NeedManagePeople && n != NeedArchive && n != NeedComment
	}) {
		t.Errorf("the resolver's level for a role that changes tasks: %v", editor.ProjectLevel())
	}
}

func TestACustomRoleNeverPassesAMember(t *testing.T) {
	all := make([]string, 0, len(Capabilities))
	for _, c := range Capabilities {
		all = append(all, c.Name)
	}
	every := custom(append(all, "manage", "manage_people", "archive", "admin")...)
	member := Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditMembers}
	for n := NeedView; n <= NeedSetContent; n++ {
		for _, f := range []TaskFacts{{}, {Creator: true}, {Assignee: true}} {
			if every.CanOnTask(n, f) && !member.CanOnTask(n, f) {
				t.Errorf("need %d on %+v: a custom role may, a member may not", n, f)
			}
		}
		if every.Can(n) && !member.Can(n) {
			t.Errorf("need %d: a custom role may, a member may not", n)
		}
	}
	// The project's own rules bind it as a member.
	for _, tc := range []struct {
		name string
		s    func(Standing) Standing
		n    Need
		f    TaskFacts
	}{
		{"Admins only", func(s Standing) Standing { s.EditWho = EditAdmins; return s }, NeedSetStatus, TaskFacts{}},
		{"Members on tasks assigned to them", func(s Standing) Standing { s.EditWho = EditAssigned; return s }, NeedEditTask, TaskFacts{}},
		{"status for admins", func(s Standing) Standing { s.FieldWho.Status = FieldAdmins; return s }, NeedSetStatus, TaskFacts{}},
		{"archived", func(s Standing) Standing { s.Archived = true; return s }, NeedLogTime, TaskFacts{}},
	} {
		if tc.s(every).CanOnTask(tc.n, tc.f) {
			t.Errorf("%s: a custom role went past the project's rule", tc.name)
		}
	}
	if !(Standing{ProjectUUID: "p", Role: RoleViewer, EditWho: EditAssigned, Adds: NeedsOf([]string{"edit_tasks"})}).CanOnTask(NeedEditTask, TaskFacts{Assignee: true}) {
		t.Error("under Members on tasks assigned to them, a role that changes tasks changes its holder's own")
	}
}

// The list a role is picked from offers only what a plain member does: no
// admin's need is ever a capability, even though Can would still refuse one.
func TestEveryCapabilityIsAMembersNeedAndNoAdminsIs(t *testing.T) {
	member := Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditMembers}
	for _, c := range Capabilities {
		if !member.can(c.Need) {
			t.Errorf("capability %q adds need %d, which a member doesn't hold", c.Name, c.Need)
		}
	}
	for _, n := range []Need{NeedManage, NeedManagePeople, NeedArchive} {
		if slices.ContainsFunc(Capabilities, func(c Capability) bool { return c.Need == n }) {
			t.Errorf("need %d is an admin's, and a capability adds it", n)
		}
	}
}

// A need a custom role adds is decided as a member's with nothing added: the
// standing it is judged by carries no capabilities of its own.
func TestAStandingJudgedAsAMembersAddsNothing(t *testing.T) {
	everything := Standing{ProjectUUID: "p", Role: RoleViewer, EditWho: EditMembers, Adds: ^Needs(0)}
	if got := everything.asMember(); got.Role != RoleMember || got.Adds != 0 {
		t.Errorf("judged as a member's: role %q, adds %b; want a member's, adding nothing", got.Role, got.Adds)
	}
}

func TestACustomRoleNeverLetsAnyoneIntoARestrictedTask(t *testing.T) {
	all := make([]string, 0, len(Capabilities))
	for _, c := range Capabilities {
		all = append(all, c.Name)
	}
	every := custom(all...)
	kept := TaskFacts{Restricted: true}
	for n := NeedView; n <= NeedSetContent; n++ {
		if every.CanOnTask(n, kept) {
			t.Errorf("need %d on a restricted task they aren't let into", n)
		}
	}
	if every.TaskLevel(kept) != 0 {
		t.Errorf("the resolver's level on it: %v, want none", every.TaskLevel(kept))
	}
	if !every.CanOnTask(NeedSetStatus, TaskFacts{Restricted: true, Granted: true}) {
		t.Error("granted on it by name, they work it by their role")
	}
}

func TestACustomRoleAddsOnlyWhereItsRowHolds(t *testing.T) {
	p, q, r := uuid.New(), uuid.New(), uuid.New()
	out := map[string]Standing{
		p.String(): {ProjectUUID: p.String(), Role: RoleMember},
		q.String(): {ProjectUUID: q.String(), Role: RoleNone},
		r.String(): {ProjectUUID: r.String(), Role: RoleMember},
	}
	role := uuid.New()
	lowerBy(out, map[uuid.UUID]roleModel.Held{
		p: {Role: "viewer", Custom: role, CustomName: "Reporter", Adds: []string{"create_tasks"}},
		q: {Role: "viewer", Custom: role, CustomName: "Reporter", Adds: []string{"create_tasks"}},
		r: {Role: "admin", Custom: role, Adds: []string{"create_tasks"}},
	})
	if s := out[p.String()]; s.Role != RoleViewer || !s.Adds.Has(NeedCreateTask) || s.Custom != role.String() || s.CustomName != "Reporter" {
		t.Errorf("in the project: %+v", s)
	}
	if s := out[q.String()]; s.Role != RoleNone || s.Adds != 0 || s.Can(NeedCreateTask) {
		t.Errorf("off the project's edges a row adds nothing: %+v", s)
	}
	if s := out[r.String()]; s.Adds != 0 {
		t.Errorf("a row above the graph's role isn't the one that holds: %+v", s)
	}
}

func TestATokenKeepsACustomRoleWithinAMember(t *testing.T) {
	s := custom("edit_tasks").asToken()
	if !s.CanOnTask(NeedSetStatus, TaskFacts{}) || s.Can(NeedManage) {
		t.Errorf("through a token: %+v", s)
	}
	// A role that doesn't edit gains no member's edit through a token (CR-870 c).
	if qa := custom("comment", "set_status").asToken(); !qa.CanOnTask(NeedSetStatus, TaskFacts{}) || qa.CanOnTask(NeedSetContent, TaskFacts{}) {
		t.Errorf("QA through a token: %+v", qa)
	}
}

func TestOfManyReadsTheCustomRoleWithTheRoles(t *testing.T) {
	p := uuid.New()
	fakeRoles(t, nil, EditMembers)
	reads := 0
	rolesIn = func(context.Context, uuid.UUID, []uuid.UUID) (map[uuid.UUID]roleModel.Held, bool, error) {
		reads++
		return map[uuid.UUID]roleModel.Held{p: {Role: "commenter", Custom: uuid.New(), CustomName: "QA", Adds: []string{"comment", "set_status"}}}, false, nil
	}
	got, err := OfMany(context.Background(), uuid.NewString(), []*dgraphStruct.DgraphProject{{Uuid: p.String(), IsProjectMember: 1}})
	if err != nil {
		t.Fatal(err)
	}
	s := got[p.String()]
	if reads != 1 || s.Role != RoleCommenter || s.CustomName != "QA" || !s.CanOnTask(NeedSetStatus, TaskFacts{}) || s.CanOnTask(NeedSetContent, TaskFacts{}) {
		t.Errorf("one read; QA moves and doesn't rename: reads %d, %+v", reads, s)
	}
}
