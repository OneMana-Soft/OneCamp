package business

import (
	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// at is whether standing s holds at least role r in its project. Pure.
func (s Standing) at(r Role) bool { return s.Role != RoleNone && rank[s.Role] >= rank[r] }

// membersWork is whether the project lets its members do the work at all:
// "Admins only" keeps tasks with its admins, as before roles. Pure.
func (s Standing) membersWork() bool { return s.EditWho != EditAdmins }

// Can is whether someone with standing s may do n on the project. The one
// rule for a project; CanOnTask is the one for a task. A need their custom
// role adds is decided as a member's (customRoles.go). Pure.
func (s Standing) Can(n Need) bool {
	return s.can(n) || (s.adds(n) && s.asMember().can(n))
}

// can is Can by the role alone. Pure.
func (s Standing) can(n Need) bool {
	admin := s.Role == RoleAdmin
	switch n {
	case NeedView:
		return s.at(RoleViewer)
	case NeedComment:
		return s.at(RoleCommenter)
	case NeedCreateTask:
		return admin || (s.at(RoleMember) && s.membersWork())
	case NeedEditTask, NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields, NeedSetPlan, NeedSetContent:
		// On the project: may they change its tasks at all (all of them, or
		// those assigned to them)? CanOnTask decides a task, and its field
		// rules (asana-14).
		return admin || (s.at(RoleMember) && s.membersWork())
	case NeedDeleteTask:
		return admin || (s.at(RoleMember) && s.membersWork())
	case NeedLogTime, NeedPostUpdate, NeedAddFiles:
		// New work in the project: never while it is archived (it takes
		// nothing new until it is restored), from anyone.
		return !s.Archived && s.at(RoleMember)
	case NeedManagePeople, NeedArchive:
		return admin || s.Steward
	}
	// NeedManage, and anything else: its admins.
	return admin
}

// OnlyArchived is whether the project's being archived is all that refuses n
// to someone with standing s: n is refused now, and allowed with Archived
// cleared, as it will be once the project is restored. Pure.
//
// Refusal.Words tells only them that it is archived (on a task, by the
// task's rule, whatever the role: an assignee from outside the project
// logging time); anyone else it refuses n (a viewer asking a member's need,
// someone with no role changing a task) is told what n needs, as on a live
// project. A refusal with no role off a task (ArchivedRefusal) is told it is
// archived whenever it is.
func (s Standing) OnlyArchived(n Need) bool {
	return s.onlyArchivedBy(func(x Standing) bool { return x.Can(n) })
}

// onlyArchivedOnTask is OnlyArchived on a task with facts f, by its rule
// (CanOnTask): an assignee who views the project logs time on their task
// once it is restored. Pure.
func (s Standing) onlyArchivedOnTask(n Need, f TaskFacts) bool {
	return s.onlyArchivedBy(func(x Standing) bool { return x.CanOnTask(n, f) })
}

// onlyArchivedBy is whether can refuses s now and allows it with Archived
// cleared. Pure.
func (s Standing) onlyArchivedBy(can func(Standing) bool) bool {
	restored := s
	restored.Archived = false
	return s.Archived && !can(s) && can(restored)
}

// AddsTasks is whether someone with standing s may add tasks to the project
// now: whoever may make a task there (NeedCreateTask), and never in an
// archived one. New task's list and a template's use ask it. Pure.
func (s Standing) AddsTasks() bool { return !s.Archived && s.Can(NeedCreateTask) }

// CanOnTask is whether someone with standing s in a task's project, and facts f
// about the task, may do n on it. Pure.
//
// A member changes any task, or with "Members on tasks assigned to them" only
// those; deletes and restores only the tasks they made. A commenter who is a
// task's assignee changes its status, dates, assignee and field values, and
// nothing else of it, wherever members may work (worksOwnTask). A task's assignee
// outside the project reads it and logs time on it; a task in no project is
// its maker's to read.
//
// A restricted task (WA2) is for its project's admins, its assignee, its
// creator and the people granted on it: to anyone else it is as if it weren't
// there, so they may do nothing with it, reading included. Those let in act
// on it by their role as on any task.
//
// A need their custom role adds is decided as a member's, once they are let
// in: a custom role never lets anyone into a restricted task. Pure.
func (s Standing) CanOnTask(n Need, f TaskFacts) bool {
	if !s.LetIn(f) {
		return false
	}
	return s.canOnTask(n, f) || (s.adds(n) && s.asMember().canOnTask(n, f))
}

// canOnTask is CanOnTask by the role alone, for someone let in. Pure.
func (s Standing) canOnTask(n Need, f TaskFacts) bool {
	switch n {
	case NeedView, NeedLogTime:
		if f.Assignee || (s.ProjectUUID == "" && f.Creator) {
			// Reading always; logging time only while the project isn't
			// archived (a task in no project never is).
			return n == NeedView || !s.Archived
		}
	}
	if s.ProjectUUID == "" {
		return false
	}
	admin := s.Role == RoleAdmin
	switch n {
	case NeedEditTask:
		if admin {
			return true
		}
		return s.Can(NeedEditTask) && (s.EditWho != EditAssigned || f.Assignee)
	case NeedSetStatus, NeedSetDates, NeedSetAssignee, NeedSetFields:
		return (s.CanOnTask(NeedEditTask, f) || s.worksOwnTask(f)) && s.fieldOpen(n)
	case NeedSetPlan, NeedSetContent:
		return s.CanOnTask(NeedEditTask, f) && s.fieldOpen(n)
	case NeedDeleteTask:
		return admin || (s.Can(NeedDeleteTask) && f.Creator)
	}
	return s.Can(n)
}

// fieldGroup is the group of a task's fields that need n changes, "" for a
// need that changes none on its own. Pure.
func fieldGroup(n Need) string {
	switch n {
	case NeedSetStatus:
		return FieldStatus
	case NeedSetDates:
		return FieldDates
	case NeedSetAssignee:
		return FieldAssignee
	case NeedSetFields:
		return FieldValues
	case NeedSetPlan:
		return FieldPlanning
	case NeedSetContent:
		return FieldContent
	}
	return ""
}

// fieldOpen is whether the project's field rule for the group need n changes
// lets standing s change it (asana-14): its admins always; "Admins only"
// nobody else; "Members" its members; "Editors" (unset) whoever may change
// the task. It only narrows what CanOnTask allows, never widens it. A guest of
// the workspace meets it as a member at most, whatever their role, and a
// token meets it as its owner's token stands (asToken: at most a member).
// Pure.
func (s Standing) fieldOpen(n Need) bool {
	group := fieldGroup(n)
	if group == "" {
		return true
	}
	role := s.Role
	if s.Guest {
		role = Lower(role, RoleMember)
	}
	if role == RoleAdmin {
		return true
	}
	switch s.FieldWho.Of(group) {
	case FieldAdmins:
		return false
	case FieldMembers:
		return rank[role] >= rank[RoleMember]
	}
	return true
}

// worksOwnTask is the assignee's own-task rights (P1-A): a commenter who is
// the task's assignee, in a live project whose members may work. A commenter
// never exceeds a member, so under "Admins only" it is nothing. Pure.
func (s Standing) worksOwnTask(f TaskFacts) bool {
	return s.Role == RoleCommenter && f.Assignee && !s.Archived && s.membersWork()
}

// LetIn is whether someone with standing s may see the task at all: always,
// unless it is restricted and they are none of its project's admins, its
// assignee, its creator or the people granted on it. Pure.
func (s Standing) LetIn(f TaskFacts) bool {
	return !f.Restricted || s.Role == RoleAdmin || f.Assignee || f.Creator || f.Granted
}

// Reasons, as codes the web app words (accessBusiness.Decision.Reasons).
const (
	ReasonAdmin     = "admin"
	ReasonMember    = "member"
	ReasonCommenter = "commenter"
	ReasonViewer    = "viewer"
	ReasonAssignee  = "assignee"
	ReasonCreator   = "creator"
	ReasonOwner     = "owner"
	// ReasonGranted is someone let into a restricted task by name.
	ReasonGranted = "granted"
)

// ProjectLevel is the Access Resolver's level for standing s on the project:
// full to run it, edit to do its work, comment, view or none, by the rule.
// Pure.
func (s Standing) ProjectLevel() accessBusiness.Level {
	return levelBy(func(n Need) bool { return s.Can(n) })
}

// TaskLevel is the Access Resolver's level for standing s and facts f on a
// task, by the rule. Pure.
func (s Standing) TaskLevel(f TaskFacts) accessBusiness.Level {
	return levelBy(func(n Need) bool { return s.CanOnTask(n, f) })
}

// levelBy maps what the rule allows onto the resolver's levels. Pure.
func levelBy(can func(Need) bool) accessBusiness.Level {
	switch {
	case can(NeedManage):
		return accessBusiness.LevelFull
	case can(NeedEditTask):
		return accessBusiness.LevelEdit
	case can(NeedComment):
		return accessBusiness.LevelComment
	case can(NeedView):
		return accessBusiness.LevelView
	}
	return accessBusiness.LevelNone
}

// reasonsFor names where standing s comes from, for a task with facts f (nil
// for the project itself). Pure.
func reasonsFor(s Standing, f *TaskFacts) []string {
	var out []string
	if s.Role != RoleNone {
		out = append(out, string(s.Role))
	}
	if f != nil && f.Assignee {
		out = append(out, ReasonAssignee)
	}
	if f != nil && f.Creator && s.ProjectUUID == "" {
		out = append(out, ReasonCreator)
	}
	if f != nil && f.Restricted && f.Granted {
		out = append(out, ReasonGranted)
	}
	return out
}

// Who may make projects in a team (projects.create.who).
const (
	MakeTeamAdmins  = "team_admins"
	MakeTeamMembers = "team_members"
)

// MayMakeProjects is whether someone may make projects in team, as read for
// them (its admin and member counts are theirs), when the workspace's "Who
// can make projects" is who: the team's admins always, and with
// MakeTeamMembers everyone in it. A deleted team makes nothing. Pure.
func MayMakeProjects(team *dgraphStruct.DgraphTeam, who string) bool {
	if team == nil || helpers.IsSoftDeleted(team.DeletedAt) {
		return false
	}
	return team.IsAdmin > 0 || (who == MakeTeamMembers && team.IsMember > 0)
}
