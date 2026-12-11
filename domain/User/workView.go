package domain

import (
	"context"
	"errors"
	"fmt"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/taskread"
)

// WorkView is which of a person's tasks My work lists (linear-33): those
// given to them, those they made, or those they follow.
type WorkView string

const (
	WorkAssigned  WorkView = "assigned"
	WorkMade      WorkView = "made"
	WorkFollowing WorkView = "following"
)

// ErrUnknownWorkView is a view My work doesn't have.
var ErrUnknownWorkView = errors.New("unknown My work view")

// ParseWorkView is the view a request names; none is assigned.
func ParseWorkView(s string) (WorkView, error) {
	switch v := WorkView(s); v {
	case "":
		return WorkAssigned, nil
	case WorkAssigned, WorkMade, WorkFollowing:
		return v, nil
	}
	return "", ErrUnknownWorkView
}

// userTaskFields is a row of a person's task list.
var userTaskFields = `
						task_uuid
						task_name
						task_status
						task_custom_status
						task_custom_status_name
						task_due_date
						task_start_date
						task_label
						task_description
						task_priority
						task_estimate_minutes
						task_project {
							uid
							project_uuid
							project_name
							project_is_admin: count(project_admins @filter(uid($userDgraphUID)))
							project_is_member: count(project_members @filter(uid($userDgraphUID)))
						}
						task_assignee {
							uid
							user_uuid
							user_name
							user_profile_object_key
						}
						` + taskread.SubTaskCounts + `
						task_comment_count: count(task_comments @filter(` + dgraphquery.Live("comment_deleted_at") + `))
						` + dgraphStruct.TASK_BLOCKED_OPEN + `
						` + dgraphStruct.TASK_BLOCKING_OPEN + `
						task_team {
							team_name
							team_uuid
						}
						task_created_at`

// workListQuery is the one text of a person's task list ($id, and
// $userDgraphUID for their uid), after its header: the person is read once,
// a live one, and the view picks only where its tasks come from (the edge
// under the person, user_tasks or ~task_created_by, or for following a root
// of the tasks followed, a quoted uuid list, live ones only); the filters,
// count, order, page and fields are the same for all. Live tasks only, none
// in a deleted project (theirs or not). scoped adds the viewer's read rule
// (dgraphStruct.ReaderMayRead, the query needs readerProjects) to rows and
// count alike; taskread's Mark is left for Fill.
func workListQuery(view WorkView, followed, filterQuery, order, pageArgs string, scoped bool) string {
	mine, tasks := `user_tasks { work as uid }`, ""
	switch view {
	case WorkMade:
		mine = `~task_created_by { work as uid }`
	case WorkFollowing:
		mine = ""
		tasks = `work as var(func: eq(task_uuid, [` + followed + `])) @filter(` + dgraphquery.Live("task_deleted_at") + `)`
	}
	cond := dgraphquery.Live("task_deleted_at") + ` AND not uid_in(task_project, uid(archivedProjects)) AND not uid_in(task_project, uid(deadProjects))`
	if filterQuery != "" {
		cond += " AND " + filterQuery
	}
	if scoped {
		cond += " AND " + dgraphStruct.ReaderMayRead("$userDgraphUID")
	}
	cond += " " + taskread.Mark
	return fmt.Sprintf(`
				# The person whose list it is, a live one: their archived or deleted projects (whose tasks are not anyone's work any more) and, but for following, the view's own edge.
				var(func: eq(user_uuid, $id)) @filter(%s) {
					user_projects @filter(%s) { archivedProjects as uid }
					%s
				}
				%s
				var(func: uid(work)) { task_project @filter(%s) { deadProjects as uid } }
				user_task_count(func: uid(work)) @filter(%s) { count: count(uid) }
				user_tasks(func: uid(work), %s, %s) @filter(%s) {%s
				}`, dgraphquery.Live("user_deleted_at"), dgraphquery.Deleted("project_deleted_at"), mine, tasks, dgraphquery.Deleted("project_deleted_at"), cond, order, pageArgs, cond, userTaskFields)
}

type workAnswer struct {
	Count []struct {
		Count uint64 `json:"count"`
	} `json:"user_task_count"`
	Tasks []*dgraphStruct.DgraphTask `json:"user_tasks"`
}

// readWork runs one read of the list: in tx's snapshot, or on its own when
// tx is nil (dgexec.Read, dgexec.ReadIn). inSnapshot runs the reads of every
// page in one snapshot (dgexec.InSnapshot). Seams for tests.
var (
	readWork = func(ctx context.Context, tx *dgexec.Txn, q string, vars map[string]string) (workAnswer, error) {
		if tx == nil {
			return dgexec.Read[workAnswer](ctx, q, vars)
		}
		return dgexec.ReadIn[workAnswer](tx, q, vars)
	}
	inSnapshot = dgexec.InSnapshot
)

// GetDgraphUserWorkList is a person's tasks in a view, newest first or in
// sortQuery's order, a page or (getAll) all in one snapshot, with their count:
// one Dgraph read a page. followed is the following view's task uuids (read
// by the caller from Postgres). scoped lists only what the request's reader,
// who must be the person, may read now (MayRead, in the query); unscoped is
// the person's own assigned list as other reads use it.
func GetDgraphUserWorkList(ctx context.Context, view WorkView, followed []string, userUUID, userDgraphUID, filterQuery, sortQuery string, pageSize, pageIndex int, getAll, scoped bool) (*dgraphStruct.DgraphUser, error) {
	user := &dgraphStruct.DgraphUser{Uuid: userUUID}
	ids := dgraphquery.UUIDList(followed)
	if view == WorkFollowing && ids == "" {
		return user, nil
	}
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, err
	}
	vars := map[string]string{"$id": userUUID, "$userDgraphUID": userDgraphUID}
	order := dgraphquery.TotalOrder(sortQuery, "task_uuid")
	query := func(page dgraphquery.Page) string {
		return tr.Fill(`query MyWork($id: string, $userDgraphUID: string){` + dgraphStruct.ReaderProjectsVar(taskread.ReaderOf(ctx)) +
			workListQuery(view, ids, filterQuery, order, page.Args(), scoped) + `
			}`)
	}
	take := func(a workAnswer) {
		if len(a.Count) > 0 && user.TaskCount == 0 {
			user.TaskCount = a.Count[0].Count
		}
	}
	if !getAll && pageSize > 0 {
		a, err := readWork(ctx, nil, query(dgraphquery.Page{First: pageSize, Offset: pageIndex * pageSize}), vars)
		if err != nil {
			helpers.LogErrorWithContext(ctx, "domain/GetDgraphUserWorkList Failed to read %s: %+v", view, err)
			return nil, err
		}
		take(a)
		user.Tasks = a.Tasks
	} else {
		// Everything: one sorted block stops at its page, so page through it
		// in one snapshot, so the pages meet.
		err = inSnapshot(ctx, func(tx *dgexec.Txn) error {
			tasks, err := dgraphquery.ReadAll(dgraphquery.ReadAllPage, func(page dgraphquery.Page) ([]*dgraphStruct.DgraphTask, error) {
				a, err := readWork(ctx, tx, query(page), vars)
				take(a)
				return a.Tasks, err
			})
			user.Tasks = tasks
			return err
		})
		if err != nil {
			helpers.LogErrorWithContext(ctx, "domain/GetDgraphUserWorkList Failed to read all of %s: %+v", view, err)
			return nil, fmt.Errorf("my work: %w", err)
		}
	}
	// The rows as the reader reads them: through the filter's walk
	// (KeepTasks), which marks a restricted task the reader may see with its
	// lock (task_restricted, WA2b). The query's Mark leaves out the tasks
	// they may not see but marks nothing, and dgexec decodes without a walk
	// (B347 lost the lock on My Tasks when it moved off the graph model that
	// walked its answer, KeepIn). Once on the whole list, after the pages:
	// a page that lost a row here would look like the last one to ReadAll.
	user.Tasks = tr.KeepTasks(user.Tasks)
	return user, nil
}
