package business

import (
	"context"
	"errors"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	taskFieldBusiness "github.com/akashc777/OneCamp/business/TaskField"
	"github.com/akashc777/OneCamp/models/pgexec"
	"sort"
	"strings"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/Project"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	taskKeys "github.com/akashc777/OneCamp/business/TaskKeys"
	taskrank "github.com/akashc777/OneCamp/business/TaskRank"
	taskViewBusiness "github.com/akashc777/OneCamp/business/TaskView"
	userProjectNotificationBusiness "github.com/akashc777/OneCamp/business/UserProjectNotification"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	globalSearchDomain "github.com/akashc777/OneCamp/domain/GlobalSearch"
	domain "github.com/akashc777/OneCamp/domain/Project"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	approvalsModel "github.com/akashc777/OneCamp/models/postgres/Approvals"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	restrictionModel "github.com/akashc777/OneCamp/models/postgres/TaskRestriction"
	taskStatusModel "github.com/akashc777/OneCamp/models/postgres/TaskStatus"
	mailModel "github.com/akashc777/OneCamp/models/postgres/TriageMail"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/services/collab"
	"github.com/dgraph-io/dgo/v230"
	"github.com/google/uuid"
)

func CreateProject(ctx context.Context, projectName string, createdByUserDgraphUID string, createdByUserUUID uuid.UUID, teamDgraphInfo *dgraphStruct.DgraphTeam, teamUUID uuid.UUID, userDgraphInfo *dgraphStruct.DgraphUser) (dgraphProject *dgraphStruct.DgraphProject, err error) {

	currentTime := time.Now()
	projectUUID := uuid.New()
	zeroUnixTime := time.Time{}

	err = nameTaken(domain.CreateProject(ctx, projectUUID, projectName, teamUUID, createdByUserUUID, currentTime), projectName, false)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateProject failed to create new project in postgres err: %+v", err)
		return
	}
	// Its key, from its name ("Q4 launch" is Q4). One that fails is logged:
	// its first task, or the projects.keys sweep, gives it one.
	if _, kerr := taskKeys.Ensure(ctx, projectUUID, projectName); kerr != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateProject couldn't give project %s a key yet: %+v", projectUUID, kerr)
	}

	dgraphProject = &dgraphStruct.DgraphProject{
		Uid:  "uid(project)",
		Uuid: projectUUID.String(),
		Members: []*dgraphStruct.DgraphUser{{
			Uid: createdByUserDgraphUID,
			Projects: []*dgraphStruct.DgraphProject{{
				Uid: "uid(project)",
			}},
		}},
		Admins: []*dgraphStruct.DgraphUser{{
			Uid: createdByUserDgraphUID,
		}},
		Team: &dgraphStruct.DgraphTeam{
			Uid: teamDgraphInfo.Uid,
			Projects: []*dgraphStruct.DgraphProject{{
				Uid: "uid(project)",
			}},
		},
		Name:      projectName,
		DeletedAt: &zeroUnixTime,
		CreatedAt: &currentTime,
		CreatedBy: &dgraphStruct.DgraphUser{
			Uid: userDgraphInfo.Uid,
		},
	}

	projectUID, err := domain.CreateOrUpdateDgraphProject(ctx, dgraphProject)

	// This read `len(projectUID) == 0 && err != nil` — AND, so it only caught the case where BOTH
	// signals were bad. A Dgraph error that still returned a uid, and an empty uid with no error,
	// both walked straight past it, and the function carried on to create notification rows and
	// an OpenSearch document for a project that may not exist. Either signal alone means the
	// project was not created, which is what the shared rule says.
	if helpers.DgraphWriteFailed(projectUID, err) {
		helpers.LogErrorWithContext(ctx, "business/CreateProject failed to create new project in dgraph err: %+v", err)

		// An empty uid with a nil error is still a failure; name it rather than returning nil.
		if err == nil {
			err = errors.New("dgraph returned no uid for the new project")
		}

		// Reverse the Postgres insert. Leaving it made this PERMANENTLY UNREPEATABLE: projects.
		// project_name is UNIQUE and project listings read Dgraph, so the row was a project
		// nobody could see that still owned the name, and every retry failed on the constraint.
		//
		// Safe here because tasks, notifications and github links are all written later, and they
		// are the only things referencing projects(id).
		_ = helpers.CompensateOnFailure(ctx, "project row for "+projectName,
			func(undoCtx context.Context) error {
				return domain.HardDeleteProject(undoCtx, projectUUID)
			})

		return
	}

	// The maker is a member now; their cached profile lists their projects,
	// and search is scoped by it.
	userDomain.InvalidateUserMemberships(ctx, createdByUserUUID.String())
	// And its admin: the graph's edge says so already, and the row says so
	// beside it (Work Access). A row that can't be written is the graph's
	// answer until the parity sweep writes it, which is admin too.
	if err := setRow(ctx, projectUUID, createdByUserUUID, roleModel.Admin, createdByUserUUID); err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateProject: the maker's role row for %s wasn't written, the graph's stands: %+v", projectUUID, err)
	}

	go userProjectNotificationBusiness.CreateProjectNotificationType(userDgraphInfo.Uuid, projectUUID.String(), postgressStruct.NOTIFICATION_TYPE_ALL)

	opensearchProject := &openSearchStruct.OpenSearchProject{
		Uuid:             projectUUID.String(),
		ProjectName:      projectName,
		ProjectTeamUuid:  teamDgraphInfo.Uuid,
		ProjectTeamName:  teamDgraphInfo.Name,
		ProjectCreatedAt: currentTime.Unix(),
		ProjectDeletedAt: nil,
	}

	helpers.GoSafeNamed("domain.CreateProjectInOpenSearch", func() { domain.CreateProjectInOpenSearch(opensearchProject) })
	joined(ctx, projectUUID, createdByUserUUID.String())

	return
}

// joined tells someone's open apps that a project became theirs, made by
// them or added to: they subscribe to its topic and show it without
// reconnecting. A bulk import's people are told nothing, as a channel's
// aren't.
func joined(ctx context.Context, projectUUID uuid.UUID, userUUID string) {
	if helpers.IsBulkImport(ctx) {
		return
	}
	mqttBusiness.PublishConversationAccess(mqttStruct.ACCESS_KIND_PROJECT, projectUUID.String(), mqttStruct.CONVERSATION_ADDED, userUUID)
}

func UpdateProjectName(ctx context.Context, projectName string, projectUUID uuid.UUID) (err error) {
	currentTime := time.Now()

	err = nameTaken(domain.UpdateProjectNameByProjectUUID(ctx, projectName, projectUUID, currentTime), projectName, false)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateProjectName failed to update project name in postgres err: %+v", err)
		return
	}

	dgraphProject := dgraphStruct.DgraphProject{
		Uid:       "uid(project)",
		Uuid:      projectUUID.String(),
		Name:      projectName,
		UpdatedAt: &currentTime,
	}

	_, err = domain.CreateOrUpdateDgraphProject(ctx, &dgraphProject)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateProjectName failed to update project name in dgraph err: %+v", err)
		return
	}

	// The name alone: a whole document would clear deleted_date and put an
	// archived project back in search.
	helpers.GoSafeNamed("domain.RenameProjectInOpenSearch", func() { domain.RenameProjectInOpenSearch(projectUUID.String(), projectName, currentTime.Unix()) })

	return
}

// AddLiveMemberToProject puts u (their graph node, as read with the project's
// team) in the project as a member when someone asks to: a project's members
// are live members of the workspace (principalBusiness.MayBeGiven, Postgres
// deciding, asked before the row and the edges are written). Someone
// deactivated is refused with a 409 that says so, and someone from outside or
// a bot with ErrNotAMember.
func AddLiveMemberToProject(ctx context.Context, projectUUID uuid.UUID, u *dgraphStruct.DgraphUser) error {
	if err := principalBusiness.MayBeGiven(ctx, u, principalBusiness.Added); err != nil {
		return err
	}
	return AddMemberToProject(ctx, projectUUID, u.Uid, u.Uuid)
}

// AddMemberToProject puts someone (their graph uid and user id) in the
// project as a member: the row first, then the edges (roles.go), so a write
// that fails halfway leaves them outside it. Unasked: a route adds through
// AddLiveMemberToProject. An import copies who was on the project (a
// deactivated match keeps their history) and the demo seeds live people.
func AddMemberToProject(ctx context.Context, projectUUID uuid.UUID, userDgraphUID string, userDgraphUUID string) (err error) {
	if who, perr := uuid.Parse(userDgraphUUID); perr == nil {
		if err = setRow(ctx, projectUUID, who, roleModel.Member, uuid.Nil); err != nil {
			helpers.LogErrorWithContext(ctx, "business/AddMemberToProject failed to write the role row err: %+v", err)
			return
		}
	}

	dgraphProject := dgraphStruct.DgraphProject{
		Uid:  "uid(project)",
		Uuid: projectUUID.String(),
		Members: []*dgraphStruct.DgraphUser{{
			Uid: userDgraphUID,
			Projects: []*dgraphStruct.DgraphProject{{
				Uid: "uid(project)",
			}},
		}},
	}

	_, err = domain.CreateOrUpdateDgraphProject(ctx, &dgraphProject)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddMemberToProject failed to add member to project in dgraph err: %+v", err)
		return
	}
	// Their cached profile lists the projects they had, and search covers
	// only what it lists.
	userDomain.InvalidateUserMemberships(ctx, userDgraphUUID)

	helpers.GoSafeNamed("userProjectNotificationBusiness.CreateProjectNotificationType", func() {
		userProjectNotificationBusiness.CreateProjectNotificationType(userDgraphUUID, projectUUID.String(), postgressStruct.NOTIFICATION_TYPE_ALL)
	})
	joined(ctx, projectUUID, userDgraphUUID)

	return
}

// AddAdminMemberToProject makes someone in the project (their graph uid and
// user id) one of its admins: the row first, which counts for nothing until
// the edge agrees, then the edge (roles.go). An import asks it; an admin is a
// live member of the workspace (principalBusiness.MayBeGiven, asked first).
func AddAdminMemberToProject(ctx context.Context, projectUUID uuid.UUID, userDgraphUID string, userUUID string) (err error) {
	if err = principalBusiness.MayBeGiven(ctx, &dgraphStruct.DgraphUser{Uid: userDgraphUID, Uuid: userUUID}, principalBusiness.Promoted); err != nil {
		return err
	}
	if who, perr := uuid.Parse(userUUID); perr == nil {
		if err = setRow(ctx, projectUUID, who, roleModel.Admin, uuid.Nil); err != nil {
			helpers.LogErrorWithContext(ctx, "business/AddAdminMemberToProject failed to write the role row err: %+v", err)
			return
		}
	}
	if err = addAdminEdgeOnly(ctx, projectUUID, userDgraphUID); err != nil {
		return
	}
	userDomain.InvalidateUserMemberships(ctx, userUUID)
	return
}

// addAdminEdgeOnly puts someone on the project's admin edge, and nothing
// else.
func addAdminEdgeOnly(ctx context.Context, projectUUID uuid.UUID, userDgraphUID string) error {
	dgraphProject := dgraphStruct.DgraphProject{
		Uid:  "uid(project)",
		Uuid: projectUUID.String(),
		Admins: []*dgraphStruct.DgraphUser{{
			Uid: userDgraphUID,
		}},
	}
	if _, err := domain.CreateOrUpdateDgraphProject(ctx, &dgraphProject); err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddAdminMemberToProject failed to add admin member to project in dgraph err: %+v", err)
		return err
	}
	return nil
}

// RemoveMemberFromProject takes someone off the project: the edges first, so
// they are out of it at once, then their row (roles.go).
func RemoveMemberFromProject(ctx context.Context, userDgraphUID string, userDrgaphUUID string, projectDgraphUID string, projectDgraphUUID string) (err error) {

	err = domain.RemoveMemberFromProject(ctx, projectDgraphUID, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveMemberFromProject failed to remove admin member from project in dgraph err: %+v", err)
		return
	}
	// Their cached profile still lists the project, and search covers what it lists.
	userDomain.InvalidateUserMemberships(ctx, userDrgaphUUID)
	// And the broker: their open apps hold the project's topic, and the broker
	// never asks again about a topic a client holds.
	mqttBusiness.DropConversation(mqttStruct.ACCESS_KIND_PROJECT, projectDgraphUUID, userDrgaphUUID)
	// And their open docs and boards: a doc the project's space opened was
	// authorised when its socket connected. Closed, their tabs reconnect and
	// are authorised afresh.
	collab.ClosePeopleLater(userDrgaphUUID)

	helpers.GoSafeNamed("userProjectNotificationBusiness.DeleteNotificationTypeWhenUserIsRemovedFormProject", func() {
		userProjectNotificationBusiness.DeleteNotificationTypeWhenUserIsRemovedFormProject(userDrgaphUUID, projectDgraphUUID)
	})

	// A row left behind gives nothing (nobody is in a project without its
	// edge) and the parity sweep takes it away.
	projectID, perr := uuid.Parse(projectDgraphUUID)
	who, uerr := uuid.Parse(userDrgaphUUID)
	if perr == nil && uerr == nil {
		// The role row is kept, marked by whoever took them off (V-184).
		by, _, _ := auditBusiness.ActorFromContext(ctx)
		if derr := deleteRow(ctx, projectID, who, by); derr != nil {
			helpers.LogErrorWithContext(ctx, "business/RemoveMemberFromProject: their role row in %s stays for the sweep: %+v", projectDgraphUUID, derr)
		}
		// Leaving a project leaves its restricted tasks too (WA2). A grant
		// left behind lets no one in: reading a task needs the project. The
		// grants are marked, by the same person (V-179).
		if gerr := restrictionModel.DropGrantsIn(ctx, []uuid.UUID{projectID}, who, by); gerr != nil {
			helpers.LogErrorWithContext(ctx, "business/RemoveMemberFromProject: their grants in %s stay, and let them into nothing: %+v", projectDgraphUUID, gerr)
		}
	}
	return
}

// projectSearchCascades and projectMemoryCascades run each project's search
// marks, and its memory's archive and restore, one at a time in the order the
// project was archived and restored. Each started on goroutines of their own,
// so an archive and a restore close together raced, and a restore whose
// clear finished before the archive's mark left a live project's tasks,
// comments, files and AI embeddings out of search (and its memory archived).
var projectSearchCascades, projectMemoryCascades helpers.InOrder

// projectInSearch marks a project, and its tasks, comments, files and AI
// embeddings, archived at archivedAt in search or, archivedAt nil, live
// again. A seam for tests.
var projectInSearch = func(projectUUID string, archivedAt *int64, dgraphProjectInfo *dgraphStruct.DgraphProject) {
	domain.UpdateProjectWithAttachmentsInOpenSearch(&openSearchStruct.OpenSearchProject{Uuid: projectUUID, ProjectDeletedAt: archivedAt}, dgraphProjectInfo)
	content := []string{"task_project_id", "comment_project_id", "attachment_project_id"}
	if archivedAt != nil {
		_ = globalSearchDomain.SyncCascadingDeletionInOpenSearch(content, projectUUID, *archivedAt, []string{"tasks", "comments", "attachments"}, "cascade")
		// AI embeddings of the project's tasks and comments
		_ = globalSearchDomain.SyncCascadingDeletionInOpenSearch([]string{"project_uuid"}, projectUUID, *archivedAt, []string{"ai_embeddings"}, "cascade")
		return
	}
	_ = globalSearchDomain.SyncCascadingUnarchiveInOpenSearch(content, projectUUID, []string{"tasks", "comments", "attachments"}, "cascade")
	_ = globalSearchDomain.SyncCascadingUnarchiveInOpenSearch([]string{"project_uuid"}, projectUUID, []string{"ai_embeddings"}, "cascade")
}

func ArchiveProjectByProjectUUID(ctx context.Context, projectUUID uuid.UUID, dgraphProjectInfo *dgraphStruct.DgraphProject) (err error) {

	currentTime := time.Now()

	// Its mailbox stops in the same transaction (business/TriageMail): a
	// deleted project's mail is never read, and its sealed password is wiped.
	err = pgexec.InTx(ctx, func(ctx context.Context) error {
		if err := domain.UpdateProjectDeletedTimeByUUID(ctx, projectUUID, &currentTime, &currentTime); err != nil {
			return err
		}
		return mailModel.StopForProject(ctx, projectUUID)
	})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveProjectByProjectUUID failed to update delete time err: %+v", err)
		return
	}

	dgraphProject := &dgraphStruct.DgraphProject{
		Uid:       "uid(project)",
		Uuid:      projectUUID.String(),
		DeletedAt: &currentTime,
		UpdatedAt: &currentTime,
	}

	_, err = domain.CreateOrUpdateDgraphProject(ctx, dgraphProject)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveProjectByProjectUUID failed to update delete time in postgres err: %+v", err)
		return
	}

	// Its tasks go on without their open requests for approval, as a deleted
	// task does (business/Task WentOn): each closes as moved on, so no waiting
	// list keeps it and a late answer is told it's closed. A failure leaves
	// them open: logged.
	if cerr := approvalsModel.CloseOpenForProject(ctx, projectUUID, approvalsModel.MovedOn); cerr != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveProjectByProjectUUID: closing the open requests of %s's tasks: %v", projectUUID, cerr)
	}

	prID, archivedAt := projectUUID.String(), helpers.Int64Pointer(currentTime.Unix())
	projectSearchCascades.Go(prID, "project.search-archive", func() { projectInSearch(prID, archivedAt, dgraphProjectInfo) })
	// Cascade the archive into the memory layer by SCOPE so facts derived
	// from this project's tasks/threads stop surfacing. Reversible via
	// UnArchiveProjectUUID. In the background, so a slow memory store never
	// extends the archive request, in turn with the project's restores.
	projectMemoryCascades.Go(prID, "project.memory-archive", func() {
		ai.ArchiveMemoryByScope(context.Background(), memoryModels.ScopeRef{ProjectUUID: prID})
	})

	return

}

func UnArchiveProjectUUID(ctx context.Context, projectUUID uuid.UUID, dgraphProjectInfo *dgraphStruct.DgraphProject) (err error) {

	currentTime := time.Now()
	zeroUnixTime := time.Time{}

	err = restoreNameTaken(ctx, domain.UpdateProjectDeletedTimeToNullByUUID(ctx, projectUUID, &currentTime), projectUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UnArchiveProjectUUID failed to update delete time in postgres err: %+v", err)
		return
	}

	dgraphProject := &dgraphStruct.DgraphProject{
		Uid:       "uid(project)",
		Uuid:      projectUUID.String(),
		DeletedAt: &zeroUnixTime,
	}

	_, err = domain.CreateOrUpdateDgraphProject(ctx, dgraphProject)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UnArchiveProjectUUID failed to update delete time in dgraph err: %+v", err)
		return
	}

	prID := projectUUID.String()
	projectSearchCascades.Go(prID, "project.search-restore", func() { projectInSearch(prID, nil, dgraphProjectInfo) })
	// Revive the memory items the archive cascade removed for this project
	// (never user-deleted ones), after the archive's cascade.
	projectMemoryCascades.Go(prID, "project.memory-restore", func() {
		ai.RestoreMemoryByScope(context.Background(), memoryModels.ScopeRef{ProjectUUID: prID})
	})

	return
}

func GetBasicDgraphProjectInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetBasicDgraphProjectInfo(ctx, projectUUID, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphProjectInfo failed to get project from dgraph err: %+v", err)
		return
	}

	return
}

func GetBasicDgraphProjectInfoWithTaskUUID(ctx context.Context, projectUUID string, userDgraphUID string, taskUUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetBasicDgraphProjectInfoWithTaskUUID(ctx, projectUUID, userDgraphUID, taskUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphProjectInfoWithTaskUUID failed to get project from dgraph err: %+v", err)
		return
	}

	return
}

func GetBasicDgraphProjectInfoWithGivenMemberUUID(ctx context.Context, projectUUID string, userDgraphUID string, memberUUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {

	dgraphProject, err = domain.GetBasicDgraphProjectInfoWithGivenMemberUUID(ctx, projectUUID, userDgraphUID, memberUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphProjectInfoWithGivenMemberUUID failed to get project info from dgraph err: %+v", err)
		return
	}

	return

}

func GetDgraphProjectCombinedMemberInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetDgraphProjectMemberInfo(ctx, projectUUID, userDgraphUID)

	if err != nil || dgraphProject == nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectCombinedMemberInfo failed to get project from dgraph err: %+v", err)
		return
	}

	dgraphStruct.MarkAdmins(dgraphProject.Members, dgraphProject.Admins)

	// dgraphProject.Admins = nil

	return

}

func GetDgraphProjectMemberInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetDgraphProjectMemberInfo(ctx, projectUUID, userDgraphUID)

	if err != nil || dgraphProject == nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectMemberInfo failed to get project from dgraph err: %+v", err)
		return
	}

	dgraphStruct.MarkAdmins(dgraphProject.Members, dgraphProject.Admins)

	dgraphProject.Admins = nil

	return
}

// ProjectsForNewTask is the projects the person may add tasks to, by name:
// what New task picks from (PROJECTS-20). A member's are there as well as an
// admin's; each carries its people, so the one picked has someone to give
// the task to, and its key.
func ProjectsForNewTask(ctx context.Context, who *userModels.UserInfo) ([]*dgraphStruct.DgraphProject, error) {
	projects, err := domain.GetDgraphProjectsForNewTask(ctx, who.UserDgraphInfo.Uid)
	if err != nil {
		return nil, err
	}
	standings, err := workAccess.OfMany(ctx, who.UserDgraphInfo.Uuid, projects)
	if err != nil {
		return nil, err
	}
	out := TasksGoIn(projects, standings)
	taskKeys.LayProjects(ctx, out...)
	return out, nil
}

// TasksGoIn is the projects among ps the person may add tasks to, by their
// standings (Work Access, by lower-case project id; Standing.AddsTasks): not
// an archived one, nor one where they only read or comment, nor one whose
// tasks only its admins change when they aren't one. Ordered by name,
// whatever its case. Pure.
func TasksGoIn(ps []*dgraphStruct.DgraphProject, standings map[string]workAccess.Standing) []*dgraphStruct.DgraphProject {
	out := []*dgraphStruct.DgraphProject{}
	for _, p := range ps {
		if p == nil {
			continue
		}
		if standings[strings.ToLower(p.Uuid)].AddsTasks() {
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func GetDgraphProjectListByAdminDgraphUID(ctx context.Context, userDgraphUID string) (dgraphProject []*dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetDgraphProjectListByAdminDgraphUID(ctx, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectListByAdminDgraphUID failed to get project list from dgraph err: %+v", err)
		return
	}

	return
}

func GetDgraphProjectTaskList(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, sortQuery string, pageSize int, pageIndex int, getAll bool) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	return taskList(ctx, projectUUID, userDgraphUID, filterQuery, sortQuery, pageSize, pageIndex, getAll, false, false)
}

// GetDgraphProjectTaskListWithFields is GetDgraphProjectTaskList with each
// task's field values as the reader may read them (TaskField), read in the
// same batch as its other facts: the task list's own answer. Its first page
// carries the project's default view (DefaultView), read in that batch too.
func GetDgraphProjectTaskListWithFields(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, sortQuery string, pageSize int, pageIndex int, getAll bool) (*dgraphStruct.DgraphProject, error) {
	return taskList(ctx, projectUUID, userDgraphUID, filterQuery, sortQuery, pageSize, pageIndex, getAll, true, pageIndex == 0)
}

// ListReadsInOne is whether a task list is read with its project in one
// graph query (OpenProjectTaskPage): a page in the graph's own order.
func ListReadsInOne(sortQuery string, pageSize int, getAll bool) bool {
	return !getAll && pageSize > 0 && !dgraphquery.SideOrdered(sortQuery)
}

// OpenProjectTaskPage reads, in one graph query, the project as
// GetBasicDgraphProjectInfo reads it with the reader's place in it (gate),
// and a page of its task list (ListReadsInOne says which lists can be), laid
// as GetDgraphProjectTaskListWithFields lays it. The caller decides access
// from gate before it hands out page: the same answer, never a second read.
// Its first page carries the project's default view (DefaultView), read in
// the batch that lays its tasks, and only for a reader who is in.
func OpenProjectTaskPage(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, sortQuery string, pageSize int, pageIndex int) (gate *dgraphStruct.DgraphProject, page *dgraphStruct.DgraphProject, err error) {
	gate, page, err = domain.GetDgraphProjectTaskPageGated(ctx, projectUUID, userDgraphUID, filterQuery, sortQuery, dgraphquery.Page{First: pageSize, Offset: pageIndex * pageSize})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/OpenProjectTaskPage failed to read the project and its task list from dgraph err: %+v", err)
		return nil, nil, err
	}
	if gate.ReaderIsIn() {
		layListed(ctx, page.Tasks, true, true, defaultPlanned(ctx, projectUUID, page, pageIndex == 0)...)
	}
	return gate, page, nil
}

func taskList(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, sortQuery string, pageSize int, pageIndex int, getAll bool, withFields bool, withDefault bool) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	if dgraphquery.SideOrdered(sortQuery) {
		dgraphProject, err = sideTaskList(ctx, sortQuery, projectUUID, userDgraphUID, filterQuery, pageSize, pageIndex, getAll)
	} else {
		dgraphProject, err = domain.GetDgraphProjectTaskList(ctx, projectUUID, userDgraphUID, filterQuery, sortQuery, pageSize, pageIndex, getAll)
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectTaskList failed to get project task list from dgraph err: %+v", err)
		return
	}

	if dgraphProject != nil {
		layListed(ctx, dgraphProject.Tasks, withFields, true, defaultPlanned(ctx, projectUUID, dgraphProject, withDefault)...)
	}

	return
}

// layListed lays on the tasks a list or board shows what the graph doesn't
// hold: GitHub's facts, keys and types and the layers (SLA), each one's
// milestone (milestones: only a list groups by milestone, so a board never
// reads them), and, withFields,
// the field values their reader may read. The reads that don't wait on one
// another go to Postgres in one round trip (pgexec.Together), with the
// caller's own reads (also: a list's default view), which go even when there
// are no tasks; a failure is logged and the answer still goes, as each one's
// own did.
func layListed(ctx context.Context, tasks []*dgraphStruct.DgraphTask, withFields, milestones bool, also ...pgexec.Planned) {
	var github, fields error
	var plans []pgexec.Planned
	if len(tasks) > 0 {
		plans = append(plans, taskBusiness.GitHubMetaPlanned(ctx, tasks, &github), taskKeys.Planned(ctx, tasks...))
		if milestones {
			plans = append(plans, milestonesPlanned(ctx, tasks))
		}
		if withFields {
			plans = append(plans, taskFieldBusiness.FieldValuesPlanned(ctx, taskFieldBusiness.ReaderOf(ctx), tasks, &fields))
		}
	}
	plans = append(plans, also...)
	if len(plans) == 0 {
		return
	}
	pgexec.Together(ctx, plans...)
	if fields != nil {
		helpers.LogErrorWithContext(ctx, "business/layListed couldn't lay %d tasks' field values err: %+v", len(tasks), fields)
	}
}

// defaultPlanned is, on a list's first page, the plan that reads the
// project's default view onto page (DefaultView) in the batch that lays its
// tasks (taskViewBusiness.DefaultPlanned); none on any other page.
func defaultPlanned(ctx context.Context, projectUUID string, page *dgraphStruct.DgraphProject, first bool) []pgexec.Planned {
	if !first {
		return nil
	}
	return []pgexec.Planned{taskViewBusiness.DefaultPlanned(ctx, projectUUID, &page.DefaultView)}
}

// GetDgraphProjectTaskListForKanban is a project's board: each open column's
// first openLimit cards in board order (all of them when openLimit is 0),
// each closed column's newest closedLimit (all when 0), and how many tasks
// every column holds (ColumnCounts). It reads the columns' places, picks the
// cards, then reads those cards, in one snapshot; Dgraph's own sorted read
// stopped at 1,000 a column without saying so.
func GetDgraphProjectTaskListForKanban(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, openLimit int, closedLimit int) (*dgraphStruct.DgraphProject, error) {
	return board(ctx, projectUUID, userDgraphUID, filterQuery, openLimit, closedLimit, false)
}

// BoardWithFields is GetDgraphProjectTaskListForKanban with each card's field
// values as the reader may read them (TaskField), read in the same batch as
// its other facts: the board's own answer.
func BoardWithFields(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, openLimit int, closedLimit int) (*dgraphStruct.DgraphProject, error) {
	return board(ctx, projectUUID, userDgraphUID, filterQuery, openLimit, closedLimit, true)
}

func board(ctx context.Context, projectUUID string, userDgraphUID string, filterQuery string, openLimit int, closedLimit int, withFields bool) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	// The project's own statuses each have a column of their own.
	var known []string
	isKnown := map[string]bool{}
	if projectID, perr := uuid.Parse(projectUUID); perr == nil {
		statuses, serr := taskStatusModel.List(ctx, projectID)
		if serr != nil {
			helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectTaskListForKanban failed to read the project's statuses err: %+v", serr)
			return nil, serr
		}
		for _, s := range statuses {
			known = append(known, s.ID.String())
			isKnown[s.ID.String()] = true
		}
	}
	partOf := func(t *dgraphStruct.DgraphTask) string {
		if t.CustomStatus != nil && isKnown[*t.CustomStatus] {
			return *t.CustomStatus
		}
		return ""
	}

	err = dgraphInit.InSnapshot(ctx, func(txn *dgo.Txn) error {
		project, places, err := domain.GetDgraphProjectBoardPlaces(ctx, txn, projectUUID, userDgraphUID, filterQuery, closedLimit)
		if err != nil {
			return err
		}
		picks, uids := taskrank.Pick(places, openLimit, partOf)
		cards, err := domain.GetDgraphProjectBoardCards(ctx, txn, uids)
		if err != nil {
			return err
		}
		for key, column := range taskrank.Fill(picks, cards) {
			*project.Column(key) = column
		}
		project.ColumnCounts = dgraphStruct.ColumnCounts(places, known)
		project.TasksDoneCount = places["done"].Count
		project.TasksCanceledCount = places["canceled"].Count
		dgraphProject = project
		return nil
	})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectTaskListForKanban failed to get project task list from dgraph err: %+v", err)
		return nil, err
	}

	var allTasks []*dgraphStruct.DgraphTask
	for _, c := range dgraphStruct.BoardColumns {
		allTasks = append(allTasks, *dgraphProject.Column(c.Key)...)
	}
	layListed(ctx, allTasks, withFields, false)

	return
}

func GetDgraphProjectAttachmentsInfo(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetDgraphProjectAttachmentsInfo(ctx, projectUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectAttachmentsInfo failed to get project task list from dgraph err: %+v", err)
		return
	}

	return
}

func AddAttachmentToProjectDgraph(ctx context.Context, projectUUID uuid.UUID, projectInput *adapter.CreateOrUpdateProjectInput, userInfo *dgraphStruct.DgraphUser) (err error) {

	// Only files the writer uploaded to the project: any other entry would
	// open for no one (business/Attachment OwnFiles).
	if projectInput.Attachments, err = attachmentBusiness.OwnFiles(ctx, userInfo.Uuid, postgressStruct.ATTACHMENT_SRC_PROJECT, projectUUID.String(), projectInput.Attachments); err != nil {
		return err
	}
	if len(projectInput.Attachments) == 0 {
		return nil
	}

	// A touch, not a restore: a file added to an archived project leaves it
	// archived and its name free (reviewer 596 F1).
	currentTime := time.Now()
	if err = domain.TouchProject(ctx, projectUUID, currentTime); err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddAttachmentToProjectDgraph failed to update project in postgres err: %+v", err)
		return
	}

	// New nodes from the upload's own fields: never a node the request names.
	projectInput.Attachments = dgraphStruct.NewAttachments(projectInput.Attachments, userInfo.Uid, currentTime)

	dgraphProject := &dgraphStruct.DgraphProject{
		Uid:         "uid(project)",
		Uuid:        projectUUID.String(),
		Attachments: projectInput.Attachments,
	}

	_, err = domain.CreateOrUpdateDgraphProject(ctx, dgraphProject)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddAttachmentToProjectDgraph failed to add attachments to project err: %+v", err)
		return
	}

	helpers.GoSafeNamed("domain.CreateProjectkAttachmentsInOpensearch", func() {
		domain.CreateProjectkAttachmentsInOpensearch(&currentTime, projectUUID.String(), projectInput.Attachments, userInfo.Uuid)
	})

	return

}

func RemoveAttachmentFromProject(ctx context.Context, attachmentUUID uuid.UUID) (err error) {
	err = attachmentBusiness.ArchiveAttachmentByAttachmentUUID(ctx, attachmentUUID, "", "")
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveAttachmentFromProject failed to delete attachment from project err: %+v", err)
		return
	}

	return
}

func GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID(ctx context.Context, projectUUID string, userDgraphUID string, memberUUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID(ctx, projectUUID, userDgraphUID, memberUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID failed to get projectInfo err: %+v", err)
		return
	}

	return
}

func GetDgraphProjectInfoAndTeamAdminFlag(ctx context.Context, projectUUID string, userDgraphUID string) (dgraphProject *dgraphStruct.DgraphProject, err error) {
	dgraphProject, err = domain.GetDgraphProjectInfoAndTeamAdminFlagAndAttachments(ctx, projectUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphProjectInfoAndTeamAdminFlag failed to get projectInfo err: %+v", err)
		return
	}

	return
}

// MaxTimelineTasks is the most tasks a project's timeline is sent: the newest
// ones, which is every task in all but the largest projects.
const MaxTimelineTasks = 2000

// GetProjectTimeline is what a project's timeline draws; see
// domain.GetDgraphProjectTimeline.
func GetProjectTimeline(ctx context.Context, projectUUID, userDgraphUID string) (*dgraphStruct.DgraphProject, error) {
	p, err := domain.GetDgraphProjectTimeline(ctx, projectUUID, userDgraphUID, MaxTimelineTasks)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetProjectTimeline err: %+v", err)
		return p, err
	}
	if p != nil {
		keepOwnBlockers(p.Tasks)
		taskKeys.Lay(ctx, p.Tasks...)
	}
	return p, nil
}
