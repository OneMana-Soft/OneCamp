package Domain

// How a reader's tasks stand now, for the Inbox's Priority (linear-45 P3,
// business/Activity raiseStanding): one read for a page of the feed.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/taskread"
	"github.com/google/uuid"
)

// TaskStanding is how one open, live task stands for a reader, as the Inbox's
// Priority asks (business/Activity raiseStanding): when it is due, who it is
// assigned to, whether an open task the reader can see holds it up, and who
// is assigned the open tasks they can see that wait on it. It names no other
// task.
type TaskStanding struct {
	UUID string
	// Due is when it is due; zero when it has no due date.
	Due       time.Time
	Assignees []string
	// Blocked is that an open, live task the reader can see blocks it.
	Blocked bool
	// WaitingAssignees are the assignees of the open, live tasks the reader
	// can see that wait on it.
	WaitingAssignees []string
}

// standingMax is the most tasks one read asks after: a page of the feed holds
// far fewer notices.
const standingMax = 100

// standingSeen is an open, live task in a live project that the reader may
// see. Archiving or deleting a project leaves its tasks live and open, so the
// project's own deletion time counts too: liveProjects is the read's projects
// that are live (dgraphquery.Live, zero is live), and a task with no project
// is in none. Mark leaves room for the tasks hidden from the reader
// (models/taskread), filled for that reader.
const standingSeen = dgraphStruct.TASK_LIVE_FILTER + ` AND ` + dgraphStruct.TASK_OPEN_FILTER +
	` AND uid_in(task_project, uid(liveProjects)) ` + taskread.Mark

// taskStandingQuery is the one read of how a page's tasks stand (%s: their
// uuids): each open, live one in a live project the reader may see, its due
// date and assignee, whether such a task blocks it, and the assignees of such
// tasks that wait on it. The var blocks find which of the projects of those
// tasks, their blockers and their waiting tasks are live, in the same read. No
// name of any task is read. A var, not a const: dgraphquery.Live is a call.
var taskStandingQuery = `{
	page as var(func: eq(task_uuid, %s)) {
		blockedBy as task_blocked_by
		waitedOnBy as ~task_blocked_by
	}
	var(func: uid(page, blockedBy, waitedOnBy)) {
		task_project @filter(` + dgraphquery.Live("project_deleted_at") + `) { liveProjects as uid }
	}
	tasks(func: uid(page)) @filter(` + standingSeen + `) {
		task_uuid
		task_due_date
		task_assignee { user_uuid }
		blockers: task_blocked_by (first: 1) @filter(` + standingSeen + `) { task_uuid }
		waiting: ~task_blocked_by (first: 50) @filter(` + standingSeen + `) {
			task_assignee { user_uuid }
		}
	}
}`

type standingPerson struct {
	UUID string `json:"user_uuid"`
}

type standingRow struct {
	UUID     string          `json:"task_uuid"`
	Due      string          `json:"task_due_date"`
	Assignee *standingPerson `json:"task_assignee"`
	Blockers []struct {
		UUID string `json:"task_uuid"`
	} `json:"blockers"`
	Waiting []struct {
		Assignee *standingPerson `json:"task_assignee"`
	} `json:"waiting"`
}

// TaskStandings is how the tasks named stand for reader (a user uuid), read
// as them: only the open, live tasks they may see come back, and a blocker or
// a waiting task hidden from them counts for nothing. One graph read; ids that
// aren't uuids are dropped, and at most standingMax are asked after.
func TaskStandings(ctx context.Context, reader string, taskUUIDs []string) ([]TaskStanding, error) {
	ids := make([]string, 0, len(taskUUIDs))
	seen := map[string]bool{}
	for _, id := range taskUUIDs {
		u, err := uuid.Parse(strings.TrimSpace(id))
		if err != nil || seen[u.String()] || len(ids) == standingMax {
			continue
		}
		seen[u.String()] = true
		ids = append(ids, u.String())
	}
	if len(ids) == 0 {
		return nil, nil
	}
	// The request's one decision for reader (taskread.From), as notices.go's
	// task titles take it: the page's task notices already made it.
	tr, err := taskread.From(taskread.ActingFor(ctx, reader))
	if err != nil {
		return nil, err
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := dgexec.List[standingRow](ctx, tr.Fill(fmt.Sprintf(taskStandingQuery, list)), nil, "tasks")
	if err != nil {
		return nil, err
	}
	out := make([]TaskStanding, 0, len(rows))
	for _, r := range rows {
		s := TaskStanding{UUID: strings.ToLower(r.UUID), Blocked: len(r.Blockers) > 0}
		if due, err := time.Parse(time.RFC3339, r.Due); err == nil && due.Year() > 1970 {
			s.Due = due
		}
		if r.Assignee != nil && r.Assignee.UUID != "" {
			s.Assignees = append(s.Assignees, strings.ToLower(r.Assignee.UUID))
		}
		for _, w := range r.Waiting {
			if w.Assignee != nil && w.Assignee.UUID != "" {
				s.WaitingAssignees = append(s.WaitingAssignees, strings.ToLower(w.Assignee.UUID))
			}
		}
		out = append(out, s)
	}
	return out, nil
}
