package business

import workAccess "github.com/akashc777/OneCamp/business/WorkAccess"

// taskNeeds are the task tools whose write is one part of a task, which Work
// Access decides by its own need (a task's assignee who comments on its
// project may make them, P1-A). Keyed by tool name, as Access is derived.
var taskNeeds = map[string]workAccess.Need{
	"update_task_status": workAccess.NeedSetStatus,
	"set_task_due_date":  workAccess.NeedSetDates,
	"assign_task":        workAccess.NeedSetAssignee,
}

// TaskNeedOf is what a write by tool asks of a task: its own need, or a change
// (NeedEditTask). Pure.
func TaskNeedOf(tool string) workAccess.Need {
	if n, ok := taskNeeds[tool]; ok {
		return n
	}
	return workAccess.NeedEditTask
}
