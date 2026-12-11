package models

import (
	"strings"

	"github.com/google/uuid"
)

// ReaderProjectsVar is the query block TASK_BLOCKED_OPEN needs (DG10b): the
// variable readerProjects, every project the reader (a user uuid) is in, by a
// member or an admin edge. A query that counts blocked tasks puts it at its
// top level. Anyone else (no reader, or not a uuid) is in no project, so
// nothing counts for them: the count fails closed.
func ReaderProjectsVar(readerUUID string) string {
	reader := ""
	if id, err := uuid.Parse(strings.TrimSpace(readerUUID)); err == nil {
		reader = id.String()
	}
	return `
				var(func: eq(user_uuid, "` + reader + `")) { readerInProject as ~project_members readerRunsProject as ~project_admins }
				readerProjects as var(func: uid(readerInProject, readerRunsProject))`
}

// ReaderMayRead is domain/Task's read rule (TaskReader.MayRead,
// taskReaders.go:249) as a task filter for the reader whose uid me names (a
// query variable such as "$userDgraphUID"): the assignee reads it in its
// project or not, a project's members and admins read its tasks
// (readerProjects, ReaderProjectsVar), and a task in no project is its
// creator's. Restricted tasks are taskread's (its Mark), on top. A list that
// carries it lists, and counts, only what its reader may open now; the
// parity test (tests/integration l33_my_work_test.go) holds it to MayRead.
func ReaderMayRead(me string) string {
	return `(uid_in(task_assignee, ` + me + `) OR uid_in(task_project, uid(readerProjects)) OR (NOT has(task_project) AND uid_in(task_created_by, ` + me + `)))`
}
