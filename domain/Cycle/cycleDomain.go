// Package domain (Cycle) is the query text that says whether a project runs
// its cycles on a schedule: models/postgres/Cycle reads it before it lets a
// project's cycles run side by side (SetParallel), and a task's status write
// returns it (domain/Task TouchForStatus) so a task that starts in a project
// with no schedule reads no schedule to join a cycle (business/Cycle
// startedJoinsCycle). One text, so the two never disagree.
package domain

// Scheduled is whether the project the parameter project names (a
// placeholder such as "$1") has a cycle schedule, as a boolean SQL
// expression.
func Scheduled(project string) string {
	return `EXISTS (SELECT 1 FROM cycle_schedules WHERE project_uuid = ` + project + `)`
}

// CurrentAmong is which of the tasks $1 (uuids) are in a current cycle at
// $2: a live cycle that has started, not ended and not been completed
// (business/Cycle State "current"). task_cycles' key (task_uuid) serves it:
// one read for a whole list (My work's focus order).
const CurrentAmong = `SELECT tc.task_uuid FROM task_cycles tc
	  JOIN project_cycles c ON c.id = tc.cycle_id AND c.deleted_at IS NULL
	 WHERE tc.task_uuid = ANY($1::uuid[]) AND c.completed_at IS NULL AND c.starts_at <= $2 AND c.ends_at > $2`
