package Domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/akashc777/OneCamp/models/dgexec"
	"regexp"
	"strings"
	"time"

	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Project"
	dgraphTaskModels "github.com/akashc777/OneCamp/models/dgraph/Task"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	OpenSearchBulkModels "github.com/akashc777/OneCamp/models/openSearch/Bulk"
	OpenSearchModels "github.com/akashc777/OneCamp/models/openSearch/Project"
	models "github.com/akashc777/OneCamp/models/postgres/Project"
	"github.com/akashc777/OneCamp/models/taskread"
	"github.com/dgraph-io/dgo/v230"
	"github.com/google/uuid"
)

var projectTaskFields = `
						id: task_uuid
						task_uuid
						task_name
						task_status
						task_custom_status
						task_custom_status_name
						task_due_date
						task_start_date
						task_label
						task_priority
						task_github_issue_number
						task_github_issue_url
						task_github_pr_number
						task_github_pr_url
						task_github_branch
						task_github_pr_state
						task_github_pr_check_status
						task_github_pr_review_state
						task_github_pr_is_draft
						task_assignee {
							uid
							user_uuid
							user_name
							user_profile_object_key
						}
						` + taskread.SubTaskCounts + `
						task_comment_count: count(task_comments @filter(not gt(comment_deleted_at, "1970-01-01T00:00:00Z")))
						task_team {
							team_name
							team_uuid
						}
						task_created_at
						task_rank
						task_status_since
						` + dgraphStruct.TASK_BLOCKED_OPEN

func CreateProject(ctx context.Context, projectUUID uuid.UUID, projectName string, teamUUID uuid.UUID, createdByUUID uuid.UUID, createdTime time.Time) (err error) {

	query := `
		INSERT INTO projects (id, project_name, team_id, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $5)
	`
	err = models.CreateProject(query, projectUUID, projectName, teamUUID, createdByUUID, createdTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateProject Failed to create new project err: %+v",
			err)
		return
	}
	return
}

func CheckIfProjectExistByProjectNameAndTeamID(ctx context.Context, projectName string, teamUUID uuid.UUID) (exist bool, err error) {
	query := `
        SELECT EXISTS (
            SELECT 1
            FROM projects
            WHERE project_name = $1 AND team_id = $2 AND deleted_at IS NULL
        );
    `

	exist, err = models.CheckIfProjectExistByProjectNameAndTeamUUID(query, projectName, teamUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CheckIfProjectExistByProjectNameAndTeamID Failed to check project by project name and teamID err: %+v",
			err)
		return
	}

	return
}

func UpdateProjectNameByProjectUUID(ctx context.Context, newProjectName string, projectUUID uuid.UUID, currentTime time.Time) (err error) {
	query := `
        UPDATE projects
        SET project_name = $1, updated_at = $2
		WHERE id = $3`

	err = models.UpdateProjectNameByProjectUUID(query, newProjectName, currentTime, projectUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateTeamNameByTeamUUID Failed to update project name by project uuid err: %+v",
			err)
		return
	}

	return
}

func UpdateProjectDeletedTimeByUUID(ctx context.Context, projectUUID uuid.UUID, deleteTime *time.Time, updateTime *time.Time) (err error) {
	query := `
        UPDATE projects
        SET deleted_at = $1, updated_at = $2
		WHERE id = $3`
	err = models.UpdateProjectDeletedTimeByUUID(ctx, query, projectUUID, deleteTime, updateTime)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateProjectDeletedTimeByUUID Failed to update project delete time by project uuid err: %+v",
			err)
		return
	}

	return
}

// TouchProject marks the project changed at `at` (a file added to it), and
// nothing more: an archived project stays archived (only its restore brings
// it back, through the live-name key).
func TouchProject(ctx context.Context, projectUUID uuid.UUID, at time.Time) error {
	const query = `UPDATE projects SET updated_at = $1 WHERE id = $2`
	if err := models.TouchProject(ctx, query, at, projectUUID); err != nil {
		helpers.LogErrorWithContext(ctx, "domain/TouchProject Failed to touch project err: %+v", err)
		return err
	}
	return nil
}

func UpdateProjectDeletedTimeToNullByUUID(ctx context.Context, projectUUID uuid.UUID, updatedTime *time.Time) (err error) {
	query := `
        UPDATE projects
        SET updated_at = $1, deleted_at = null
		WHERE id = $2`
	err = models.UpdateProjectDeletedTimeToNullByUUID(query, projectUUID, updatedTime)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateProjectDeletedTimeToNullByUUID Failed to update delete time to null err: %+v",
			err)
		return
	}
	return
}

func CreateOrUpdateDgraphProject(ctx context.Context, dgraphProject *dgraphStruct.DgraphProject) (projectUid string, err error) {
	dgraphProject.DType = []string{"Project"}
	dgraphProject.Uid = "uid(project)"
	query := fmt.Sprintf(`query {
									  project as var(func: eq(project_uuid, "%+v"))
								  }`, dgraphProject.Uuid)

	projectUid, err = dgraphModels.CreateOrUpdateDgraphProject(ctx, dgraphProject, query)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"Domain/CreateOrUpdateDgraphProject Failed to create project in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

// GetDgraphProjectListByAdminDgraphUID is the live projects a person admins:
// the ones work can be put in. Archived projects are left out, so pickers
// (new task, board to tasks, agents, workflows) never offer them.
func GetDgraphProjectListByAdminDgraphUID(ctx context.Context, userDgraphUID string) (dgraphProject []*dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$user_id"] = userDgraphUID
	// From the person's side of project_admins, not every project's.
	query := `query ProjectInfo($user_id: string){
				var(func: uid($user_id)) {
					admins as ~project_admins
				}
				projectInfo(func: uid(admins)) @filter(has(project_uuid) AND ` + dgraphquery.Live("project_deleted_at") + `) {
					uid
					project_uuid
					project_name
					project_status
					project_team {
						uid
						team_uuid
						team_name
					}
					project_members @filter(NOT eq(is_external, true)) {
						user_uuid
						user_name
						user_profile_object_key
					}

				}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectList(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphProjectInfoByUUID Failed to get project list from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

// GetDgraphProjectsForNewTask reads the live projects the person (their graph
// uid) is a member or an admin of, each with their member and admin counts
// and its team's admin count (as Work Access's Of reads them), its team and
// its people (none from outside): what New task picks a project from.
func GetDgraphProjectsForNewTask(ctx context.Context, userDgraphUID string) ([]*dgraphStruct.DgraphProject, error) {
	variables := map[string]string{"$user_id": userDgraphUID}
	query := `query ProjectsForNewTask($user_id: string){
				var(func: uid($user_id)) {
					member as ~project_members
					admin as ~project_admins
				}
				projectInfo(func: uid(member, admin)) @filter(has(project_uuid) AND ` + dgraphquery.Live("project_deleted_at") + `) {
					uid
					project_uuid
					project_name
					project_status
					project_deleted_at
					project_is_member: count(project_members @filter(uid($user_id)))
					project_is_admin: count(project_admins @filter(uid($user_id)))
					project_team {
						uid
						team_uuid
						team_name
						team_is_admin: count(team_admins @filter(uid($user_id)))
					}
					project_members @filter(NOT eq(is_external, true)) {
						user_uuid
						user_name
						user_full_name
						user_profile_object_key
					}
				}
			}`
	projects, err := dgraphModels.GetDgraphProjectList(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetDgraphProjectsForNewTask couldn't read the projects err: %+v", err)
	}
	return projects, err
}

// GetDgraphProjectBoardPlaces reads a project's board without its cards, in
// txn: the project, the viewer's standing in it, its members (by name) and
// its columns' places (dgraphStruct.BoardPlacesQuery). The cards come from
// GetDgraphProjectBoardCards, in the same snapshot.
func GetDgraphProjectBoardPlaces(ctx context.Context, txn *dgo.Txn, projectUUID string, userDgraphUID string, filterQuery string, closedLimit int) (*dgraphStruct.DgraphProject, map[string]*dgraphStruct.BoardPlaces, error) {
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, nil, err
	}
	filter := dgraphStruct.TASK_LIVE_FILTER
	if len(filterQuery) > 0 {
		filter += " AND " + filterQuery
	}
	// Restricted tasks the viewer may not see leave every column, its count
	// and its groups (models/taskread).
	filter += tr.And()
	// Members are sorted here, not by Dgraph: a sorted block stops at 1,000.
	query := `query ProjectInfo($id: string, $userDgraphUID: string){
			projectInfo(func: eq(project_uuid, $id)) {
				project_uuid
				project_name
				project_is_member: count(project_members @filter(uid($userDgraphUID)))
				project_is_admin: count(project_admins @filter(uid($userDgraphUID)))
				project_members @filter(NOT eq(is_external, true)) {
					uid
					user_uuid
					user_name
					user_profile_object_key
				}` + dgraphStruct.BoardPlacesQuery("project_tasks", filter, closedLimit) + `
			}
		}`
	var out struct {
		ProjectInfo []json.RawMessage `json:"projectInfo"`
	}
	if err := dgraphInit.ReadIntoTxn(ctx, txn, query, map[string]string{"$id": projectUUID, "$userDgraphUID": userDgraphUID}, &out); err != nil {
		helpers.LogErrorWithContext(ctx, "Domain/GetDgraphProjectBoardPlaces Failed to get the project's board in dgraph err: %+v", err)
		return nil, nil, err
	}
	if len(out.ProjectInfo) == 0 {
		return nil, nil, dgraphModels.ErrNotFound
	}
	var project dgraphStruct.DgraphProject
	if err := json.Unmarshal(out.ProjectInfo[0], &project); err != nil {
		return nil, nil, err
	}
	places, err := dgraphStruct.ParseBoardPlaces(out.ProjectInfo[0])
	if err != nil {
		return nil, nil, err
	}
	dgraphStruct.SortUsersByName(project.Members)
	return &project, places, nil
}

// GetDgraphProjectBoardCards reads the cards of a project's board by uid, in
// txn, in no particular order.
func GetDgraphProjectBoardCards(ctx context.Context, txn *dgo.Txn, uids []string) ([]*dgraphStruct.DgraphTask, error) {
	if len(uids) == 0 {
		return nil, nil
	}
	if !dgraphquery.AllUIDs(uids) {
		return nil, errors.New("domain/GetDgraphProjectBoardCards: not a list of task ids")
	}
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, err
	}
	query := tr.Fill(fmt.Sprintf(`{`+dgraphStruct.ReaderProjectsVar(taskread.ReaderOf(ctx))+`
			cards(func: uid(%s)) {
				%s
			}
		}`, strings.Join(uids, ", "), projectTaskFields))
	return dgraphTaskModels.QueryDgraphTasksInTxn(ctx, txn, query, nil)
}

// GetDgraphProjectTaskPlaces is every live task of a project the list's
// filter keeps, with only what places it in the project's one order (its
// uid, rank and creation), for the Manual sort, which the graph can't do.
// Unsorted, so Dgraph sends them all.
func GetDgraphProjectTaskPlaces(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string) ([]*dgraphStruct.DgraphTask, error) {
	if len(filterQuery) > 0 {
		filterQuery = "AND " + filterQuery
	}
	query := fmt.Sprintf(`query Places($id: string, $userDgraphUID: string){
				project(func: eq(project_uuid, $id)) {
					tasks: project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` %s) {
						uid
						task_uuid
						task_rank
						task_created_at
					}
				}
			}`, filterQuery)
	return dgraphTaskModels.QueryDgraphTasks(ctx, query, map[string]string{"$id": projectUUID, "$userDgraphUID": userDgraphUID})
}

func GetDgraphProjectTaskList(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, sortQuery string, pageSize int, pageIndex int, getAll bool) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	query, variables, err := taskListQuery(ctx, projectUUID, userDgraphUID, filterQuery, sortQuery)
	if err != nil {
		return nil, err
	}

	if !getAll && pageSize > 0 {
		dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query(dgraphquery.Page{First: pageSize, Offset: pageIndex * pageSize}), variables)
	} else {
		// Everything: one sorted block stops at 1,000, so page through it, in
		// one snapshot so the pages meet.
		err = dgraphInit.InSnapshot(ctx, func(txn *dgo.Txn) error {
			tasks, err := dgraphquery.ReadAll(dgraphquery.ReadAllPage, func(page dgraphquery.Page) ([]*dgraphStruct.DgraphTask, error) {
				got, err := dgraphModels.GetDgraphProjectInfoInTxn(ctx, txn, query(page), variables)
				if err != nil {
					return nil, err
				}
				if dgraphProject == nil {
					dgraphProject = got
				}
				return got.Tasks, nil
			})
			if err == nil {
				dgraphProject.Tasks = tasks
			}
			return err
		})
	}

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphProjectTaskList Failed to get project task list from dgraph err: %+v",
			err,
		)
		return nil, err
	}
	return

}

// EachProjectTaskPage reads the list as GetDgraphProjectTaskList does, a page
// of ReadAllPage tasks at a time in one snapshot, and hands each page to each
// with how many tasks the list holds, until most have been handed.
func EachProjectTaskPage(ctx context.Context, projectUUID, userDgraphUID, filterQuery, sortQuery string, most int, each func(total int, tasks []*dgraphStruct.DgraphTask) error) error {
	query, variables, err := taskListQuery(ctx, projectUUID, userDgraphUID, filterQuery, sortQuery)
	if err != nil {
		return err
	}
	return dgraphInit.InSnapshot(ctx, func(txn *dgo.Txn) error {
		total := 0
		_, err := dgraphquery.EachPage(dgraphquery.ReadAllPage, most, func(page dgraphquery.Page) ([]*dgraphStruct.DgraphTask, error) {
			got, err := dgraphModels.GetDgraphProjectInfoInTxn(ctx, txn, query(page), variables)
			if err != nil {
				helpers.LogErrorWithContext(ctx, "domain/EachProjectTaskPage couldn't read project %s's tasks err: %+v", projectUUID, err)
				return nil, err
			}
			total = int(got.TaskCount)
			return got.Tasks, nil
		}, func(tasks []*dgraphStruct.DgraphTask) error {
			return each(total, tasks)
		})
		return err
	})
}

// taskListQuery is the list's read of a project's tasks, a window at a time:
// query gives the window's tasks in order (the sort made total by task_uuid),
// with how many the list holds. Restricted tasks the reader may not see leave
// the count and the pages alike (models/taskread).
// taskListQuery is the task list's query: a page of it at a time (query),
// and the variables it reads.
func taskListQuery(ctx context.Context, projectUUID, userDgraphUID, filterQuery, sortQuery string) (query func(dgraphquery.Page) string, variables map[string]string, err error) {
	return taskListQueryGated(ctx, false, projectUUID, userDgraphUID, filterQuery, sortQuery)
}

// GetDgraphProjectTaskPageGated reads a page of the project's task list
// (GetDgraphProjectTaskList's) and, in the same query, the project as
// GetBasicDgraphProjectInfo reads it with the reader's place in it (gate),
// so access is decided on the answer the page came in. A project there is
// none of is ErrNotFound, as GetBasicDgraphProjectInfo says it.
func GetDgraphProjectTaskPageGated(ctx context.Context, projectUUID, userDgraphUID, filterQuery, sortQuery string, page dgraphquery.Page) (gate, list *dgraphStruct.DgraphProject, err error) {
	query, variables, err := taskListQueryGated(ctx, true, projectUUID, userDgraphUID, filterQuery, sortQuery)
	if err != nil {
		return nil, nil, err
	}
	got, err := dgexec.Read[struct {
		Gate []dgraphStruct.DgraphProject `json:"projectGate"`
		List []dgraphStruct.DgraphProject `json:"projectInfo"`
	}](ctx, query(page), variables)
	if err != nil {
		return nil, nil, err
	}
	if len(got.Gate) == 0 || len(got.List) == 0 {
		return nil, nil, dgraphModels.ErrNotFound
	}
	list = &got.List[0]
	if err := taskread.KeepIn(ctx, list); err != nil {
		return nil, nil, err
	}
	return &got.Gate[0], list, nil
}

func taskListQueryGated(ctx context.Context, gated bool, projectUUID, userDgraphUID, filterQuery, sortQuery string) (query func(dgraphquery.Page) string, variables map[string]string, err error) {
	if len(filterQuery) > 0 {
		filterQuery = "AND " + filterQuery
	}
	variables = map[string]string{"$id": projectUUID, "$userDgraphUID": userDgraphUID}
	order := dgraphquery.TotalOrder(sortQuery, "task_uuid")
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, nil, err
	}
	gate := ""
	if gated {
		gate = `
				projectGate(func: eq(project_uuid, $id)) {` + projectGateFields("$userDgraphUID") + `}`
	}
	query = func(page dgraphquery.Page) string {
		return tr.Fill(fmt.Sprintf(`query ProjectInfo($id: string, $userDgraphUID: string){`+dgraphStruct.ReaderProjectsVar(taskread.ReaderOf(ctx))+gate+`
				projectInfo(func: eq(project_uuid, $id)) {
					project_uuid
					project_name
					project_is_member: count(project_members @filter(uid($userDgraphUID)))
					project_is_admin: count(project_admins @filter(uid($userDgraphUID)))
					project_task_count: count(project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` %s @@hidden_tasks@@))
					project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` %s @@hidden_tasks@@) (%s, %s) {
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
						task_github_issue_number
						task_github_issue_url
						task_github_pr_number
						task_github_pr_url
						task_github_branch
						task_github_pr_state
						task_github_pr_check_status
						task_github_pr_review_state
						task_github_pr_is_draft
						task_assignee {
							uid
							user_uuid
							user_name
							user_profile_object_key
						}
						`+taskread.SubTaskCounts+`
						task_comment_count: count(task_comments @filter(not gt(comment_deleted_at, "1970-01-01T00:00:00Z")))
						`+dgraphStruct.TASK_BLOCKED_OPEN+`
						task_team {
							team_name
							team_uuid
						}
						task_created_at
						task_created_by {
							user_uuid
						}
						task_parent_task @filter(`+dgraphquery.Live("task_deleted_at")+` @@hidden_tasks@@) {
							task_uuid
						}
						task_estimate_minutes
						task_estimate_points
						task_rank
					}
				}
			}`, filterQuery, filterQuery, order, page.Args()))
	}
	return query, variables, nil
}

func GetDgraphProjectInfoAndTeamAdminFlagAndAttachments(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	query := `query ProjectInfo($id: string, $userUid: string){
				projectInfo(func: eq(project_uuid, $id)) {
					project_uuid
					project_created_at
					project_is_member: count(project_members @filter(uid($userUid)))
					project_is_admin: count(project_admins @filter(uid($userUid)))
					project_team {
						uid
						team_uuid
						team_is_admin: count(team_admins @filter(uid($userUid)))
					}
					project_attachments @filter(not gt(attachment_deleted_at, "1970-01-01T00:00:00Z")) {
						attachment_uuid
					}
					project_tasks @filter(not gt(task_deleted_at, "1970-01-01T00:00:00Z")) {
						task_uuid
						task_attachments {
							attachment_uuid
						}
						task_comments @filter(not gt(comment_deleted_at, "1970-01-01T00:00:00Z")) {
							comment_uuid
							comment_attachments @filter(not gt(attachment_deleted_at, "1970-01-01T00:00:00Z")) {
								attachment_uuid
							}
						}
					}
				}
			}`

	// The files of every task, restricted ones too: what goes with the project
	// (ids only, never shown), whoever asks for it to go (models/taskread).
	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(taskread.WithSystem(ctx), query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphProjectInfoAndTeamAdminFlag Failed to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetDgraphProjectMemberInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	query := `query ProjectInfo($id: string, $userUid: string){
				projectInfo(func: eq(project_uuid, $id)) {
					project_uuid
					project_name
					project_is_member: count(project_members @filter(uid($userUid)))
					project_is_admin: count(project_admins @filter(uid($userUid)))
					project_admins @filter(` + dgraphquery.Live("user_deleted_at") + `) {
						user_uuid
						user_name
					}
					project_members @filter(NOT eq(is_external, true) AND ` + dgraphquery.Live("user_deleted_at") + `) {
						uid
						user_uuid
						user_name
						user_profile_object_key
					}
					project_created_by {
						user_uuid
					}
					project_team {
						team_is_admin: count(team_admins @filter(uid($userUid)))
						
					}
				}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, variables)
	if err == nil && dgraphProject != nil {
		// By name, sorted here: Dgraph stops a sorted block at 1,000. Both
		// edges hold live people only (a deactivated member is listed as
		// neither); callers mark admins by set (dgraphStruct.MarkAdmins).
		dgraphStruct.SortUsersByName(dgraphProject.Admins)
		dgraphStruct.SortUsersByName(dgraphProject.Members)
	}

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphProjectMemberInfo Failed to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetDgraphProjectAttachmentsInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {

	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	query := `query ProjectInfo($id: string, $userUid: string){
				projectInfo(func: eq(project_uuid, $id)) {
					project_uuid
				
					project_is_member: count(project_members @filter(uid($userUid)))
					project_is_admin: count(project_admins @filter(uid($userUid)))
					
					project_attachments @filter(not gt(attachment_deleted_at, "1970-01-01T00:00:00Z")){
						attachment_uuid
						attachment_file_name
						attachment_obj_key
						attachment_width
						attachment_height
						attachment_size
						attachment_raw_type
						attachment_type
						attachment_duration
						attachment_created_at
					}
				}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetBasicDgraphProjectInfo Failed to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID(ctx context.Context, projectUUID string, userDgraphUID string, memberUUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	variables["$memberUuid"] = memberUUID
	query := `query ProjectInfo($id: string, $userUid: string, $memberUuid: string){
				projectInfo(func: eq(project_uuid, $id)) {
					uid
					project_uuid
					project_is_member: count(project_members @filter(uid($userUid)))
					project_is_admin: count(project_admins @filter(uid($userUid)))
					project_created_by {
						uid
						user_uuid
					}
					project_team {
						team_members @filter(eq(user_uuid, $memberUuid)){
							uid
							user_uuid
							user_name
							user_full_name
							user_email_id
							is_external
							user_deleted_at
						}
						team_is_admin: count(team_admins @filter(uid($userUid)))
					}
				}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetBasicDgraphProjectInfoWithGivenMemberUUID(ctx context.Context, projectUUID string, userDgraphUID string, memberUUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	variables["$memberUuid"] = memberUUID
	query := `query ProjectInfo($id: string, $userUid: string, $memberUuid: string){
				projectInfo(func: eq(project_uuid, $id)) {
					uid
					project_uuid
					project_is_member: count(project_members @filter(uid($userUid)))
					project_is_admin: count(project_admins @filter(uid($userUid)))
					project_members @filter(eq(user_uuid, $memberUuid)){
						uid
						user_uuid
						user_name
						user_full_name
						is_external
						is_bot
						user_deleted_at
					}
					project_admins @filter(eq(user_uuid, $memberUuid)){
						uid
						user_uuid
					}
					project_created_by {
						uid
						user_uuid
					}
					project_team {
						team_is_admin: count(team_admins @filter(uid($userUid)))
					}
				}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetBasicDgraphProjectInfoWithGivenMemberUUID to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetBasicDgraphProjectInfoWithTaskUUID(ctx context.Context, projectUUID string, userDgraphUID string, taskUUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	variables["$taskUid"] = taskUUID
	query := `query ProjectInfo($id: string, $userUid: string, $taskUid: string){
				projectInfo(func: eq(project_uuid, $id)) {
					uid
					project_uuid
					project_name
					project_status
					project_is_member: count(project_members @filter(uid($userUid)))
					project_is_admin: count(project_admins @filter(uid($userUid)))
					project_team {
						uid
						team_uuid
						team_name
					}
					project_tasks @filter(eq(task_uuid, $taskUid)){
						uid
						task_uuid
					}
					project_created_by {
						user_uuid
						user_name
					}
				}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetBasicDgraphProjectInfoWithTaskUUID Failed to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

// projectGateFields is what an access decision reads of a project and of
// the reader (the graph variable reader) in it: GetBasicDgraphProjectInfo's
// block, and the gate of a list read with its project in one query
// (GetDgraphProjectTaskPageGated).
func projectGateFields(reader string) string {
	return `
					uid
					project_uuid
					project_name
					project_status
					project_deleted_at
					project_is_member: count(project_members @filter(uid(` + reader + `)))
					project_is_admin: count(project_admins @filter(uid(` + reader + `)))
					project_team {
						uid
						team_uuid
						team_name
						team_is_admin: count(team_admins @filter(uid(` + reader + `)))
					}
					project_created_by {
						user_uuid
						user_name
					}
				`
}

func GetBasicDgraphProjectInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	variables := make(map[string]string)
	variables["$id"] = projectUUID
	variables["$userUid"] = userDgraphUID
	query := `query ProjectInfo($id: string, $userUid: string){
				projectInfo(func: eq(project_uuid, $id)) {` + projectGateFields("$userUid") + `}
			}`

	dgraphProject, err = dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetBasicDgraphProjectInfo Failed to get project info from dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func RemoveAdminMemberFromProject(ctx context.Context, projectDgraphUID string, userDgraphUID string) (err error) {
	delStringJSON := fmt.Sprintf(`
		
			{
				"uid": "%s",
				"project_admins": [
					{
						"uid": "%s"
					}
				]
			}
		
	`, projectDgraphUID, userDgraphUID)

	err = dgraphModels.DeleteProjectEdge(ctx, delStringJSON)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/RemoveAdminMemberFromProject Failed to remove admin in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func RemoveMemberFromProject(ctx context.Context, projectDgraphUID string, userDgraphUID string) (err error) {
	delStringJSON := fmt.Sprintf(`
		[
			{
				"uid": "%s",
				"project_members": [
					{
						"uid": "%s"
					}
				]
			},
			{
				"uid": "%s",
				"project_admins": [
					{
						"uid": "%s"
					}
				]
			},
			{
				"uid": "%s",
				"user_projects": [
					{
						"uid": "%s"
					}
				]
			}
		]
	`, projectDgraphUID, userDgraphUID, projectDgraphUID, userDgraphUID, userDgraphUID, projectDgraphUID)

	err = dgraphModels.DeleteProjectEdge(ctx, delStringJSON)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/DeleteProjectMemberEdge Failed to remove tproject member in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func CreateProjectInOpenSearch(openSearchProject *openSearchStruct.OpenSearchProject) {
	ctx := context.Background()
	err := OpenSearchModels.CreateProjectInOpenSearch(ctx, openSearchProject)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateProjectInOpenSearch Failed to create project in opensearch err: %+v",
			err)
		return
	}
	return
}

// RenameProjectInOpenSearch gives a project's search document its new name,
// and nothing else: an archived project renamed stays out of search.
func RenameProjectInOpenSearch(projectUUID, projectName string, updatedAt int64) {
	ctx := context.Background()
	if err := OpenSearchModels.UpdateProjectFieldsInOpenSearch(ctx, projectUUID, projectRenameFields(projectName, updatedAt)); err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/RenameProjectInOpenSearch Failed to rename project in opensearch err: %+v",
			err)
	}
}

// projectRenameFields is what a rename changes in the search document. No
// deleted_date, so whether the project is archived is left as it was. Pure.
func projectRenameFields(projectName string, updatedAt int64) map[string]interface{} {
	return map[string]interface{}{"project_name": projectName, "updated_date": updatedAt}
}

// MarkProjectArchivedInOpenSearch takes an archived project out of search
// again (deleted_date set), for a project whose search document says
// otherwise.
func MarkProjectArchivedInOpenSearch(ctx context.Context, projectUUID string, deletedAt int64) error {
	return OpenSearchModels.UpdateProjectFieldsInOpenSearch(ctx, projectUUID, map[string]interface{}{"deleted_date": deletedAt})
}

func getUpdateProjectWithTaskCommentAndAttachmentBulkOperationStringForOpenSearch(ctx context.Context, openSearchProject *openSearchStruct.OpenSearchProject, openSearchAttachments []*openSearchStruct.OpenSearchAttachment, openSearchTasks []*openSearchStruct.OpenSearchTask, openSearchComments []*openSearchStruct.OpenSearchComment) (bulkActionString string, err error) {

	projectUpdate := fmt.Sprintf("{ \"update\": { \"_index\": \"%+v\", \"_id\": \"%+v\" } }\n", openSearchStruct.PROJECT_INDEX, openSearchProject.Uuid)
	projectUpdateDoc := &openSearchStruct.BulkUpdate{
		Doc: openSearchProject,
	}
	taskJsonData, err := json.Marshal(projectUpdateDoc)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/getUpdateProjectWithTaskCommentAndAttachmentBulkOperationStringForOpenSearch Error mashiling project struct to json err: %+v",
			err)
		return
	}

	projectUpdate += string(taskJsonData) + "\n"

	bulkActionString += projectUpdate

	attachmentUpdate := ""

	for _, attachment := range openSearchAttachments {
		tempAttachmentUpdate := fmt.Sprintf("{ \"update\" : { \"_index\" : \"%+v\", \"_id\" : \"%+v\" } }\n", openSearchStruct.ATTACHMENT_INDEX, attachment.Uuid)
		attachmentUpdateDoc := &openSearchStruct.BulkUpdate{
			Doc: attachment,
		}
		attachmentJsonData, _ := json.Marshal(attachmentUpdateDoc)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"models/getUpdateProjectWithTaskCommentAndAttachmentBulkOperationStringForOpenSearch Error marshiling attachment struct to json err: %+v",
				err)
			return
		}

		tempAttachmentUpdate += string(attachmentJsonData) + "\n"
		attachmentUpdate += tempAttachmentUpdate
	}

	bulkActionString += attachmentUpdate

	taskUpdate := ""

	for _, task := range openSearchTasks {
		tempTaskUpdate := fmt.Sprintf("{ \"update\" : { \"_index\" : \"%+v\", \"_id\" : \"%+v\" } }\n", openSearchStruct.TASK_INDEX, task.Uuid)
		taskUpdateDoc := &openSearchStruct.BulkUpdate{
			Doc: task,
		}
		taskJsonData, _ := json.Marshal(taskUpdateDoc)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"models/getUpdateProjectWithTaskCommentAndAttachmentBulkOperationStringForOpenSearch Error marshiling task struct to json err: %+v",
				err)
			return
		}

		tempTaskUpdate += string(taskJsonData) + "\n"
		taskUpdate += tempTaskUpdate
	}

	bulkActionString += taskUpdate

	commentUpdate := ""

	for _, comment := range openSearchComments {
		tempCommentUpdate := fmt.Sprintf("{ \"update\" : { \"_index\" : \"%+v\", \"_id\" : \"%+v\" } }\n", openSearchStruct.COMMENT_INDEX, comment.Uuid)
		commentUpdateDoc := &openSearchStruct.BulkUpdate{
			Doc: comment,
		}
		commentJsonData, _ := json.Marshal(commentUpdateDoc)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"models/getUpdateProjectWithTaskCommentAndAttachmentBulkOperationStringForOpenSearch Error marshiling comment struct to json err: %+v",
				err)
			return
		}

		tempCommentUpdate += string(commentJsonData) + "\n"
		commentUpdate += tempCommentUpdate
	}

	bulkActionString += commentUpdate

	return
}

func UpdateProjectWithAttachmentsInOpenSearch(openSearchProject *openSearchStruct.OpenSearchProject, dgraphProject *dgraphStruct.DgraphProject) {
	ctx := context.Background()
	var openSearchUpdateAttachmentDocs []*openSearchStruct.OpenSearchAttachment
	var openSearchUpdateTaskDocs []*openSearchStruct.OpenSearchTask
	var openSearchUpdateCommentDocs []*openSearchStruct.OpenSearchComment

	for _, attachment := range dgraphProject.Attachments {
		openSearchUpdateAttachmentDocs = append(openSearchUpdateAttachmentDocs, &openSearchStruct.OpenSearchAttachment{
			Uuid:                attachment.Uuid,
			AttachmentDeletedAt: openSearchProject.ProjectDeletedAt,
		})
	}

	for _, task := range dgraphProject.Tasks {
		openSearchUpdateTaskDocs = append(openSearchUpdateTaskDocs, &openSearchStruct.OpenSearchTask{
			Uuid:          task.Uuid,
			TaskDeletedAt: openSearchProject.ProjectDeletedAt,
		})

		for _, attachment := range task.Attachments {
			openSearchUpdateAttachmentDocs = append(openSearchUpdateAttachmentDocs, &openSearchStruct.OpenSearchAttachment{
				Uuid:                attachment.Uuid,
				AttachmentDeletedAt: openSearchProject.ProjectDeletedAt,
			})
		}

		for _, comment := range task.Comments {
			openSearchUpdateCommentDocs = append(openSearchUpdateCommentDocs, &openSearchStruct.OpenSearchComment{
				Uuid:             comment.Uuid,
				CommentDeletedAt: openSearchProject.ProjectDeletedAt,
			})
			for _, attachment := range comment.Attachments {
				openSearchUpdateAttachmentDocs = append(openSearchUpdateAttachmentDocs, &openSearchStruct.OpenSearchAttachment{
					Uuid:                attachment.Uuid,
					AttachmentDeletedAt: openSearchProject.ProjectDeletedAt,
				})
			}

		}
	}

	bulkOperationString, err := getUpdateProjectWithTaskCommentAndAttachmentBulkOperationStringForOpenSearch(ctx, openSearchProject, openSearchUpdateAttachmentDocs, openSearchUpdateTaskDocs, openSearchUpdateCommentDocs)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateProjectWithAttachmentsInOpenSearch Error getting bulk string for project's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateProjectWithAttachmentsInOpenSearch Error getting bulk string for project with attachments err: %+v",
			err)
		return
	}

}

func CreateProjectkAttachmentsInOpensearch(currentTime *time.Time, projectUUID string, dgraphAttachments []*dgraphStruct.DgraphAttachment, userUUID string) {

	ctx := context.Background()
	var openSearchAttachments []*openSearchStruct.OpenSearchAttachment

	for _, attachment := range dgraphAttachments {
		openSearchAttachments = append(openSearchAttachments, &openSearchStruct.OpenSearchAttachment{
			Uuid:                  attachment.Uuid,
			AttachmentFileName:    attachment.FileName,
			AttachmentByUserUuid:  userUUID,
			AttachmentObjKey:      attachment.ObjectKey,
			AttachmentProjectUuid: projectUUID,
			AttachmentCreatedAt:   currentTime.Unix(),
		})
	}

	bulkOperationString, err := getProjectWithAttachmentBulkOperationStringForOpenSearch(ctx, nil, openSearchAttachments)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateProjectkAttachmentsInOpensearch Error getting bulk string for project's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateProjectkAttachmentsInOpensearch Error getting bulk string for project with attachments err: %+v",
			err)
		return
	}

	return

}

func getProjectWithAttachmentBulkOperationStringForOpenSearch(ctx context.Context, openSearchProject *openSearchStruct.OpenSearchProject, openSearchAttachments []*openSearchStruct.OpenSearchAttachment) (bulkActionString string, err error) {

	if openSearchProject != nil {
		postCreate := fmt.Sprintf("{ \"create\" : { \"_index\" : \"%+v\", \"_id\" : \"%+v\" } }\n", openSearchStruct.PROJECT_INDEX, openSearchProject.Uuid)
		var postJsonData []byte
		postJsonData, err = json.Marshal(openSearchProject)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"domain/getProjectWithAttachmentBulkOperationStringForOpenSearch Error mashiling project struct to json err: %+v",
				err)
			return
		}

		postCreate += string(postJsonData)

		bulkActionString += postCreate + "\n"
	}

	attachmentCreate := ""

	for _, attachment := range openSearchAttachments {
		tempAttachmentCreate := fmt.Sprintf("{ \"create\" : { \"_index\" : \"%+v\", \"_id\" : \"%+v\" } }\n", openSearchStruct.ATTACHMENT_INDEX, attachment.Uuid)
		attachmentJsonData, _ := json.Marshal(attachment)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"models/getProjectWithAttachmentBulkOperationStringForOpenSearch Error mashiling attachment struct to json err: %+v",
				err)
			return
		}

		tempAttachmentCreate += string(attachmentJsonData) + "\n"
		attachmentCreate += tempAttachmentCreate
	}

	bulkActionString += attachmentCreate

	return
}

// HardDeleteProject removes a project row outright.
//
// Compensation only: see models.HardDeleteProject for why a soft delete cannot serve here
// (project_name is UNIQUE and a soft-deleted row keeps the name).
func HardDeleteProject(ctx context.Context, projectUUID uuid.UUID) (err error) {
	query := `DELETE FROM projects WHERE id = $1`
	err = models.HardDeleteProject(query, projectUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/HardDeleteProject Failed to delete project row err: %+v", err)
		return
	}
	return
}

// GetDgraphProjectTasksForTemplate returns what a template keeps of a
// project: its live tasks at the top, each with the live tasks under it and
// theirs (an epic's tasks and their sub-tasks: the hierarchy is three deep,
// domain/Task hierarchy.go), and how many
// top-level tasks it has. Both lists come in the order the tasks were made
// (uid order), not by task_created_at: a project made from a template has its
// creation times rewritten to read newest first (business/ProjectTemplate
// readingOrder), so sorting by them would turn its plan upside down. first
// caps both lists, so a project too big for a template is found out without
// reading all of it.
func GetDgraphProjectTasksForTemplate(ctx context.Context, projectUUID string, first int) (*dgraphStruct.DgraphProject, error) {
	// A template is copied into projects anyone may be in: it never carries a
	// restricted task (models/taskread Nobody).
	tr, err := taskread.Nobody(ctx)
	if err != nil {
		return nil, err
	}
	query := tr.Fill(fmt.Sprintf(`query Template($id: string){
			projectInfo(func: eq(project_uuid, $id)) {
				project_uuid
				project_name
				project_task_count: count(project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` AND NOT has(task_parent_task) @@hidden_tasks@@))
				project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` AND NOT has(task_parent_task) @@hidden_tasks@@) (first: %d) {
					task_uuid
					task_name
					task_description
					task_status
					task_custom_status
					task_custom_status_name
					task_priority
					task_label
					task_start_date
					task_due_date
					task_created_at
					task_sub_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` @@hidden_tasks@@) (first: %d) {
						task_uuid
						task_name
						task_description
						task_status
						task_custom_status
						task_custom_status_name
						task_priority
						task_label
						task_start_date
						task_due_date
						task_sub_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` @@hidden_tasks@@) (first: %d) {
							task_name
							task_status
							task_due_date
						}
					}
				}
			}
		}`, first, first, first))
	return dgraphModels.GetDgraphProjectInfoByUUID(taskread.WithSystem(ctx), query, map[string]string{"$id": projectUUID})
}

// timelineQuery is the timeline's query: topBlock and top are domain/Task
// TopLevel's block and clause (a task at the top or in an epic), readerVar
// the reader's projects (dgraphStruct.ReaderProjectsVar) and first how many
// tasks it reads; tr is the reader's filter it is filled with. Pure.
func timelineQuery(tr taskread.Filter, topBlock, top, readerVar string, first int) string {
	return tr.Fill(fmt.Sprintf(`query Timeline($id: string, $user: string){`+readerVar+`
			`+topBlock+`
			projectInfo(func: eq(project_uuid, $id)) {
				project_uuid
				project_is_admin: count(project_admins @filter(uid($user)))
				project_task_count: count(project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` AND `+top+` @@hidden_tasks@@))
				project_tasks @filter(`+dgraphquery.Live("task_deleted_at")+` AND `+top+` @@hidden_tasks@@) (orderdesc: task_created_at, first: %d) {
					task_uuid
					task_name
					task_status
					task_custom_status
					task_custom_status_name
					task_priority
					task_start_date
					task_due_date
					task_created_at
					task_assignee {
						user_uuid
						user_name
						user_profile_object_key
					}
					`+taskread.SubTaskCounts+`
					task_blocked_by @facets(kind, lag) @filter(%s) { task_uuid }
					%s
				}
			}
		}`, first, dgraphStruct.TASK_LIVE_FILTER, dgraphStruct.TASK_BLOCKED_OPEN))
}

// GetDgraphProjectTimeline returns what a project's timeline draws: its live
// top-level tasks (at the top or in an epic: domain/Task TopLevel) with their dates, status, priority and assignee, and none of
// the heavier fields (descriptions, comments, GitHub) a list needs. The newest
// first ones when there are more; project_task_count says how many there are.
func GetDgraphProjectTimeline(ctx context.Context, projectUUID, userDgraphUID string, first int) (*dgraphStruct.DgraphProject, error) {
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, err
	}
	block, top, err := taskDomain.TopLevel(ctx, projectUUID)
	if err != nil {
		return nil, err
	}
	query := timelineQuery(tr, block, top, dgraphStruct.ReaderProjectsVar(taskread.ReaderOf(ctx)), first)
	return dgraphModels.GetDgraphProjectInfoByUUID(ctx, query, map[string]string{"$id": projectUUID, "$user": userDgraphUID})
}

// ProjectCounts is one of a person's projects with where its tasks stand, as
// the projects overview shows it and in the same terms as the line under a
// project's name (the app's projectGlance): every live task, subtasks too.
type ProjectCounts struct {
	UUID    string `json:"project_uuid"`
	Name    string `json:"project_name"`
	IsAdmin int    `json:"is_admin"`
	Team    *struct {
		UUID string `json:"team_uuid"`
		Name string `json:"team_name"`
	} `json:"project_team,omitempty"`
	Open    int `json:"open"`
	Done    int `json:"done"`
	Overdue int `json:"overdue"`
	DueSoon int `json:"due_soon"`
	// The days its top-level tasks run across: the earliest start (or due)
	// date to the latest due (or start) date. None without dated tasks.
	FirstDay *time.Time `json:"first_day,omitempty"`
	LastDay  *time.Time `json:"last_day,omitempty"`
}

// projectCountsRow is a ProjectCounts as Dgraph answers it, with the dates
// its tasks start and end on that FirstDay and LastDay are made of.
type projectCountsRow struct {
	ProjectCounts
	MinStart *time.Time `json:"min_start"`
	MaxStart *time.Time `json:"max_start"`
	MinDue   *time.Time `json:"min_due"`
	MaxDue   *time.Time `json:"max_due"`
}

func earliest(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.Before(*a)) {
		return b
	}
	return a
}

func latest(a, b *time.Time) *time.Time {
	if a == nil || (b != nil && b.After(*a)) {
		return b
	}
	return a
}

// GetDgraphProjectCounts returns every live project the person is in, with
// counts of its open, done, overdue (due before today) and due-soon (today to
// the week's end) tasks. today and weekEnd are instants, the start of the
// person's today and seven days on, so days are theirs.
func GetDgraphProjectCounts(ctx context.Context, userDgraphUID string, today, weekEnd time.Time) ([]ProjectCounts, error) {
	// Restricted tasks the person may not see count for nothing
	// (models/taskread).
	tr, err := taskread.From(ctx)
	if err != nil {
		return nil, err
	}
	live := dgraphStruct.TASK_LIVE_FILTER + tr.And()
	open := live + ` AND ` + dgraphStruct.TASK_OPEN_FILTER
	top := live + ` AND NOT has(task_parent_task)`
	// The first and last days come from aggregates over the tasks, so the
	// tasks themselves never leave Dgraph.
	query := `query Overview($user: string, $today: string, $weekEnd: string){
			var(func: uid($user)) {
				user_projects {
					project_tasks @filter(` + top + ` AND gt(task_start_date, "1970-01-01T00:00:00Z")) { s as task_start_date }
					min_start as min(val(s))
					max_start as max(val(s))
				}
			}
			var(func: uid($user)) {
				user_projects {
					project_tasks @filter(` + top + ` AND gt(task_due_date, "1970-01-01T00:00:00Z")) { d as task_due_date }
					min_due as min(val(d))
					max_due as max(val(d))
				}
			}
			me(func: uid($user)) {
				user_projects @filter(` + dgraphquery.Live("project_deleted_at") + `) {
					min_start: val(min_start)
					max_start: val(max_start)
					min_due: val(min_due)
					max_due: val(max_due)
					project_uuid
					project_name
					is_admin: count(project_admins @filter(uid($user)))
					project_team { team_uuid team_name }
					open: count(project_tasks @filter(` + open + `))
					done: count(project_tasks @filter(` + live + ` AND eq(task_status, "` + dgraphStruct.TASK_STATUS_DONE + `")))
					overdue: count(project_tasks @filter(` + open + ` AND lt(task_due_date, $today) AND gt(task_due_date, "1970-01-01T00:00:00Z")))
					due_soon: count(project_tasks @filter(` + open + ` AND ge(task_due_date, $today) AND lt(task_due_date, $weekEnd)))
				}
			}
		}`
	resp, err := dgraphInit.DgraphClient.NewReadOnlyTxn().QueryWithVars(ctx, query, map[string]string{
		"$user": userDgraphUID, "$today": today.UTC().Format(time.RFC3339), "$weekEnd": weekEnd.UTC().Format(time.RFC3339),
	})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetDgraphProjectCounts err: %+v", err)
		return nil, err
	}
	var out struct {
		Me []struct {
			Projects []projectCountsRow `json:"user_projects"`
		} `json:"me"`
	}
	if err := json.Unmarshal(resp.Json, &out); err != nil {
		return nil, err
	}
	list := []ProjectCounts{}
	if len(out.Me) == 0 {
		return list, nil
	}
	for _, r := range out.Me[0].Projects {
		c := r.ProjectCounts
		c.FirstDay = earliest(r.MinStart, r.MinDue)
		c.LastDay = latest(r.MaxDue, r.MaxStart)
		list = append(list, c)
	}
	return list, nil
}

// GetProjectsReadAccessFor reads, for one person (by graph uid), what
// business/WorkAccess decides each of the named projects by: whether the
// person is its member, its admin, or an admin of its team; with its
// deletion, its maker and its name (for a list across projects, such as
// their running cycles). One query for the lot; ids that aren't uuids are
// left out, and so is any project that doesn't exist.
func GetProjectsReadAccessFor(ctx context.Context, projectUUIDs []string, readerUID string) ([]*dgraphStruct.DgraphProject, error) {
	list := dgraphquery.UUIDList(projectUUIDs)
	if list == "" || readerUID == "" {
		return nil, nil
	}
	projects, err := dgraphModels.GetDgraphProjectList(ctx, `query Access($userUid: string) {
		projectInfo(func: eq(project_uuid, [`+list+`])) {
			uid
			project_uuid
			project_name
			project_deleted_at
			project_is_member: count(project_members @filter(uid($userUid)))
			project_is_admin: count(project_admins @filter(uid($userUid)))
			project_created_by { uid user_uuid }
			project_team {
				uid
				team_uuid
				team_is_admin: count(team_admins @filter(uid($userUid)))
			}
		}
	}`, map[string]string{"$userUid": readerUID})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetProjectsReadAccessFor err: %+v", err)
	}
	return projects, err
}

// GetReaderProjectsReadAccess is GetProjectsReadAccessFor for every live
// project the person (by graph uid) is in, found from them rather than named:
// for a list across their projects (their running cycles), so a busy
// workspace's other projects are never read. One query.
func GetReaderProjectsReadAccess(ctx context.Context, readerUID string) ([]*dgraphStruct.DgraphProject, error) {
	if !graphUID.MatchString(readerUID) {
		return nil, nil
	}
	projects, err := dgraphModels.GetDgraphProjectList(ctx, `query Access($userUid: string) {
		var(func: uid($userUid)) { mine as user_projects }
		projectInfo(func: uid(mine)) @filter(`+dgraphquery.Live("project_deleted_at")+`) {
			uid
			project_uuid
			project_name
			project_deleted_at
			project_is_member: count(project_members @filter(uid($userUid)))
			project_is_admin: count(project_admins @filter(uid($userUid)))
			project_created_by { uid user_uuid }
			project_team {
				uid
				team_uuid
				team_is_admin: count(team_admins @filter(uid($userUid)))
			}
		}
	}`, map[string]string{"$userUid": readerUID})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetReaderProjectsReadAccess err: %+v", err)
	}
	return projects, err
}

// MembershipsPage is how many projects one read of their people takes: a page
// of ProjectMembershipsPage, and a part of MembersAmongEach.
const MembershipsPage = 100

// ProjectMembershipsPage reads a page of projects with who is on each one's
// member and admin edges (graph uid and user id), after the project with
// graph uid after ("" for the first page), in uid order: for bringing roles
// into step with the graph (business/Project roles.go).
func ProjectMembershipsPage(ctx context.Context, after string, n int) ([]*dgraphStruct.DgraphProject, error) {
	if n <= 0 {
		n = MembershipsPage
	}
	from := ""
	if after != "" {
		if !graphUID.MatchString(after) {
			return nil, fmt.Errorf("domain/ProjectMembershipsPage: %q isn't a graph uid", after)
		}
		from = ", after: " + after
	}
	query := fmt.Sprintf(`{
		projectInfo(func: type(Project), first: %d%s) {
			uid
			project_uuid
			project_members (first: 100000) { uid user_uuid }
			project_admins (first: 100000) { uid user_uuid }
		}
	}`, n, from)
	projects, err := dgraphModels.GetDgraphProjectList(ctx, query, map[string]string{})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/ProjectMembershipsPage err: %+v", err)
	}
	return projects, err
}

// graphUID is a graph node's uid as Dgraph writes it.
var graphUID = regexp.MustCompile(`^0x[0-9a-f]+$`)
