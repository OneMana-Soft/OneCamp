package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// V-1491: an archived project takes no new files, updates or logged time
// until it is restored, from anyone; a live one's members still do all three.
// Adding a file used to pass for a member of an archived project, and the
// add then un-archived it in Postgres only.
func TestAnArchivedProjectTakesNoFilesUpdatesOrTime(t *testing.T) {
	const p = "00000000-0000-0000-0000-00000000c3a1"
	for _, n := range []Need{NeedAddFiles, NeedPostUpdate, NeedLogTime} {
		for _, r := range []Role{RoleMember, RoleAdmin} {
			archived := Standing{ProjectUUID: p, Role: r, Archived: true}
			err := archived.Check(n)
			if err == nil {
				t.Errorf("need %v, role %v: an ARCHIVED project allows it", n, r)
			} else if !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "archived") || !strings.Contains(err.Error(), "Restore it first") {
				t.Errorf("need %v, role %v: refused with %q, want the archived words", n, r, err.Error())
			}
			if live := (Standing{ProjectUUID: p, Role: r}); live.Check(n) != nil {
				t.Errorf("need %v, role %v: a live project refuses it: %v", n, r, live.Check(n))
			}
		}
	}
	// An assignee from outside the project logs time on its task while it is
	// live, and not once it is archived.
	f := TaskFacts{Assignee: true}
	if (Standing{ProjectUUID: p}).checkTask(NeedLogTime, f) != nil {
		t.Error("an assignee from outside can't log time on a live project's task")
	}
	if (Standing{ProjectUUID: p, Archived: true}).checkTask(NeedLogTime, f) == nil {
		t.Error("an assignee logs time on an ARCHIVED project's task")
	}
	// Reading is untouched.
	if (Standing{ProjectUUID: p, Archived: true}).checkTask(NeedView, f) != nil {
		t.Error("an assignee can't read an archived project's task")
	}
}

// V-1690: the archived words are for whoever only the archive refuses: those
// who could do the need once the project is restored. A viewer or commenter
// asking a member's need, a member asking an admin's, and someone outside the
// project are refused as on a live project; on a live project, nobody is.
func TestOnlyTheArchiveRefusesThoseItsArchivedWordsAreFor(t *testing.T) {
	const p = "00000000-0000-0000-0000-00000000c3a2"
	for _, c := range []struct {
		role Role
		need Need
		want bool
	}{
		{RoleAdmin, NeedPostUpdate, true},
		{RoleMember, NeedPostUpdate, true},
		{RoleMember, NeedLogTime, true},
		{RoleAdmin, NeedAddFiles, true},
		{RoleViewer, NeedPostUpdate, false},
		{RoleCommenter, NeedPostUpdate, false},
		{RoleNone, NeedPostUpdate, false},
		{RoleMember, NeedManage, false},
		// The archive doesn't refuse an admin's own need: nothing to say.
		{RoleAdmin, NeedManage, false},
		{RoleViewer, NeedView, false},
	} {
		if got := (Standing{ProjectUUID: p, Role: c.role, Archived: true}).OnlyArchived(c.need); got != c.want {
			t.Errorf("archived, role %v, need %v: OnlyArchived %v, want %v", c.role, c.need, got, c.want)
		}
		if (Standing{ProjectUUID: p, Role: c.role}).OnlyArchived(c.need) {
			t.Errorf("live, role %v, need %v: OnlyArchived on a live project", c.role, c.need)
		}
	}
	// A team admin outside the project's roles posts no updates, live or not.
	if (Standing{ProjectUUID: p, Steward: true, Archived: true}).OnlyArchived(NeedPostUpdate) {
		t.Error("a team admin with no role is told the archive refuses an update")
	}
}

// V-1692: what each role is told when an archived project refuses it, word
// for word. Whoever only its archive refuses (an admin or member asking new
// work of it; an assignee logging time on their task) is told it is archived
// and to restore it; a viewer or commenter is told what the need asks, as on
// a live project, never that it is archived: restoring it wouldn't help them.
// A refusal with no role (ArchivedRefusal: a rule other than the role rule
// found the project archived) keeps the archived words.
func TestAnArchivedProjectTellsEachRoleTheWordsThatFitIt(t *testing.T) {
	const p = "00000000-0000-0000-0000-00000000c3a3"
	const (
		noUpdates = "This project is archived, so it takes no new updates. Restore it first."
		noFiles   = "This project is archived, so it takes no new files. Restore it first."
		noChange  = "This project is archived, so its tasks can't change. Restore it first."
		posters   = "Only the people who work in this project post its updates."
		adders    = "Only the people who work in this project add files to it."
		loggers   = "Only the people who work in this project log time on its tasks."
	)
	// Each need an archive refuses, with its archived words and its need's.
	needs := []struct {
		need             Need
		archived, needed string
	}{
		{NeedPostUpdate, noUpdates, posters},
		{NeedAddFiles, noFiles, adders},
		{NeedLogTime, noChange, loggers},
	}
	for _, n := range needs {
		for _, r := range []Role{RoleViewer, RoleCommenter, RoleMember, RoleAdmin} {
			for _, archived := range []bool{false, true} {
				s := Standing{ProjectUUID: p, Role: r, Archived: archived}
				err := s.Check(n.need)
				worker := r == RoleMember || r == RoleAdmin
				switch {
				case worker && !archived:
					if err != nil {
						t.Errorf("role %v, need %v, live: refused %q", r, n.need, err.Error())
					}
				case worker:
					if err == nil || err.Error() != n.archived {
						t.Errorf("role %v, need %v, archived: told %v, want %q", r, n.need, err, n.archived)
					}
				default:
					if err == nil || err.Error() != n.needed {
						t.Errorf("role %v, need %v, archived %v: told %v, want %q", r, n.need, archived, err, n.needed)
					}
				}
			}
		}
	}
	// Needs the archive doesn't refuse keep their words, archived or not.
	for _, c := range []struct {
		role  Role
		need  Need
		words string
	}{
		{RoleViewer, NeedComment, "You can see this project but not comment in it."},
		{RoleCommenter, NeedCreateTask, "You can see this project but not add tasks to it."},
		{RoleMember, NeedManage, "Only the project's admins can change its settings."},
	} {
		for _, archived := range []bool{false, true} {
			if err := (Standing{ProjectUUID: p, Role: c.role, Archived: archived}).Check(c.need); err == nil || err.Error() != c.words {
				t.Errorf("role %v, need %v, archived %v: told %v, want %q", c.role, c.need, archived, err, c.words)
			}
		}
	}

	// On a task, by the task's rule: an assignee who views the project logs
	// time on their task once it is restored, so only its archive refuses
	// them; changing a task was never a viewer's, nor, under "Members on tasks
	// assigned to them", a member's on someone else's task.
	mine, theirs := TaskFacts{Assignee: true}, TaskFacts{}
	for _, c := range []struct {
		what  string
		s     Standing
		need  Need
		f     TaskFacts
		words string
	}{
		{"a viewer logs time on their task", Standing{ProjectUUID: p, Role: RoleViewer, Archived: true}, NeedLogTime, mine, noChange},
		{"a commenter logs time on their task", Standing{ProjectUUID: p, Role: RoleCommenter, Archived: true}, NeedLogTime, mine, noChange},
		{"a member logs time", Standing{ProjectUUID: p, Role: RoleMember, Archived: true}, NeedLogTime, theirs, noChange},
		{"a viewer logs time on a task not theirs", Standing{ProjectUUID: p, Role: RoleViewer, Archived: true}, NeedLogTime, theirs, loggers},
		{"a viewer changes a task", Standing{ProjectUUID: p, Role: RoleViewer, Archived: true}, NeedEditTask, theirs, "You can see this task but not change it."},
		{"a member changes someone else's task", Standing{ProjectUUID: p, Role: RoleMember, Archived: true, EditWho: EditAssigned}, NeedEditTask, theirs,
			"In this project you can change only the tasks assigned to you."},
		// With no role: an assignee from outside it logs time on their task
		// once it is restored, so only its archive refuses them; changing
		// the task never was theirs, so the edit door gives the role's
		// words and never says it is archived (V-1692 F2).
		{"an assignee from outside logs time", Standing{ProjectUUID: p, Archived: true}, NeedLogTime, mine, noChange},
		{"an assignee from outside changes their task", Standing{ProjectUUID: p, Archived: true}, NeedEditTask, mine,
			"Only this project's admins change its tasks."},
	} {
		if err := c.s.checkTask(c.need, c.f); err == nil || err.Error() != c.words {
			t.Errorf("%s in an archived project: told %v, want %q", c.what, err, c.words)
		}
	}
	// A rule other than the role rule that finds the project archived (an
	// upload into it, a link to one of its tasks) says so, whoever asked: it
	// has no task facts, so it is told whenever the project is archived.
	if got := ArchivedRefusal(NeedAddFiles).Error(); got != noFiles {
		t.Errorf("an upload into an archived project: told %q, want %q", got, noFiles)
	}
	for _, n := range []Need{NeedEditTask, NeedSetStatus, NeedSetContent, NeedLogTime} {
		if got := ArchivedRefusal(n).Error(); got != noChange {
			t.Errorf("need %v, a rule other than the role rule, archived: told %q, want %q", n, got, noChange)
		}
	}

	// At a door with its own words for what the need asks (Told, as
	// ProjectAccess.Allow answers): those words, unless only the archive
	// refuses them; at one without, the rule's.
	const door = "Only the project's admins and the members who post its updates can change its plan."
	for _, c := range []struct {
		role      Role
		archived  bool
		need      Need
		doorWords string
		want      string
	}{
		{RoleAdmin, true, NeedPostUpdate, door, noUpdates},
		{RoleMember, true, NeedPostUpdate, door, noUpdates},
		{RoleViewer, true, NeedPostUpdate, door, door},
		{RoleCommenter, true, NeedPostUpdate, door, door},
		{RoleViewer, false, NeedPostUpdate, door, door},
		{RoleMember, true, NeedManage, "Only the project's admins choose its lead.", "Only the project's admins choose its lead."},
		{RoleMember, true, NeedAddFiles, "", noFiles},
		{RoleViewer, true, NeedAddFiles, "", adders},
		{RoleCommenter, true, NeedPostUpdate, "", posters},
	} {
		if got := (Standing{ProjectUUID: p, Role: c.role, Archived: c.archived}).Told(c.need, c.doorWords); got != c.want {
			t.Errorf("role %v, need %v, archived %v, door %q: told %q, want %q", c.role, c.need, c.archived, c.doorWords, got, c.want)
		}
	}
}

// V-1692 (MAIN 19:0x 1 Dec): every standing's answer and words on each need
// an archive changes, while the project is live and once it is archived, by
// the rule its doors ask (checkTask, through CheckTaskOn, for a task's needs;
// Check for the project's). The archive changes only words: who may act is
// the same as before V-1692 for everyone. A "DECISION" failure is a changed
// allow or refuse; a "WORDS" failure, changed words.
func TestEachStandingsAnswerAndWordsOnTheNeedsAnArchiveChanges(t *testing.T) {
	const p = "00000000-0000-0000-0000-00000000c3a4"
	const (
		noChange  = "This project is archived, so its tasks can't change. Restore it first."
		noUpdates = "This project is archived, so it takes no new updates. Restore it first."
		noFiles   = "This project is archived, so it takes no new files. Restore it first."
		seeTask   = "You can see this task but not change it."
		onlyMine  = "In this project you can change only the tasks assigned to you."
		admins    = "Only this project's admins change its tasks."
		loggers   = "Only the people who work in this project log time on its tasks."
		posters   = "Only the people who work in this project post its updates."
		adders    = "Only the people who work in this project add files to it."
	)
	mine, theirs := TaskFacts{Assignee: true}, TaskFacts{}
	standings := []struct {
		who string
		s   Standing
		f   TaskFacts
	}{
		{"admin", Standing{Role: RoleAdmin}, theirs},
		{"member", Standing{Role: RoleMember}, theirs},
		{"member, assigned only, own task", Standing{Role: RoleMember, EditWho: EditAssigned}, mine},
		{"member, assigned only, another's task", Standing{Role: RoleMember, EditWho: EditAssigned}, theirs},
		{"viewer", Standing{Role: RoleViewer}, theirs},
		{"commenter", Standing{Role: RoleCommenter}, theirs},
		{"viewer-assignee", Standing{Role: RoleViewer}, mine},
		{"commenter-assignee", Standing{Role: RoleCommenter}, mine},
		// With no role: the handlers answer anyone outside the project "not
		// found" before any of these (the integration's oz), save a task's
		// assignee from outside it, who sees their task. Restoring the
		// project would not let them change it, so they hear the role's
		// words and never that it is archived; they log time on their task
		// once it is restored, so that is where they are told (V-1692 F2).
		{"no role", Standing{}, theirs},
		{"no-role assignee", Standing{}, mine},
	}
	// The whole task, and its planning and content (asana-14): a member's to
	// change, archived or not, so no role's words change.
	wholeTask := map[string][2]string{
		"admin": {"", ""}, "member": {"", ""},
		"member, assigned only, own task":       {"", ""},
		"member, assigned only, another's task": {onlyMine, onlyMine},
		"viewer":                                {seeTask, seeTask}, "commenter": {seeTask, seeTask},
		"viewer-assignee": {seeTask, seeTask}, "commenter-assignee": {seeTask, seeTask},
		"no role": {admins, admins}, "no-role assignee": {admins, admins},
	}
	// A task's parts (V-1693): an assigned commenter changes them on their
	// own task while the project is live, so once it is archived only the
	// archive refuses them and they are told so; whoever the role or the
	// task's rule refuses keeps those words.
	taskPart := map[string][2]string{
		"admin": {"", ""}, "member": {"", ""},
		"member, assigned only, own task":       {"", ""},
		"member, assigned only, another's task": {onlyMine, onlyMine},
		"viewer":                                {seeTask, seeTask}, "commenter": {seeTask, seeTask},
		"viewer-assignee": {seeTask, seeTask}, "commenter-assignee": {"", noChange},
		"no role": {admins, admins}, "no-role assignee": {admins, admins},
	}
	// Per standing, [live, archived]: "" is allowed, else the words refused.
	needs := []struct {
		need Need
		task bool
		want map[string][2]string
	}{
		{NeedEditTask, true, wholeTask},
		{NeedSetStatus, true, taskPart},
		{NeedSetDates, true, taskPart},
		{NeedSetAssignee, true, taskPart},
		{NeedSetFields, true, taskPart},
		{NeedSetPlan, true, wholeTask},
		{NeedSetContent, true, wholeTask},
		{NeedLogTime, true, map[string][2]string{
			"admin": {"", noChange}, "member": {"", noChange},
			"member, assigned only, own task":       {"", noChange},
			"member, assigned only, another's task": {"", noChange},
			"viewer":                                {loggers, loggers}, "commenter": {loggers, loggers},
			"viewer-assignee": {"", noChange}, "commenter-assignee": {"", noChange},
			"no role": {loggers, loggers}, "no-role assignee": {"", noChange},
		}},
		{NeedPostUpdate, false, map[string][2]string{
			"admin": {"", noUpdates}, "member": {"", noUpdates},
			"member, assigned only, own task":       {"", noUpdates},
			"member, assigned only, another's task": {"", noUpdates},
			"viewer":                                {posters, posters}, "commenter": {posters, posters},
			"viewer-assignee": {posters, posters}, "commenter-assignee": {posters, posters},
			"no role": {posters, noUpdates}, "no-role assignee": {posters, noUpdates},
		}},
		{NeedAddFiles, false, map[string][2]string{
			"admin": {"", noFiles}, "member": {"", noFiles},
			"member, assigned only, own task":       {"", noFiles},
			"member, assigned only, another's task": {"", noFiles},
			"viewer":                                {adders, adders}, "commenter": {adders, adders},
			"viewer-assignee": {adders, adders}, "commenter-assignee": {adders, adders},
			"no role": {adders, noFiles}, "no-role assignee": {adders, noFiles},
		}},
	}
	for _, n := range needs {
		for _, st := range standings {
			want, ok := n.want[st.who]
			if !ok {
				t.Fatalf("need %v: no row for %s", n.need, st.who)
			}
			for i, archived := range []bool{false, true} {
				s := st.s
				s.ProjectUUID, s.Archived = p, archived
				var err error
				if n.task {
					err = s.checkTask(n.need, st.f)
				} else {
					err = s.Check(n.need)
				}
				where := fmt.Sprintf("need %v, %s, archived %v", n.need, st.who, archived)
				switch {
				case (err == nil) != (want[i] == ""):
					t.Errorf("DECISION %s: refused %v (%v), want refused %v", where, err != nil, err, want[i] != "")
				case err != nil && !errors.Is(err, ErrNotAllowed):
					t.Errorf("DECISION %s: %v is not a refusal", where, err)
				case err != nil && err.Error() != want[i]:
					t.Errorf("WORDS %s: told %q, want %q", where, err.Error(), want[i])
				}
			}
		}
	}
}

// Every change of an archived project's task is refused, its status, dates,
// assignee, field values, planning and content as much as the task itself
// (asana-14), in the words of what refuses it (rule (B), V-1692): the
// commenter who is the task's assignee would change its status, dates,
// assignee and field values were the project live, so the archive is why and
// they are told so; its planning and content, and all of it to a viewer, are
// others' to change, so those words stay as on a live project.
func TestAnArchivedProjectsTaskChangesSayArchived(t *testing.T) {
	const p = "00000000-0000-0000-0000-00000000c3a1"
	const seeTask = "You can see this task but not change it."
	commenter := Standing{ProjectUUID: p, Role: RoleCommenter, EditWho: EditMembers, Archived: true}
	viewer := Standing{ProjectUUID: p, Role: RoleViewer, EditWho: EditMembers, Archived: true}
	for _, c := range []struct {
		need              Need
		commenter, viewer string
	}{
		{NeedEditTask, seeTask, seeTask},
		{NeedSetStatus, archivedWords, seeTask},
		{NeedSetDates, archivedWords, seeTask},
		{NeedSetAssignee, archivedWords, seeTask},
		{NeedSetFields, archivedWords, seeTask},
		{NeedSetPlan, seeTask, seeTask},
		{NeedSetContent, seeTask, seeTask},
	} {
		for s, want := range map[*Standing]string{&commenter: c.commenter, &viewer: c.viewer} {
			err := s.checkTask(c.need, TaskFacts{Assignee: true})
			if err == nil || err.Error() != want {
				t.Errorf("%v need %v: %v, want %q", s.Role, c.need, err, want)
			}
		}
	}
}

// An archived project with a field rule (asana-14 x V-1692): Words says the
// archive first, then the field rule, then the role. No refusal is both the
// archive's alone and the field rule's alone (the field rule is the same
// archived or restored, and the archive the same with the rule cleared), so
// the order of the two never shows. Whoever the archive doesn't refuse alone
// is told what refuses them once it is restored (rule (B)): an assigned
// commenter under a field rule hears the rule, archived or not. The second
// half holds both for every standing (each role, as a guest or not, a
// steward or not), rule, task (assignee, creator, both or neither; restricted,
// granted or deleted; in a project or in none) and need, on the group Words
// reads (ruleGroup) as well as the one the audit rows read (Group); the
// words are pinned here.
func TestAnArchivedProjectWithAFieldRuleSaysWhatRefusesIt(t *testing.T) {
	const p = "00000000-0000-0000-0000-00000000c3a5"
	const (
		noChange = "This project is archived, so its tasks can't change. Restore it first."
		seeTask  = "You can see this task but not change it."
		admins   = "Only this project's admins change its tasks."
	)
	mine := TaskFacts{Assignee: true}
	for _, c := range []struct {
		what  string
		s     Standing
		f     TaskFacts
		words string
	}{
		{"a member, the status for admins", Standing{Role: RoleMember, FieldWho: FieldRules{Status: FieldAdmins}}, mine,
			"In this project only its admins change the status."},
		{"an assigned commenter, the status for members", Standing{Role: RoleCommenter, FieldWho: FieldRules{Status: FieldMembers}}, mine,
			"In this project only its members change the status."},
		{"an assigned commenter, the status for admins", Standing{Role: RoleCommenter, FieldWho: FieldRules{Status: FieldAdmins}}, mine,
			"In this project only its admins change the status."},
		{"an assigned commenter, the dates for admins", Standing{Role: RoleCommenter, FieldWho: FieldRules{Dates: FieldAdmins}}, mine,
			noChange},
		{"a viewer-assignee, the status for members", Standing{Role: RoleViewer, FieldWho: FieldRules{Status: FieldMembers}}, mine,
			seeTask},
		{"no role, the status for admins", Standing{FieldWho: FieldRules{Status: FieldAdmins}}, mine, admins},
	} {
		s := c.s
		s.ProjectUUID, s.Archived = p, true
		if err := s.checkTask(NeedSetStatus, c.f); err == nil || err.Error() != c.words {
			t.Errorf("%s, archived, changes the status: told %v, want %q", c.what, err, c.words)
		}
	}

	roles := []Role{RoleNone, RoleViewer, RoleCommenter, RoleMember, RoleAdmin}
	var needs []Need
	for n := NeedView; n <= NeedSetContent; n++ {
		needs = append(needs, n)
	}
	// Every task: assignee, creator, deleted, restricted, granted, each on
	// or off.
	var facts []TaskFacts
	for b := 0; b < 32; b++ {
		facts = append(facts, TaskFacts{Assignee: b&1 != 0, Creator: b&2 != 0, Deleted: b&4 != 0, Restricted: b&8 != 0, Granted: b&16 != 0})
	}
	for _, project := range []string{p, ""} {
		for _, role := range roles {
			for _, guest := range []bool{false, true} {
				for _, steward := range []bool{false, true} {
					for _, who := range []string{FieldEditors, FieldMembers, FieldAdmins} {
						for _, edit := range []string{EditMembers, EditAssigned, EditAdmins} {
							for _, f := range facts {
								for _, n := range needs {
									for _, archived := range []bool{false, true} {
										s := Standing{ProjectUUID: project, Role: role, Guest: guest, Steward: steward, EditWho: edit, Archived: archived,
											FieldWho: FieldRules{Status: who, Dates: who, Assignee: who, Values: who, Planning: who, Content: who}}
										r, ok := s.checkTask(n, f).(*Refusal)
										if !ok {
											continue
										}
										if a := r.archived(); a != "" && (r.Group != "" || r.ruleGroup() != "") {
											t.Errorf("WORDS project %q, role %v, guest %v, steward %v, fields %q, edit %q, facts %+v, need %v, archived %v: the archive's and the %q rule's alone (Group %q)",
												project, role, guest, steward, who, edit, f, n, archived, r.ruleGroup(), r.Group)
										}
										restored := s
										restored.Archived = false
										if live := restored.checkTask(n, f); r.archived() == "" && live != nil && r.Error() != live.Error() {
											t.Errorf("WORDS project %q, role %v, guest %v, steward %v, fields %q, edit %q, facts %+v, need %v, archived %v: told %q, once restored %q",
												project, role, guest, steward, who, edit, f, n, archived, r.Error(), live.Error())
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

// The audit rows stay asana-14's (PROJ-LEAD-287, 1 Dec): a change an
// archived project refuses writes no projects.task.edit.refused row, though
// its words name the field rule that would refuse it once restored; the same
// change on the live project writes one.
func TestAnArchivedProjectsFieldRuleWritesNoRefusalRow(t *testing.T) {
	var rows []RefusalRow
	defer ObserveRefusalsForTest(func(r RefusalRow) { rows = append(rows, r) })()
	const (
		task  = "00000000-0000-0000-0000-00000000c3a7"
		words = "In this project only its members change the status."
	)
	s := Standing{ProjectUUID: "00000000-0000-0000-0000-00000000c3a6", Who: "00000000-0000-0000-0000-00000000c3a8",
		Role: RoleCommenter, FieldWho: FieldRules{Status: FieldMembers}, Archived: true}
	mine := TaskFacts{Assignee: true}
	if err := s.CheckTaskOn(context.Background(), NeedSetStatus, mine, task); err == nil || err.Error() != words {
		t.Errorf("archived: told %v, want %q", err, words)
	}
	if len(rows) != 0 {
		t.Errorf("archived: %d refusal rows (%+v), want none", len(rows), rows)
	}
	s.Archived = false
	if err := s.CheckTaskOn(context.Background(), NeedSetStatus, mine, task); err == nil || err.Error() != words {
		t.Errorf("live: told %v, want %q", err, words)
	}
	if len(rows) != 1 {
		t.Errorf("live: %d refusal rows, want one", len(rows))
	}
}
