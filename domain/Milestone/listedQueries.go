// Package domain holds query text over milestones and task_milestones
// (migration 531) that models/postgres/Milestone runs through models/pgexec.
package domain

// OfTasks is the live milestone each of tasks $1 (uuid[]) is in: task, id
// and name, by task_milestones' primary key (task_uuid). A task in none, or
// in a deleted one, has no row.
const OfTasks = `SELECT tm.task_uuid, m.id, m.name FROM task_milestones tm
	JOIN milestones m ON m.id = tm.milestone_id AND m.deleted_at IS NULL
	WHERE tm.task_uuid = ANY($1)`
