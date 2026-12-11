package business

import "errors"

// ErrNotAllowed is something the person may see but not do: every Refusal is
// one (errors.Is). Someone outside a project isn't refused, they find nothing:
// the caller answers them as it answers a project that isn't there.
var ErrNotAllowed = errors.New("work: that isn't yours to do here")

// Refusal says why someone may not do a need, in their words.
type Refusal struct {
	Need     Need
	Standing Standing
	// Group is the group of a task's fields whose project rule alone refused
	// it (asana-14), "" when they couldn't change the task anyway.
	Group string
	// Facts are the task's, for a refusal on a task (checkTask); nil on the
	// project.
	Facts *TaskFacts
}

func (r *Refusal) Error() string { return r.Words() }

// Is makes every Refusal ErrNotAllowed.
func (r *Refusal) Is(target error) bool { return target == ErrNotAllowed }

// Check is nil when standing s may do n on the project, else a Refusal.
func (s Standing) Check(n Need) error {
	if s.Can(n) {
		return nil
	}
	return &Refusal{Need: n, Standing: s}
}

// ArchivedRefusal is the Refusal of n in an archived project, for a rule other
// than the role rule (Can) that finds the project archived: an upload into it,
// a link to one of its tasks. It has no role and no task facts, so it is told
// it is archived.
func ArchivedRefusal(n Need) error {
	return &Refusal{Need: n, Standing: Standing{Archived: true}}
}

// checkTask is nil when standing s may do n on a task with facts f, else a
// Refusal.
func (s Standing) checkTask(n Need, f TaskFacts) error {
	if s.CanOnTask(n, f) {
		return nil
	}
	return &Refusal{Need: n, Standing: s, Group: s.closedBy(n, f), Facts: &f}
}

// closedBy is the group of a task's fields whose project rule alone keeps
// standing s from n on a task with facts f, "" when they couldn't do n there
// with no rule either. Pure.
func (s Standing) closedBy(n Need, f TaskFacts) string {
	open := s
	open.FieldWho = FieldRules{}
	if s.CanOnTask(n, f) || !open.CanOnTask(n, f) {
		return ""
	}
	return fieldGroup(n)
}

// fieldPhrase is a group of a task's fields, as a refusal names it.
var fieldPhrase = map[string]string{
	FieldStatus:   "the status",
	FieldDates:    "the due and start dates",
	FieldAssignee: "the assignee",
	FieldValues:   "the custom field values",
	FieldPlanning: "the priority, labels, estimate, cycle and milestone",
	FieldContent:  "the name, description and files",
}

// archivedWords is what someone is told when an archived project's tasks
// would change: it is read-only until restored.
const archivedWords = "This project is archived, so its tasks can't change. Restore it first."

// Told is what someone with standing s, refused n at a door with its own
// words for what n asks (doorWords; "" for none), is told: the archived words
// when only the project's being archived refuses them, else the door's
// words, else the rule's (Words). Pure.
func (s Standing) Told(n Need, doorWords string) string {
	r := &Refusal{Need: n, Standing: s}
	if w := r.archived(); w != "" {
		return w
	}
	if doorWords != "" {
		return doorWords
	}
	return r.Words()
}

// archived is the archived words for r's need when the project's being
// archived is what refuses it (archiveRefuses), else "". Pure.
func (r *Refusal) archived() string {
	if !r.archiveRefuses() {
		return ""
	}
	switch r.Need {
	case NeedEditTask, NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent, NeedLogTime:
		return archivedWords
	case NeedPostUpdate:
		return "This project is archived, so it takes no new updates. Restore it first."
	case NeedAddFiles:
		return "This project is archived, so it takes no new files. Restore it first."
	}
	return ""
}

// archiveRefuses is whether the project's being archived is what refuses r:
// only when restoring the project would allow the need (OnlyArchived). On a
// task (Facts) that is by the task's rule, whatever the role, so it is read
// before the role: someone with no role, its assignee from outside included,
// is told it is archived only where restoring would let them act (logging
// time on their task), else the role's words. Off a task, with no role
// (ArchivedRefusal: a rule other than Can found the project archived), it is
// whenever the project is archived. Pure.
func (r *Refusal) archiveRefuses() bool {
	s := r.Standing
	switch {
	case r.Facts != nil:
		return s.onlyArchivedOnTask(r.Need, *r.Facts)
	case s.Role == RoleNone:
		return s.Archived
	}
	return s.OnlyArchived(r.Need)
}

// ruleGroup is the group of a task's fields whose project rule alone refuses
// r, for its words: Group, or on an archived project the group whose rule
// would refuse it once restored (closedBy keeps the archive, so there it
// finds none; Group, which the audit rows read, stays as closedBy found it).
// "" off a task. Pure.
func (r *Refusal) ruleGroup() string {
	if r.Group != "" || !r.Standing.Archived || r.Facts == nil {
		return r.Group
	}
	restored := r.Standing
	restored.Archived = false
	return restored.closedBy(r.Need, *r.Facts)
}

// Words is what someone refused is told: that the project is archived when
// only that refuses them, else the field rule when only it does (ruleGroup),
// else who can do it, or what they can do instead. Pure.
func (r *Refusal) Words() string {
	if w := r.archived(); w != "" {
		return w
	}
	s := r.Standing
	if g := r.ruleGroup(); g != "" {
		switch s.FieldWho.Of(g) {
		case FieldAdmins:
			return "In this project only its admins change " + fieldPhrase[g] + "."
		case FieldMembers:
			return "In this project only its members change " + fieldPhrase[g] + "."
		}
	}
	reader := s.Role == RoleViewer || s.Role == RoleCommenter
	switch r.Need {
	case NeedView:
		return "Project not found"
	case NeedComment:
		return "You can see this project but not comment in it."
	case NeedCreateTask:
		if reader {
			return "You can see this project but not add tasks to it."
		}
		return "Only this project's admins add tasks to it."
	case NeedEditTask, NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent:
		switch {
		case reader:
			return "You can see this task but not change it."
		case s.Role == RoleMember && s.EditWho == EditAssigned:
			return "In this project you can change only the tasks assigned to you."
		}
		return "Only this project's admins change its tasks."
	case NeedDeleteTask:
		switch {
		case reader:
			return "You can see this task but not delete it."
		case s.Role == RoleMember && s.membersWork():
			return "You can delete only the tasks you made. Ask one of the project's admins to delete this one."
		}
		return "Only this project's admins delete its tasks."
	case NeedLogTime:
		return "Only the people who work in this project log time on its tasks."
	case NeedPostUpdate:
		return "Only the people who work in this project post its updates."
	case NeedAddFiles:
		return "Only the people who work in this project add files to it."
	case NeedManagePeople:
		return "Only the project's admins can change who is in it."
	case NeedArchive:
		return "Only the project's admins and its team's admins can archive it."
	}
	return "Only the project's admins can change its settings."
}
