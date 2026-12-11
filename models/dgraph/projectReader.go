package models

// A project as read for one person (IsProjectMember and IsProjectAdmin count
// that person), and what Work Access says they may do in it and its tasks
// (business/WorkAccess fills Access: the server's answer, never a guess the web
// makes).

// ReaderIsIn reports whether the person the project was read for is in it,
// as a member or one of its admins: they see its tasks and hear its topic.
func (p *DgraphProject) ReaderIsIn() bool {
	return p != nil && (p.IsProjectMember > 0 || p.IsProjectAdmin > 0)
}

// ProjectTriage is a project's triage as one who may read its queue sees it
// (project_triage): on, and how many wait that no snooze holds back. Never
// stored; laid on a project read for them, after the read. A project read
// always says how many wait, none as 0; New task's list (Triage LayTakes) says
// only that it is on, so its Waiting is nil and the field is left out.
type ProjectTriage struct {
	On      bool `json:"on"`
	Waiting *int `json:"waiting,omitempty"`
}

// ProjectAccess is what someone may do in a project, as the app shows it
// (project_access): their role, and each thing the rule lets them do. Never
// stored; set on a project read for them, after the read.
type ProjectAccess struct {
	// Role is admin, member, commenter or viewer; "" outside the project.
	Role string `json:"role"`
	// CustomRole is the id of the workspace's own role they hold there, over
	// Role (jira-14); "" for none.
	CustomRole string `json:"custom_role,omitempty"`
	View       bool   `json:"view"`
	Comment    bool   `json:"comment"`
	// CreateTasks makes tasks and sub-tasks.
	CreateTasks bool `json:"create_tasks"`
	// EditTasks is which tasks they change: all, those assigned to them
	// (assigned), or none.
	EditTasks string `json:"edit_tasks"`
	// DeleteTasks is which they delete or restore: all, those they made
	// (own), or none.
	DeleteTasks  string `json:"delete_tasks"`
	LogTime      bool   `json:"log_time"`
	PostUpdates  bool   `json:"post_updates"`
	AddFiles     bool   `json:"add_files"`
	Manage       bool   `json:"manage"`
	ManagePeople bool   `json:"manage_people"`
	Archive      bool   `json:"archive"`
	// MoveInto is, for each status with a rule on who moves tasks there,
	// whether the reader may (business/Approvals MoveInto): a board's read
	// only, never stored.
	MoveInto map[string]bool `json:"move_into,omitempty"`
}

// TaskAccess is what someone may do with one task (task_access): the
// project's rule applied to the task. Never stored.
type TaskAccess struct {
	Edit    bool `json:"edit"`
	Delete  bool `json:"delete"`
	Comment bool `json:"comment"`
	LogTime bool `json:"log_time"`
	// Restrict is whether they may choose who sees the task (WA2): its
	// project's admins, and its creator while they may change it.
	Restrict bool `json:"restrict"`
	// SetStatus, SetDates, SetAssignee and SetFields are whether they may
	// change its status, its start and due dates, its assignee and its custom
	// fields' values: with Edit unless the project's field rule keeps one,
	// and for its assignee who comments on its project, where members may
	// work.
	SetStatus   bool `json:"set_status"`
	SetDates    bool `json:"set_dates"`
	SetAssignee bool `json:"set_assignee"`
	SetFields   bool `json:"set_fields"`
	// SetPlan and SetContent are whether they may change its planning
	// (priority, labels, estimate, cycle, milestone) and its content (name,
	// description, files). Why words each group the project's field rule
	// keeps from them, by group (asana-14).
	SetPlan    bool              `json:"set_plan"`
	SetContent bool              `json:"set_content"`
	Why        map[string]string `json:"why,omitempty"`
}
