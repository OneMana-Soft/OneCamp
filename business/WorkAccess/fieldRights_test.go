package business

import (
	"context"
	"fmt"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	"sort"
	"strings"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	restrictionModel "github.com/akashc777/OneCamp/models/postgres/TaskRestriction"
	"github.com/google/uuid"
)

// fieldNeeds is every need the rule answers, the two new ones included.
var fieldNeeds = []Need{NeedView, NeedComment, NeedCreateTask, NeedEditTask, NeedDeleteTask, NeedLogTime, NeedPostUpdate,
	NeedAddFiles, NeedManage, NeedManagePeople, NeedArchive, NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields,
	NeedSetPlan, NeedSetContent}

// todayOnTask is the rule as it stood before field rules (306481e76), frozen:
// planning and content asked NeedEditTask then.
func todayOnTask(s Standing, n Need, f TaskFacts) bool {
	if n == NeedSetPlan || n == NeedSetContent {
		n = NeedEditTask
	}
	return s.CanOnTask(n, f)
}

func standings() map[string]Standing {
	out := map[string]Standing{}
	for _, r := range []Role{RoleNone, RoleViewer, RoleCommenter, RoleMember, RoleAdmin} {
		for _, edit := range []string{EditMembers, EditAssigned, EditAdmins} {
			for _, archived := range []bool{false, true} {
				out[fmt.Sprintf("%s/%s/archived=%v", r, edit, archived)] = Standing{ProjectUUID: "p", Role: r, EditWho: edit, Archived: archived}
			}
		}
	}
	return out
}

var allFacts = []TaskFacts{{}, {Assignee: true}, {Creator: true}, {Assignee: true, Creator: true}}

// With no field rule set, every role answers every need as it did before:
// default = today. Planning and content answer as a change of the task did.
func TestFieldRulesUnsetAnswerToday(t *testing.T) {
	for name, s := range standings() {
		for _, f := range allFacts {
			for _, n := range []Need{NeedSetPlan, NeedSetContent} {
				want := s.CanOnTask(NeedEditTask, f)
				if got := s.CanOnTask(n, f); got != want {
					t.Errorf("%s %+v need %d: %v, want today's %v", name, f, n, got, want)
				}
			}
			if s.Can(NeedSetPlan) != s.Can(NeedEditTask) || s.Can(NeedSetContent) != s.Can(NeedEditTask) {
				t.Errorf("%s: on the project, planning and content answer as a change does", name)
			}
		}
	}
}

func member(rules FieldRules) Standing {
	return Standing{ProjectUUID: "p", Role: RoleMember, EditWho: EditMembers, FieldWho: rules}
}

func TestAdminsOnlyDatesRefusesAMemberNotTheirStatus(t *testing.T) {
	s := member(FieldRules{Dates: FieldAdmins})
	if s.CanOnTask(NeedSetDates, TaskFacts{}) {
		t.Error("dates kept to admins: a member still changes them")
	}
	if !s.CanOnTask(NeedSetStatus, TaskFacts{}) || !s.CanOnTask(NeedEditTask, TaskFacts{}) {
		t.Error("dates kept to admins: the member lost their status or the task")
	}
	admin := s
	admin.Role = RoleAdmin
	if !admin.CanOnTask(NeedSetDates, TaskFacts{}) {
		t.Error("an admin lost the dates")
	}
}

func TestMembersOnlyStatusDropsTheCommenterAssignee(t *testing.T) {
	s := Standing{ProjectUUID: "p", Role: RoleCommenter, EditWho: EditMembers, FieldWho: FieldRules{Status: FieldMembers}}
	own := TaskFacts{Assignee: true}
	if s.CanOnTask(NeedSetStatus, own) {
		t.Error("status kept to members: the commenter assignee still changes it")
	}
	if !s.CanOnTask(NeedSetDates, own) {
		t.Error("status kept to members: the commenter assignee lost the dates")
	}
	if !member(FieldRules{Status: FieldMembers}).CanOnTask(NeedSetStatus, TaskFacts{}) {
		t.Error("status kept to members: a member lost it")
	}
}

// closedGroup is one group kept to admins: the need it asks, refused to a
// member, and the other set-needs kept.
func closedGroup(t *testing.T, rules FieldRules, closed Need) {
	t.Helper()
	s := member(rules)
	if s.CanOnTask(closed, TaskFacts{}) {
		t.Errorf("need %d kept to admins: a member still has it", closed)
	}
	for _, n := range []Need{NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent, NeedEditTask} {
		if n != closed && !s.CanOnTask(n, TaskFacts{}) {
			t.Errorf("need %d kept to admins: the member lost need %d", closed, n)
		}
	}
	admin := s
	admin.Role = RoleAdmin
	if !admin.CanOnTask(closed, TaskFacts{}) {
		t.Errorf("need %d kept to admins: an admin lost it", closed)
	}
}

func TestAdminsOnlyPlanningRefusesPriorityLabelsEstimateCycle(t *testing.T) {
	closedGroup(t, FieldRules{Planning: FieldAdmins}, NeedSetPlan)
}

func TestAdminsOnlyContentRefusesNameDescriptionFiles(t *testing.T) {
	closedGroup(t, FieldRules{Content: FieldAdmins}, NeedSetContent)
}

func TestAdminsOnlyValuesRefusesCustomFields(t *testing.T) {
	closedGroup(t, FieldRules{Values: FieldAdmins}, NeedSetFields)
}

func TestAdminsOnlyAssigneeRefusesAHandOver(t *testing.T) {
	closedGroup(t, FieldRules{Assignee: FieldAdmins}, NeedSetAssignee)
}

// A field rule only narrows: under every role, "Who can change tasks", an
// archived project and every task fact, no rule lets someone do what they
// couldn't with none. And each rule narrows something (it is no no-op).
func TestAFieldRuleNeverWidens(t *testing.T) {
	sets := []FieldRules{}
	for _, who := range []string{FieldEditors, FieldMembers, FieldAdmins} {
		sets = append(sets, FieldRules{who, who, who, who, who, who})
	}
	for name, base := range standings() {
		for _, rules := range sets {
			s := base
			s.FieldWho = rules
			for _, f := range allFacts {
				for _, n := range fieldNeeds {
					if s.CanOnTask(n, f) && !todayOnTask(base, n, f) {
						t.Errorf("%s under %+v %+v: need %d widened", name, rules, f, n)
					}
				}
			}
		}
	}
	narrowed := 0
	for _, n := range []Need{NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent} {
		if !member(FieldRules{FieldAdmins, FieldAdmins, FieldAdmins, FieldAdmins, FieldAdmins, FieldAdmins}).CanOnTask(n, TaskFacts{}) {
			narrowed++
		}
	}
	if narrowed != 6 {
		t.Errorf("admins-only on every group narrowed %d of a member's six set-needs, want 6", narrowed)
	}
}

// fieldWorld stubs the reads OfMany makes, counting the role reads.
func fieldWorld(t *testing.T, role string, rules FieldRules, token, guest bool) (roleReads *int) {
	t.Helper()
	oldRoles, oldEdit, oldPrime, oldToken, oldRestr := rolesIn, editWho, primeEditWho, viaToken, restrictionsOf
	t.Cleanup(func() {
		rolesIn, editWho, primeEditWho, viaToken, restrictionsOf = oldRoles, oldEdit, oldPrime, oldToken, oldRestr
	})
	t.Cleanup(FieldRulesForTest(rules))
	n := 0
	rolesIn = func(_ context.Context, _ uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]roleModel.Held, bool, error) {
		n++
		out := map[uuid.UUID]string{}
		for _, id := range ids {
			out[id] = role
		}
		return rolesOnly(out), guest, nil
	}
	editWho = func(context.Context, string) string { return EditMembers }
	primeEditWho = func(context.Context, []string) {}
	viaToken = func(context.Context) bool { return token }
	return &n
}

var fieldProject = uuid.MustParse("6f1c3a5e-1111-4a4a-9a9a-000000000001")

func graphAdminOf(id uuid.UUID) *dgraphStruct.DgraphProject {
	return &dgraphStruct.DgraphProject{Uuid: id.String(), IsProjectAdmin: 1, IsProjectMember: 1}
}

func TestAnAdminsTokenMeetsAdminsOnlyAsAMember(t *testing.T) {
	fieldWorld(t, string(RoleAdmin), FieldRules{Dates: FieldAdmins}, true, false)
	s, err := Of(context.Background(), uuid.NewString(), graphAdminOf(fieldProject))
	if err != nil {
		t.Fatal(err)
	}
	if s.CanOnTask(NeedSetDates, TaskFacts{}) {
		t.Error("an admin's token changed dates kept to admins")
	}
	if !s.CanOnTask(NeedSetStatus, TaskFacts{}) {
		t.Error("an admin's token lost the status, which isn't closed")
	}
}

// A guest of the workspace meets a closed field as a member at most, even
// with an admin's role in the project, and their guest standing comes with
// the one read of their roles, never the request's user (ruling 2: no extra
// query, and a job's or an agent's ctx without a user can't fail open).
func TestAGuestMeetsAClosedFieldAsAMember(t *testing.T) {
	reads := fieldWorld(t, string(RoleAdmin), FieldRules{Dates: FieldAdmins, Status: FieldMembers}, false, true)
	s, err := Of(context.Background(), uuid.NewString(), graphAdminOf(fieldProject))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Guest {
		t.Error("the guest's standing doesn't say guest")
	}
	if s.CanOnTask(NeedSetDates, TaskFacts{}) {
		t.Error("a guest with an admin's role changed dates kept to admins")
	}
	if !s.CanOnTask(NeedSetStatus, TaskFacts{}) {
		t.Error("a guest admin lost the status kept to members (never below a member)")
	}
	if *reads != 1 {
		t.Errorf("the standing took %d role reads, want 1", *reads)
	}
}

// A refused edit is recorded once per person, task and group in the window,
// with exactly these metadata keys and nothing of the task's text.
func TestARefusedEditIsRecordedOnceWithoutTaskText(t *testing.T) {
	var rows []RefusalRow
	t.Cleanup(ObserveRefusalsForTest(func(r RefusalRow) { rows = append(rows, r) }))
	s := member(FieldRules{Dates: FieldAdmins})
	s.ProjectUUID = fieldProject.String()
	s.Who = uuid.NewString()
	task := uuid.NewString()
	for range 3 {
		if err := s.CheckTaskOn(context.Background(), NeedSetDates, TaskFacts{}, task); err == nil {
			t.Fatal("dates kept to admins: the member's change wasn't refused")
		}
	}
	if err := s.CheckTaskOn(context.Background(), NeedSetStatus, TaskFacts{}, task); err != nil {
		t.Fatalf("the status, open: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("%d rows for three refusals in the window, want 1", len(rows))
	}
	r := rows[0]
	var keys []string
	for k := range r.Metadata {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if got := strings.Join(keys, ","); got != "by,group,need,project_uuid,role,task_uuid,token_id,via" {
		t.Errorf("metadata keys %s", got)
	}
	if r.Metadata["group"] != FieldDates || r.Metadata["by"] != "field_rule" || r.Metadata["task_uuid"] != task || r.Metadata["via"] != "app" {
		t.Errorf("metadata %+v", r.Metadata)
	}
	if r.Actor != s.Who || r.Summary != "Refused a change to dates on task "+task {
		t.Errorf("actor %q summary %q", r.Actor, r.Summary)
	}
	// A view refused (a 404) is never recorded.
	hidden := TaskFacts{Restricted: true}
	_ = s.CheckTaskOn(context.Background(), NeedSetDates, hidden, uuid.NewString())
	if len(rows) != 1 {
		t.Errorf("a task they can't see was recorded")
	}
}

func TestTaskAccessShowsLockedGroupsAndWhy(t *testing.T) {
	a := member(FieldRules{Dates: FieldAdmins}).TaskAccess(TaskFacts{})
	if a.SetDates || !a.SetStatus || !a.SetPlan || !a.SetContent || !a.Edit {
		t.Errorf("access %+v", a)
	}
	if want := "In this project only its admins change the due and start dates."; a.Why[FieldDates] != want {
		t.Errorf("why dates %q, want %q", a.Why[FieldDates], want)
	}
	if len(a.Why) != 1 {
		t.Errorf("why %v names more than the closed group", a.Why)
	}
	if open := member(FieldRules{}).TaskAccess(TaskFacts{}); len(open.Why) != 0 || !open.SetPlan || !open.SetContent {
		t.Errorf("no rule: %+v", open)
	}
}

// A board or list page carries each task's access, from one read of the
// reader's roles and one of the page's restrictions however many tasks it
// holds (ruling 3).
func TestABoardPageDecoratesEveryTaskWithOneRead(t *testing.T) {
	roleReads := fieldWorld(t, string(RoleMember), FieldRules{Planning: FieldAdmins}, false, false)
	restrictionReads := 0
	old := restrictionsOf
	restrictionsOf = func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]restrictionModel.Restriction, error) {
		restrictionReads++
		return old(ctx, nil)
	}
	for _, size := range []int{2, 12} {
		*roleReads, restrictionReads = 0, 0
		p := graphAdminOf(fieldProject)
		p.IsProjectAdmin = 0
		for range size {
			p.Tasks = append(p.Tasks, &dgraphStruct.DgraphTask{Uuid: uuid.NewString(), Project: &dgraphStruct.DgraphProject{Uuid: p.Uuid}})
		}
		if err := DecoratePage(context.Background(), uuid.NewString(), "0x9", p, PageTasks(p)); err != nil {
			t.Fatal(err)
		}
		for _, task := range p.Tasks {
			if task.Access == nil || task.Access.SetPlan || !task.Access.SetStatus {
				t.Fatalf("a page of %d: a task's access %+v", size, task.Access)
			}
		}
		if p.Access == nil || *roleReads != 1 || restrictionReads > 1 {
			t.Errorf("a page of %d: %d role reads, %d restriction reads, want 1 and at most 1", size, *roleReads, restrictionReads)
		}
	}
}

// OfMany reads every project's field rules in one call however many projects
// (the 7th check: no read per project in its loop), and each standing gets
// its own project's rules; someone with no role in a project gets none.
func TestOfManyReadsTheFieldRulesOnceForEveryProject(t *testing.T) {
	fieldWorld(t, string(RoleMember), FieldRules{}, false, false)
	a, b := uuid.NewString(), uuid.NewString()
	calls := 0
	var asked []string
	fieldWhoIn = func(_ context.Context, projects []string) map[string]FieldRules {
		calls++
		asked = append(asked, projects...)
		return map[string]FieldRules{a: {Dates: FieldAdmins}, b: {Status: FieldMembers}}
	}
	got, err := OfMany(context.Background(), uuid.NewString(), []*dgraphStruct.DgraphProject{
		{Uuid: a, IsProjectMember: 1}, {Uuid: b, IsProjectMember: 1}})
	if err != nil || calls != 1 || len(asked) != 2 {
		t.Fatalf("%d calls for %v (%v), want one for both", calls, asked, err)
	}
	if got[a].FieldWho != (FieldRules{Dates: FieldAdmins}) || got[b].FieldWho != (FieldRules{Status: FieldMembers}) {
		t.Errorf("each project's own rules: %+v / %+v", got[a].FieldWho, got[b].FieldWho)
	}
	calls = 0
	if _, err := OfMany(context.Background(), "not a person", []*dgraphStruct.DgraphProject{{Uuid: a, IsProjectMember: 1}}); err != nil || calls != 0 {
		t.Errorf("someone who isn't a person read rules: %d calls (%v)", calls, err)
	}
}

// A bulk change a field rule refuses in two projects writes its rows, one
// per project with its refused_count, in ONE hand-over (the 7th check: no
// write per project); the same change again in the window writes nothing.
func TestABulkRefusalInTwoProjectsIsOneWrite(t *testing.T) {
	fieldWorld(t, string(RoleMember), FieldRules{Planning: FieldAdmins}, false, false)
	old := recordRefusals
	refused.Purge()
	t.Cleanup(func() { recordRefusals = old; refused.Purge() })
	var writes [][]RefusalRow
	recordRefusals = func(_ context.Context, rows []RefusalRow) { writes = append(writes, rows) }
	a := &dgraphStruct.DgraphProject{Uuid: uuid.NewString(), IsProjectMember: 1}
	b := &dgraphStruct.DgraphProject{Uuid: uuid.NewString(), IsProjectMember: 1}
	ts := []*dgraphStruct.DgraphTask{{Uuid: uuid.NewString(), Project: a}, {Uuid: uuid.NewString(), Project: a}, {Uuid: uuid.NewString(), Project: b}}
	who := uuid.NewString()
	if got := CheckTasks(context.Background(), who, "0x1", ts, NeedSetPlan); len(got) != 3 {
		t.Fatalf("planning kept to admins: %d of 3 refused", len(got))
	}
	if len(writes) != 1 || len(writes[0]) != 2 {
		t.Fatalf("%d writes (%v), want one carrying a row per project", len(writes), writes)
	}
	counts := map[any]any{}
	for _, r := range writes[0] {
		counts[r.Metadata["project_uuid"]] = r.Metadata["refused_count"]
		if r.Actor != who || r.Metadata["group"] != FieldPlanning {
			t.Errorf("row %+v", r)
		}
	}
	if counts[a.Uuid] != 2 || counts[b.Uuid] != 1 {
		t.Errorf("refused_count by project: %v", counts)
	}
	CheckTasks(context.Background(), who, "0x1", ts, NeedSetPlan)
	if len(writes) != 1 {
		t.Errorf("the same refusal in the window wrote again: %d writes", len(writes))
	}
	if got := CheckTasks(context.Background(), who, "0x1", ts, NeedSetStatus); len(got) != 0 || len(writes) != 1 {
		t.Errorf("an open group refused %d tasks or wrote (%d writes)", len(got), len(writes))
	}
}
