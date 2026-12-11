package business

import (
	"context"
	"errors"
	followBusiness "github.com/akashc777/OneCamp/business/Follow"
	"github.com/akashc777/OneCamp/models/pgexec"
	"slices"
	"strconv"
	"strings"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/Task"
	syncBusiness "github.com/akashc777/OneCamp/business"
	activityBusiness "github.com/akashc777/OneCamp/business/Activity"
	businessAttachment "github.com/akashc777/OneCamp/business/Attachment"
	businessComment "github.com/akashc777/OneCamp/business/Comment"
	integrationBusiness "github.com/akashc777/OneCamp/business/Integration"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	refsBusiness "github.com/akashc777/OneCamp/business/Refs"
	taskKeys "github.com/akashc777/OneCamp/business/TaskKeys"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userProjectNotificationBusiness "github.com/akashc777/OneCamp/business/UserProjectNotification"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	workFeed "github.com/akashc777/OneCamp/business/WorkFeed"

	taskStatusBusiness "github.com/akashc777/OneCamp/business/TaskStatus"
	githubCommentMappingDomain "github.com/akashc777/OneCamp/domain/GitHubCommentMapping"
	globalSearchDomain "github.com/akashc777/OneCamp/domain/GlobalSearch"
	domain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/taskread"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

func CreateTaskComment(ctx context.Context, taskUUID uuid.UUID, rawTaskDgraph *dgraphStruct.DgraphTask, createdByUser *model.UserInfo, createTaskCommentInfoInput *adapter.CreateOrUpdateTaskCommentInput, mentionsDgraphUsersList []*dgraphStruct.DgraphUser) (commentInfoRes *adapter.OutputCreateCommentForTask, err error) {

	commentUUID := uuid.New()
	currentTime := time.Now()
	if createTaskCommentInfoInput.CreatedAt != nil {
		currentTime = *createTaskCommentInfoInput.CreatedAt
	}
	zeroUnixTime := time.Time{}

	// Only files the writer uploaded to the task's project (OwnFiles).
	commentProject := ""
	if rawTaskDgraph != nil && rawTaskDgraph.Project != nil {
		commentProject = rawTaskDgraph.Project.Uuid
	}
	if createTaskCommentInfoInput.Attachments, err = businessAttachment.OwnFiles(ctx, createdByUser.UserPostgresInfo.Id.String(), postgressStruct.ATTACHMENT_SRC_PROJECT, commentProject, createTaskCommentInfoInput.Attachments); err != nil {
		return nil, err
	}

	var commentMentions []*dgraphStruct.DgraphUser

	for _, mention := range mentionsDgraphUsersList {
		commentMentions = append(commentMentions, &dgraphStruct.DgraphUser{
			DType: []string{"User"},
			Uid:   mention.Uid,
		})
	}

	// New nodes from the upload's own fields: never a node the request names.
	createTaskCommentInfoInput.Attachments = dgraphStruct.NewAttachments(createTaskCommentInfoInput.Attachments, createdByUser.UserDgraphInfo.Uid, currentTime)

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:  "uid(ta)",
		Uuid: rawTaskDgraph.Uuid,
		Comments: []*dgraphStruct.DgraphComment{
			{
				DType: []string{"Comment"},
				Uid:   "uid(co)",
				Uuid:  commentUUID.String(),
				Text:  createTaskCommentInfoInput.CommentBody,
				Task: &dgraphStruct.DgraphTask{
					Uid: "uid(ta)",
				},
				// Whom the comment is addressed to, as the live item and the
				// push have it: the feed and the badge list it for them.
				ContentAddedBy: &dgraphStruct.DgraphUser{
					Uid: addressedTo(rawTaskDgraph, createdByUser.UserDgraphInfo.Uid),
				},
				Attachments: createTaskCommentInfoInput.Attachments,
				CreatedAt:   &currentTime,
				DeletedAt:   &zeroUnixTime,
				Mentions: &dgraphStruct.DgraphMentions{
					CreatedAt:   &currentTime,
					Mentions:    commentMentions,
					CommentUuid: commentUUID.String(),
					Comment: &dgraphStruct.DgraphComment{
						Uid: "uid(co)",
					},
					DType: []string{"Mention"},
				},
				CommentBy: &dgraphStruct.DgraphUser{
					Uid: createdByUser.UserDgraphInfo.Uid,
				},
			},
		},
	}

	_, err = businessComment.CreateCommentInTask(ctx, dgraphTask, createdByUser, commentUUID, currentTime, rawTaskDgraph, mentionsDgraphUsersList)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateTaskComment Failed to create comment in dgraph err: %+v", err)
		return
	}

	taskCommentMqttStruct := &mqttStruct.MqttTaskComment{
		Type:           mqttStruct.TYPE_CREATE,
		CommentUuid:    commentUUID.String(),
		TaskUuid:       rawTaskDgraph.Uuid,
		UserUuid:       createdByUser.UserDgraphInfo.Uuid,
		UserName:       createdByUser.UserDgraphInfo.DisplayName(),
		UserProfileKey: createdByUser.UserDgraphInfo.ProfileKey,
		CreatedAt:      &currentTime,
		HTMLText:       createTaskCommentInfoInput.CommentBody,
		Attachments:    createTaskCommentInfoInput.Attachments,
	}

	helpers.GoSafeNamed("mqttBusiness.PublishTaskComment", func() { mqttBusiness.PublishTaskComment(taskCommentMqttStruct, rawTaskDgraph.Project.Uuid) })

	commentInfoRes = &adapter.OutputCreateCommentForTask{
		Uuid:             commentUUID.String(),
		CommentCreatedAt: currentTime,
	}

	if !helpers.Quiet(ctx) { // a move of data tells nobody (QuietMove)
		go publishTaskCommentActivity(createTaskCommentInfoInput.CommentBody, &currentTime, mentionsDgraphUsersList, commentUUID.String(), rawTaskDgraph, &createdByUser.UserDgraphInfo)
	}

	// Notify listeners (an AI teammate working this task can resume/continue on
	// a human reply). Loop-safe: a worker posting an agent's own status comment
	// tags the context workflow-generated, so the event bus skips listeners for
	// it. The plain-text body is sent so the agent reads what was said.
	go webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "task.comment.created", map[string]interface{}{
		"task_id":   rawTaskDgraph.Uuid,
		"author_id": createdByUser.UserDgraphInfo.Uuid,
		"body":      helpers.HTMLToPlainText(createTaskCommentInfoInput.CommentBody),
	})

	if !createTaskCommentInfoInput.SkipGitHubSync {
		go syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "comment", map[string]interface{}{
			"comment_body": createTaskCommentInfoInput.CommentBody,
			"comment_uuid": commentUUID.String(),
		})
	}

	return
}

func publishTaskCommentActivity(commentBody string, currentTime *time.Time, mentionsDgraphUsersList []*dgraphStruct.DgraphUser, commentUUID string, rawTaskDgraph *dgraphStruct.DgraphTask, createdByUserDgraph *dgraphStruct.DgraphUser) {
	ctx := context.Background()
	mentionUUIDs := []string{}
	for _, m := range mentionsDgraphUsersList {
		mentionUUIDs = append(mentionUUIDs, m.Uuid)
	}

	eligibleMentionsUserIDs, err := userProjectNotificationBusiness.GetEligibleUsersForProjectActivity(ctx, rawTaskDgraph.Project.Uuid, createdByUserDgraph.Uuid, mentionUUIDs, true)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/publishTaskCommentActivity Failed to get users uuids err: %+v", err)
		return
	}

	for _, recipientID := range eligibleMentionsUserIDs {
		activityItem := &dgraphModels.UnifiedActivityItem{
			ActivityType: mqttStruct.MESSAGE_ACTIVITY_MENTION,
			Time:         time.Now().UTC().Format(time.RFC3339Nano),
			Comment: &dgraphStruct.DgraphComment{
				Uuid: commentUUID,
				Text: commentBody,
				CommentBy: &dgraphStruct.DgraphUser{
					Uuid:     createdByUserDgraph.Uuid,
					UserName: createdByUserDgraph.DisplayName(),
				},
				Task: &dgraphStruct.DgraphTask{
					Uuid: rawTaskDgraph.Uuid,
					Name: rawTaskDgraph.Name,
					Project: &dgraphStruct.DgraphProject{
						Uuid: rawTaskDgraph.Project.Uuid,
					},
				},
				CreatedAt: currentTime,
			},
		}
		activityBusiness.PublishActivityToUser(recipientID, activityItem)
	}

	recipient := commentRecipient(rawTaskDgraph, createdByUserDgraph.Uuid)
	if recipient == "" {
		return
	}
	// Only someone who may still read the task: the creator of an unassigned
	// task may have been taken off its project since.
	readers, err := domain.Readers(ctx, rawTaskDgraph.Uuid, []string{recipient})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/publishTaskCommentActivity could not check who may read the task, telling nobody: %+v", err)
		return
	}
	if !readers[recipient] {
		return
	}

	activityItem := &dgraphModels.UnifiedActivityItem{
		ActivityType: mqttStruct.MESSAGE_ACTIVITY_COMMENT,
		Time:         time.Now().UTC().Format(time.RFC3339Nano),
		Comment: &dgraphStruct.DgraphComment{
			Uuid: commentUUID,
			Text: commentBody,
			CommentBy: &dgraphStruct.DgraphUser{
				Uuid:     createdByUserDgraph.Uuid,
				UserName: createdByUserDgraph.DisplayName(),
			},
			Task: &dgraphStruct.DgraphTask{
				Uuid: rawTaskDgraph.Uuid,
				Name: rawTaskDgraph.Name,
				Project: &dgraphStruct.DgraphProject{
					Uuid: rawTaskDgraph.Project.Uuid,
				},
			},
			CreatedAt: currentTime,
		},
	}
	activityBusiness.PublishActivityToUser(recipient, activityItem)
}

// commentRecipient is who hears about a new comment on a task: its assignee,
// or its creator when nobody is assigned, and nobody when that is the person
// who wrote it. The creator was named by their graph uid, which no one listens
// on, so comments on an unassigned task (a client's approval included) reached
// nobody. Pure.
func commentRecipient(task *dgraphStruct.DgraphTask, commenterUUID string) string {
	recipient := ""
	if to := businessComment.Addressee(task); to != nil {
		recipient = to.Uuid
	}
	if recipient == commenterUUID {
		return ""
	}
	return recipient
}

// addressedTo is the graph uid a new comment on task is owned by: its
// Addressee's (business/Comment), or the writer's (writerUID) when the task read names no uid
// for them. Pure.
func addressedTo(task *dgraphStruct.DgraphTask, writerUID string) string {
	if to := businessComment.Addressee(task); to != nil && to.Uid != "" {
		return to.Uid
	}
	return writerUID
}

func UpdateTaskCommentBody(ctx context.Context, commentUUID uuid.UUID, createTaskCommentInfoInput *adapter.CreateOrUpdateTaskCommentInput, rawDgraphCommentInfo *dgraphStruct.DgraphComment, mentionsDgraphUsersList []*dgraphStruct.DgraphUser) (err error) {

	currentTime := time.Now()

	var commentMentions []*dgraphStruct.DgraphUser

	for _, mention := range mentionsDgraphUsersList {
		commentMentions = append(commentMentions, &dgraphStruct.DgraphUser{
			DType: []string{"User"},
			Uid:   mention.Uid,
		})
	}

	dgraphComment := dgraphStruct.DgraphComment{
		Uid:   "uid(co)",
		Uuid:  createTaskCommentInfoInput.Uuid,
		DType: []string{"Comment"},
		Text:  createTaskCommentInfoInput.CommentBody,
		// Attachments: commentInfo.MediaObj,
		Mentions: &dgraphStruct.DgraphMentions{
			Uid: "uid(me)",
			Comment: &dgraphStruct.DgraphComment{
				Uid: "uid(co)",
			},
			CommentUuid: createTaskCommentInfoInput.Uuid,
			Mentions:    commentMentions,
		},
		UpdatedAt: &currentTime,
	}

	// Who the comment named before this save: only whom it adds is told.
	mentions, tellMentions := notificationBusiness.SaveOfMentions(ctx, "comment", commentUUID.String(), mentionsDgraphUsersList)

	err = businessComment.UpdateComment(ctx, &dgraphComment, commentUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskCommentBody Failed to update comment in dgraph err: %+v", err)
		return
	}
	if tellMentions {
		tellTaskMentionsAdded(ctx, notificationBusiness.ActorOf(ctx, rawDgraphCommentInfo.CommentBy.Uuid), rawDgraphCommentInfo.Task, commentUUID.String(), createTaskCommentInfoInput.CommentBody, mentions)
	}

	taskCommentMqttStruct := &mqttStruct.MqttTaskComment{
		Type:        mqttStruct.TYPE_UPDATE,
		CommentUuid: commentUUID.String(),
		TaskUuid:    createTaskCommentInfoInput.TaskUuid,
		UpdatedAt:   &currentTime,
		HTMLText:    createTaskCommentInfoInput.CommentBody,
	}

	helpers.GoSafeNamed("mqttBusiness.PublishTaskComment", func() { mqttBusiness.PublishTaskComment(taskCommentMqttStruct, rawDgraphCommentInfo.Task.Project.Uuid) })

	// Sync comment edit to GitHub if this comment was originally synced from GitHub.
	if !createTaskCommentInfoInput.SkipGitHubSync && rawDgraphCommentInfo.Task != nil && rawDgraphCommentInfo.Task.Uuid != "" {
		if taskUUID, parseErr := uuid.Parse(rawDgraphCommentInfo.Task.Uuid); parseErr == nil {
			if ghID, _, _, lookupErr := githubCommentMappingDomain.GetGitHubCommentIDByCommentUUID(ctx, commentUUID); lookupErr == nil && ghID > 0 {
				payload := map[string]interface{}{
					"github_comment_id": ghID,
					"comment_body":      createTaskCommentInfoInput.CommentBody,
				}
				helpers.GoSafeNamed("syncBusiness.EnqueueGitHubSync", func() { syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "comment_edit", payload) })
			}
		}
	}

	return
}

func ArchiveCommentByCommentUUID(ctx context.Context, commentUUID uuid.UUID, rawDgraphComment *dgraphStruct.DgraphComment) (err error) {

	currentTime := time.Now()
	dgraphComment := &dgraphStruct.DgraphComment{
		Uid:       "uid(co)",
		Uuid:      commentUUID.String(),
		DeletedAt: &currentTime,
		DType:     []string{"Comment"},
	}
	err = businessComment.DeleteComment(ctx, dgraphComment, currentTime, commentUUID, rawDgraphComment)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/ArchiveCommentByCommentUUID Failed to delete comment from post err: %+v",
			err)

		return
	}

	taskCommentMqttStruct := &mqttStruct.MqttTaskComment{
		Type:        mqttStruct.TYPE_DELETE,
		CommentUuid: commentUUID.String(),
		UpdatedAt:   &currentTime,
	}

	helpers.GoSafeNamed("mqttBusiness.PublishTaskComment", func() { mqttBusiness.PublishTaskComment(taskCommentMqttStruct, rawDgraphComment.Task.Project.Uuid) })

	// Sync comment delete to GitHub if this comment was originally synced from GitHub.
	if rawDgraphComment.Task != nil && rawDgraphComment.Task.Uuid != "" {
		if taskUUID, parseErr := uuid.Parse(rawDgraphComment.Task.Uuid); parseErr == nil {
			if ghID, _, _, lookupErr := githubCommentMappingDomain.GetGitHubCommentIDByCommentUUID(ctx, commentUUID); lookupErr == nil && ghID > 0 {
				payload := map[string]interface{}{
					"github_comment_id": ghID,
				}
				helpers.GoSafeNamed("syncBusiness.EnqueueGitHubSync", func() { syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "comment_delete", payload) })
			}
		}
	}

	return

}

func CreateSubTask(ctx context.Context, projectUUID uuid.UUID, userInfo *model.UserInfo, projectDgraphInfo *dgraphStruct.DgraphProject, assigneeDgraphInfo *dgraphStruct.DgraphUser, taskInfo adapter.CreateOrUpdateTaskInput) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	// Under an epic, or a task at the top or in one: never under a sub-task
	// (the work hierarchy, domain/Task MayParent).
	if len(projectDgraphInfo.Tasks) > 0 && projectDgraphInfo.Tasks[0] != nil {
		if err = mayHoldNew(ctx, projectUUID.String(), projectDgraphInfo.Tasks[0].Uuid); err != nil {
			return
		}
	}
	// As a task (CreateTask): given only to someone who can be given work and
	// who sees it (whoever sees its parent), with dates that are dates, before
	// anything is written.
	if assigneeDgraphInfo != nil {
		if err = principalBusiness.Unassignable(assigneeDgraphInfo, principalBusiness.Assigned); err != nil {
			return
		}
		parent := ""
		if len(projectDgraphInfo.Tasks) > 0 && projectDgraphInfo.Tasks[0] != nil {
			parent = projectDgraphInfo.Tasks[0].Uuid
		}
		if err = UnseeingNew(ctx, projectUUID.String(), parent, assigneeDgraphInfo); err != nil {
			return
		}
	}
	due, start, err := newTaskDates(taskInfo)
	if err != nil {
		return
	}

	currentTime := time.Now()
	taskUUID := uuid.New()
	zeroUnixTime := time.Time{}
	activityUUID := uuid.New()

	number, err := domain.CreateTask(ctx, taskUUID, projectUUID, userInfo.UserPostgresInfo.Id, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateSubTask failed to create new task in postgres err: %+v", err)
		return
	}
	settleKey(ctx, projectUUID, number)
	// A sub-task of a restricted task is kept to the same people, before
	// anyone is told of it (WA2).
	var parentUUID uuid.UUID
	if len(projectDgraphInfo.Tasks) > 0 && projectDgraphInfo.Tasks[0] != nil {
		parentUUID, _ = uuid.Parse(projectDgraphInfo.Tasks[0].Uuid)
	}
	if err = workAccess.SettleRestriction(ctx, taskUUID, parentUUID, userInfo.UserPostgresInfo.Id, currentTime); err != nil {
		helpers.LogErrorWithContext(ctx, "business/CreateSubTask couldn't keep the sub-task to its restricted parent's people err: %+v", err)
		return
	}

	dgraphTask = &dgraphStruct.DgraphTask{
		Uid:  "uid(task)",
		Uuid: taskUUID.String(),
		Project: &dgraphStruct.DgraphProject{
			Uid: projectDgraphInfo.Uid,
			Tasks: []*dgraphStruct.DgraphTask{{
				Uid: "uid(task)",
			}},
		},
		ParentTask: &dgraphStruct.DgraphTask{
			Uid: projectDgraphInfo.Tasks[0].Uid,
			SubTasks: []*dgraphStruct.DgraphTask{{
				Uid: "uid(task)",
			}},
			Activity: []*dgraphStruct.DgraphTaskActivity{{
				DType: []string{"activity"},
				Uuid:  activityUUID.String(),
				CreatedBy: &dgraphStruct.DgraphUser{
					Uid: userInfo.UserDgraphInfo.Uid,
				},
				Type:      dgraphStruct.ACTIVITY_TYPE_ADD_SUB_TASK,
				NextState: taskInfo.TaskName,
				LogTime:   &currentTime,
			}},
		},
		Team: &dgraphStruct.DgraphTeam{
			Uid: projectDgraphInfo.Team.Uid,
		},
		StartDate: &zeroUnixTime,
		DueDate:   &zeroUnixTime,
		Name:      taskInfo.TaskName,
		CreatedBy: &dgraphStruct.DgraphUser{
			Uid: userInfo.UserDgraphInfo.Uid,
		},
		Priority:  taskInfo.Priority,
		Status:    dgraphStruct.TASK_STATUS_TODO,
		CreatedAt: &currentTime,
		UpdatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}

	putNewDates(dgraphTask, due, start)

	emptyString := ""

	opensearchTask := &openSearchStruct.OpenSearchTask{
		Uuid:                  dgraphTask.Uuid,
		TaskName:              dgraphTask.Name,
		TaskDescription:       dgraphTask.Description,
		TaskAssigneeUuid:      &emptyString,
		TaskCreatedAt:         currentTime.Unix(),
		TaskDeletedAt:         nil,
		TaskProjectUuid:       projectDgraphInfo.Uuid,
		TaskProjectName:       projectDgraphInfo.Name,
		TaskStatus:            dgraphTask.Status,
		TaskPriority:          dgraphTask.Priority,
		TaskLabel:             dgraphTask.Label,
		TaskCreatedByUserUuid: userInfo.UserDgraphInfo.Uuid,
	}

	if assigneeDgraphInfo != nil {
		dgraphTask.Assignee = &dgraphStruct.DgraphUser{
			Uid: assigneeDgraphInfo.Uid,
			Tasks: []*dgraphStruct.DgraphTask{{
				Uid: "uid(task)",
			}},
		}
		opensearchTask.TaskAssigneeUuid = &assigneeDgraphInfo.Uuid
		opensearchTask.TaskAssigneeFullName = assigneeDgraphInfo.DisplayName()
	}

	taskUID, err := domain.CreateOrUpdateDgraphTask(ctx, dgraphTask)

	if helpers.DgraphWriteFailed(taskUID, err) {
		helpers.LogErrorWithContext(ctx, "business/CreateSubTask failed to create new sub task in dgraph err: %+v", err)
		return
	}
	made := *dgraphTask
	made.Assignee = assigneeDgraphInfo
	made.ParentTask = &dgraphStruct.DgraphTask{Uuid: projectDgraphInfo.Tasks[0].Uuid, Name: projectDgraphInfo.Tasks[0].Name}
	logChange(ctx, &userInfo.UserDgraphInfo, workFeed.TaskChange{Kind: workFeed.KindCreated, Project: projectUUID.String(),
		Task: &made, Fields: workFeed.TaskMade})

	var emptyAttachments []*dgraphStruct.DgraphAttachment

	helpers.GoSafeNamed("domain.CreateTaskWithAttachmentsInOpensearch", func() {
		domain.CreateTaskWithAttachmentsInOpensearch(opensearchTask, emptyAttachments, &userInfo.UserDgraphInfo)
	})

	// embed for AI Second Brain (async)
	assigneeUUIDStr := ""
	if assigneeDgraphInfo != nil {
		assigneeUUIDStr = assigneeDgraphInfo.Uuid
	}
	ai.EmbedTaskContent(taskInfo.TaskName, "", taskUUID.String(), projectDgraphInfo.Uuid, projectDgraphInfo.Team.Uuid, assigneeUUIDStr, userInfo.UserDgraphInfo.Uuid, userInfo.UserDgraphInfo.DisplayName())

	if assigneeDgraphInfo != nil {
		go integrationBusiness.SyncTaskToGoogleCalendar(context.Background(), taskUUID.String(), assigneeDgraphInfo.Uuid)
	}

	return
}

func RemoveAttachmentFromTask(ctx context.Context, attachmentUUID uuid.UUID, dgraphTaskUID string, userDgraphUID string) (err error) {
	err = businessAttachment.ArchiveAttachmentByAttachmentUUID(ctx, attachmentUUID, dgraphTaskUID, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveAttachmentFromTask failed to archive attachment err: %+v", err)
		return
	}

	return

}

func AddAttachmentToTask(ctx context.Context, taskUUID uuid.UUID, dgraphTaskInfo *dgraphStruct.DgraphTask, taskInfo *adapter.CreateOrUpdateTaskInput, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted: these writes set its deletion time to the
	// zero (live) value, so a late edit from an open tab, an agent or a sync
	// brought it back in the graph while Postgres still had it deleted.
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}

	// Only files the writer uploaded to the task's project: any other entry
	// would open for no one (business/Attachment OwnFiles).
	projectID := ""
	if dgraphTaskInfo != nil && dgraphTaskInfo.Project != nil {
		projectID = dgraphTaskInfo.Project.Uuid
	}
	if taskInfo.Attachments, err = businessAttachment.OwnFiles(ctx, userInfo.Uuid, postgressStruct.ATTACHMENT_SRC_PROJECT, projectID, taskInfo.Attachments); err != nil {
		return err
	}
	if len(taskInfo.Attachments) == 0 {
		return nil
	}

	zeroUnixTime := time.Time{}
	currentTime := time.Now()
	activityUUID := uuid.New()

	err = domain.UpdateTaskByTaskUUID(ctx, taskUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddAttachmentToTask failed to update task in postgres err: %+v", err)
		return
	}

	var newAttachmentsName []string

	var oldAttachmentsName []string

	// New nodes from the upload's own fields: never a node the request names.
	taskInfo.Attachments = dgraphStruct.NewAttachments(taskInfo.Attachments, userInfo.Uid, currentTime)
	for _, attachment := range taskInfo.Attachments {
		newAttachmentsName = append(newAttachmentsName, attachment.FileName)
	}

	for _, attachment := range dgraphTaskInfo.Attachments {
		oldAttachmentsName = append(oldAttachmentsName, attachment.FileName)
	}

	newState := strings.Join(append(newAttachmentsName, oldAttachmentsName...), ",")
	oldState := strings.Join(oldAttachmentsName, ",")

	dgraphTask := dgraphStruct.DgraphTask{
		Uid:  "uid(task)",
		Uuid: taskUUID.String(),
		Project: &dgraphStruct.DgraphProject{
			Uid: dgraphTaskInfo.Project.Uid,
		},
		Attachments: taskInfo.Attachments,
		DeletedAt:   &zeroUnixTime,
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid:      activityUUID.String(),
			Type:      dgraphStruct.ACTIVITY_TYPE_ADD_ATACHMENT,
			NextState: newState,
			PrevState: oldState,
			LogTime:   &currentTime,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
		}},
	}

	_, err = domain.CreateOrUpdateDgraphTask(ctx, &dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddAttachmentToTask failed to update task in dgraph err: %+v", err)
		return
	}

	helpers.GoSafeNamed("domain.CreateTaskAttachmentsInOpensearch", func() {
		domain.CreateTaskAttachmentsInOpensearch(&currentTime, dgraphTaskInfo, taskInfo.Attachments, userInfo)
	})

	return

}

// ErrBadDate is a new task's due or start date that isn't a date: the asker's
// to correct, refused before anything is written.
var ErrBadDate = errors.New("a due or start date is an RFC 3339 time, such as 2026-10-23T09:00:00Z")

// newTaskDates is a new task's due and start dates (nil: none given), read
// before anything is written: a date that didn't parse used to fail the task
// after its row was made.
func newTaskDates(in adapter.CreateOrUpdateTaskInput) (due, start *time.Time, err error) {
	read := func(s string) (*time.Time, error) {
		if s == "" {
			return nil, nil
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, ErrBadDate
		}
		return &t, nil
	}
	if due, err = read(in.DueDate); err != nil {
		return nil, nil, err
	}
	if start, err = read(in.StartDate); err != nil {
		return nil, nil, err
	}
	return due, start, nil
}

// putNewDates puts a new task's or sub-task's dates (newTaskDates) on it, and
// leaves what it was made with where none was given.
func putNewDates(t *dgraphStruct.DgraphTask, due, start *time.Time) {
	if due != nil {
		t.DueDate = due
	}
	if start != nil {
		t.StartDate = start
	}
}

// CreateTask makes a task as CreateTaskAsked does, for a caller whose status
// is the project's default or a data move's (DataMove): none of its tasks is
// held for approval, so there's nothing more to tell.
func CreateTask(ctx context.Context, projectUUID uuid.UUID, userInfo *model.UserInfo, projectDgraphInfo *dgraphStruct.DgraphProject, assigneeDgraphInfo *dgraphStruct.DgraphUser, taskInfo adapter.CreateOrUpdateTaskInput, mentionsUsers []*dgraphStruct.DgraphUser) (uuid.UUID, error) {
	id, _, err := CreateTaskAsked(ctx, projectUUID, userInfo, projectDgraphInfo, assigneeDgraphInfo, taskInfo, mentionsUsers)
	return id, err
}

// CreateTaskAsked makes a task. Its first status meets the project's status
// rules as a move into it from the default status would (firstStatus): who
// may and what it must have refuse in words, and nothing is made; a status
// that wants approval makes it in the default and asks for the move at once,
// and held says both.
func CreateTaskAsked(ctx context.Context, projectUUID uuid.UUID, userInfo *model.UserInfo, projectDgraphInfo *dgraphStruct.DgraphProject, assigneeDgraphInfo *dgraphStruct.DgraphUser, taskInfo adapter.CreateOrUpdateTaskInput, mentionsUsers []*dgraphStruct.DgraphUser) (taskUUIDRes uuid.UUID, held *Held, err error) {
	// Given only to someone who can be given work and who sees it (one of the
	// project's people: UnseeingNew), whichever path makes it (the app, a
	// token, an agent), before anything is written.
	if assigneeDgraphInfo != nil {
		if err = principalBusiness.Unassignable(assigneeDgraphInfo, principalBusiness.Assigned); err != nil {
			return
		}
		if err = UnseeingNew(ctx, projectUUID.String(), "", assigneeDgraphInfo); err != nil {
			return
		}
	}
	due, start, err := newTaskDates(taskInfo)
	if err != nil {
		return
	}

	taskInfo.Label = helpers.NormaliseTags(taskInfo.Label)
	// A built-in status or one of the project's own; none given is Todo.
	status, err := taskStatusBusiness.Resolve(ctx, projectUUID.String(), taskInfo.Status)
	if err != nil {
		return
	}
	// Only files the maker uploaded to the project (OwnFiles).
	if taskInfo.Attachments, err = businessAttachment.OwnFiles(ctx, userInfo.UserPostgresInfo.Id.String(), postgressStruct.ATTACHMENT_SRC_PROJECT, projectUUID.String(), taskInfo.Attachments); err != nil {
		return
	}

	taskUUID := uuid.New()
	def, _ := taskStatusBusiness.Resolve(ctx, projectUUID.String(), "")
	// The task as it would be made, for the rules to read, in the project as
	// read for its maker (their standing there: workAccess.OfTask).
	draft := &dgraphStruct.DgraphTask{
		Uuid: taskUUID.String(), Name: taskInfo.TaskName, Status: def.Category,
		Project:  readFor(projectDgraphInfo, projectUUID),
		Assignee: assigneeDgraphInfo, DueDate: due, Label: &taskInfo.Label, Description: &taskInfo.TaskDescription,
	}
	asked := status
	switch err = firstStatus(ctx, draft, def, status, &userInfo.UserDgraphInfo); {
	case errors.Is(err, ErrWantsApproval):
		status, taskInfo.Status, err = def, def.Value(), nil
	case err != nil:
		return
	}
	zeroUnixTime := time.Time{}
	currentTime := time.Now()
	activityUUID := uuid.New()

	number, err := domain.CreateTask(ctx, taskUUID, projectUUID, userInfo.UserPostgresInfo.Id, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/createTask failed to create new task in postgres err: %+v", err)
		return
	}
	settleKey(ctx, projectUUID, number)
	// Made from a restricted task (a repeat's next copy: RestrictedLike), it
	// is kept to the same people before anyone is told of it (WA2).
	if err = workAccess.SettleRestriction(ctx, taskUUID, uuid.Nil, userInfo.UserPostgresInfo.Id, currentTime); err != nil {
		helpers.LogErrorWithContext(ctx, "business/createTask couldn't keep the task to the people of the task it comes from err: %+v", err)
		return
	}

	// New nodes from the upload's own fields: never a node the request names.
	taskInfo.Attachments = dgraphStruct.NewAttachments(taskInfo.Attachments, userInfo.UserDgraphInfo.Uid, currentTime)

	dgraphTask := dgraphStruct.DgraphTask{
		Uid:  "uid(task)",
		Uuid: taskUUID.String(),
		Project: &dgraphStruct.DgraphProject{
			Uid: projectDgraphInfo.Uid,
			Tasks: []*dgraphStruct.DgraphTask{{
				Uid: "uid(task)",
			}},
		},
		Team: &dgraphStruct.DgraphTeam{
			Uid: projectDgraphInfo.Team.Uid,
		},
		Mentions: &dgraphStruct.DgraphMentions{
			CreatedAt: &currentTime,
			Mentions:  mentionsUsers,
			TaskUuid:  taskUUID.String(),
			Task: &dgraphStruct.DgraphTask{
				Uid: "uid(task)",
			},
			DType: []string{"Mention"},
		},
		StartDate:   &zeroUnixTime,
		DueDate:     &zeroUnixTime,
		Name:        taskInfo.TaskName,
		Attachments: taskInfo.Attachments,
		Description: &taskInfo.TaskDescription,
		Status:      status.Category,
		StatusSince: &currentTime,
		Priority:    taskInfo.Priority,
		Label:       &taskInfo.Label,
		CreatedBy: &dgraphStruct.DgraphUser{
			Uid: userInfo.UserDgraphInfo.Uid,
		},
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			DType: []string{"activity"},
			Uuid:  activityUUID.String(),
			Type:  dgraphStruct.ACTIVITY_TYPE_CREATE_TASK,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.UserDgraphInfo.Uid,
			},
			LogTime: &currentTime,
		}},
		CreatedAt: &currentTime,
		UpdatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}
	if status.CustomID != "" {
		dgraphTask.CustomStatus, dgraphTask.CustomStatusName = &status.CustomID, &status.CustomName
	}

	putNewDates(&dgraphTask, due, start)

	emptyString := ""
	opensearchTask := &openSearchStruct.OpenSearchTask{
		Uuid:                  dgraphTask.Uuid,
		TaskName:              dgraphTask.Name,
		TaskDescription:       dgraphTask.Description,
		TaskAssigneeUuid:      &emptyString,
		TaskCreatedAt:         currentTime.Unix(),
		TaskDeletedAt:         nil,
		TaskProjectUuid:       projectDgraphInfo.Uuid,
		TaskProjectName:       projectDgraphInfo.Name,
		TaskStatus:            dgraphTask.Status,
		TaskPriority:          dgraphTask.Priority,
		TaskLabel:             dgraphTask.Label,
		TaskCreatedByUserUuid: userInfo.UserDgraphInfo.Uuid,
	}

	if assigneeDgraphInfo != nil {
		dgraphTask.Assignee = &dgraphStruct.DgraphUser{
			Uid: assigneeDgraphInfo.Uid,
			Tasks: []*dgraphStruct.DgraphTask{{
				Uid: "uid(task)",
			}},
		}
		opensearchTask.TaskAssigneeUuid = &assigneeDgraphInfo.Uuid
		opensearchTask.TaskAssigneeFullName = assigneeDgraphInfo.DisplayName()
	}

	taskUID, err := domain.CreateOrUpdateDgraphTask(ctx, &dgraphTask)

	if helpers.DgraphWriteFailed(taskUID, err) {
		helpers.LogErrorWithContext(ctx, "business/createTask failed to create new task in dgraph err: %+v", err)
		return
	}
	// A doc, task or project chip in the description shows on what it links (DG15a).
	refsBusiness.Saved(ctx, refsBusiness.Task, taskUUID.String(), taskInfo.TaskDescription, true)

	helpers.GoSafeNamed("domain.CreateTaskWithAttachmentsInOpensearch", func() {
		domain.CreateTaskWithAttachmentsInOpensearch(opensearchTask, taskInfo.Attachments, &userInfo.UserDgraphInfo)
	})

	// embed for AI Second Brain (async)
	assigneeUUIDStr := ""
	if assigneeDgraphInfo != nil {
		assigneeUUIDStr = assigneeDgraphInfo.Uuid
	}
	desc := ""
	if taskInfo.TaskDescription != "" {
		desc = taskInfo.TaskDescription
	}
	ai.EmbedTaskContent(taskInfo.TaskName, desc, taskUUID.String(), projectDgraphInfo.Uuid, projectDgraphInfo.Team.Uuid, assigneeUUIDStr, userInfo.UserDgraphInfo.Uuid, userInfo.UserDgraphInfo.DisplayName())

	if !helpers.Quiet(ctx) { // a move of data tells nobody (QuietMove)
		go sendNewTaskNotification(taskInfo.TaskDescription, projectDgraphInfo.Uuid, taskInfo.TaskName, mentionsUsers, taskUUID.String(), userInfo.UserDgraphInfo, assigneeDgraphInfo)
	}

	if assigneeDgraphInfo != nil {
		go integrationBusiness.SyncTaskToGoogleCalendar(context.Background(), taskUUID.String(), assigneeDgraphInfo.Uuid)
	}

	// If GitHub issue/PR URL provided at creation, persist it in both PG and Dgraph
	if taskInfo.GitHubIssueURL != nil && *taskInfo.GitHubIssueURL != "" {
		if taskInfo.GitHubIssueNum != nil {
			domain.SetGitHubIssueFieldsOnTask(ctx, taskUUID, *taskInfo.GitHubIssueNum, *taskInfo.GitHubIssueURL)
		}
		dgTask := &dgraphStruct.DgraphTask{
			Uid:               "uid(task)",
			Uuid:              taskUUID.String(),
			GitHubIssueNumber: taskInfo.GitHubIssueNum,
			GitHubIssueURL:    taskInfo.GitHubIssueURL,
		}
		domain.CreateOrUpdateDgraphTask(ctx, dgTask)
	}
	if taskInfo.GitHubPRURL != nil && *taskInfo.GitHubPRURL != "" {
		if taskInfo.GitHubPRNum != nil {
			domain.SetGitHubPRFieldsOnTask(ctx, taskUUID, *taskInfo.GitHubPRNum, *taskInfo.GitHubPRURL, "")
		}
		dgTask := &dgraphStruct.DgraphTask{
			Uid:            "uid(task)",
			Uuid:           taskUUID.String(),
			GitHubPRNumber: taskInfo.GitHubPRNum,
			GitHubPRURL:    taskInfo.GitHubPRURL,
		}
		domain.CreateOrUpdateDgraphTask(ctx, dgTask)
	}

	// Its entry is its task.created too, through the Outbox (taskWebhooks.go).
	made := dgraphTask
	made.Assignee = assigneeDgraphInfo
	logChange(ctx, &userInfo.UserDgraphInfo, workFeed.TaskChange{Kind: workFeed.KindCreated, Project: projectUUID.String(),
		Task: &made, Fields: workFeed.TaskMade})

	// If the task was created already assigned to an AI teammate, hand it off
	// immediately (same durable path as a later re-assignment).
	if assigneeDgraphInfo != nil && assigneeDgraphInfo.Uuid != "" {
		go webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "task.assigned", map[string]interface{}{
			"task_id":          taskUUID.String(),
			"project_id":       projectUUID.String(),
			"name":             taskInfo.TaskName,
			"description":      taskInfo.TaskDescription,
			"assignee_id":      assigneeDgraphInfo.Uuid,
			"assigned_by_name": userInfo.UserDgraphInfo.DisplayName(),
			"assigned_by":      userInfo.UserDgraphInfo.Uuid,
		})
	}

	if asked != status {
		held = askFirst(ctx, draft, asked, &userInfo.UserDgraphInfo)
	}
	taskUUIDRes = taskUUID
	return
}

func sendNewTaskNotification(body string, projectId string, taskName string, mentionsDgraphUsersList []*dgraphStruct.DgraphUser, taskUUID string, userDgraph dgraphStruct.DgraphUser, assigneeDrgraph *dgraphStruct.DgraphUser) {

	mentionsUUIDList := []string{}
	mentionsMap := make(map[string]bool)

	ctx := context.Background()

	for _, mention := range mentionsDgraphUsersList {
		if mention == nil {
			continue
		}
		mentionsUUIDList = append(mentionsUUIDList, mention.Uuid)
		mentionsMap[mention.Uuid] = true
	}

	// 1. Who hears of it by their setting for the project, of those who may
	// read it now (newTaskHearers): whom it is given to hears it as one it
	// names, so a project they muted tells them nothing of it either.
	named := mentionsUUIDList
	if assigneeDrgraph != nil && assigneeDrgraph.Uuid != "" {
		named = append(slices.Clone(mentionsUUIDList), assigneeDrgraph.Uuid)
	}
	eligibleUserIDs := newTaskHearers(ctx, projectId, taskUUID, userDgraph.Uuid, named)

	// 2. Whom it mentions who hear of it: told in the inbox, by push and by
	// email, once (task.mentioned). The graph's feed lists no mention in a
	// task, so the live item alone left nothing after a reload (NOTIF-H3).
	eligibleMentionsUserIDs := []string{}
	for _, uid := range eligibleUserIDs {
		if mentionsMap[uid] {
			eligibleMentionsUserIDs = append(eligibleMentionsUserIDs, uid)
		}
	}
	task := &dgraphStruct.DgraphTask{Uuid: taskUUID, Name: taskName, Project: &dgraphStruct.DgraphProject{Uuid: projectId}}
	told := map[string]bool{}
	for _, id := range notificationBusiness.TellMentionsAdded(ctx, taskMentionNotice(&userDgraph, task, "", body), notificationBusiness.MentionSave{
		Kind: "task", ID: taskUUID, After: mentionsUUIDList,
		Hear: func(context.Context, []string) ([]string, error) { return eligibleMentionsUserIDs, nil },
	}) {
		told[id] = true
	}
	// Being mentioned in a task's description follows it (linear-33):
	// whoever it names who may read it, told of it or not.
	followBusiness.FollowMentioned(ctx, taskUUID, notificationBusiness.MentionsAdded(nil, mentionsUUIDList, userDgraph.Uuid))

	// 3. The push, and the desktop app's notice, to those of them the push
	// gate lets through (business/Notification Deliver), whoever it was given
	// to among them unless that is the person who made it (newTaskHearers
	// never answers its maker).
	// Nobody told of their mention is pushed of it twice.
	eligibleUserIDs = slices.DeleteFunc(eligibleUserIDs, func(id string) bool { return told[id] })

	if len(eligibleUserIDs) > 0 {
		pushData := make(map[string]string)

		pushData[firebaseInit.FIREBASE_PUSH_DATA_TYPE] = firebaseInit.FIREBASE_PUSH_DATA_TYPE_TASK
		pushData[firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID] = taskUUID
		pushData[firebaseInit.FIREBASE_PUSH_DATA_TITLE] = taskName
		pushData[firebaseInit.FIREBASE_PUSH_DATA_BODY] = body
		pushData[firebaseInit.FIREBASE_PUSH_DATA_USERNAME] = userDgraph.DisplayName()
		pushData[firebaseInit.FIREBASE_PUSH_DATA_ICON] = userBusiness.GetSignedProfileURL(ctx, userDgraph.ProfileKey)

		notificationBusiness.Deliver(ctx, eligibleUserIDs, pushData, "task:"+taskUUID)
	}

	// Email fan-out for task creation:
	//   1. Assignee gets a "you have been assigned" email.
	//   2. Mentioned project members get a mention email.
	if assigneeDrgraph != nil {
		notificationBusiness.DispatchTaskAssignment(
			userDgraph.Uuid,
			userDgraph.DisplayName(),
			userBusiness.GetSignedProfileURL(ctx, userDgraph.ProfileKey),
			taskUUID,
			taskName,
			"",
			assigneeDrgraph.Uuid,
		)
	}
	// We do not currently have project name here — empty subtitle is fine.
}

// newTaskHearers is who of a project's people hears of a new task in it by
// their setting for the project (GetEligibleUsersForProjectActivity), never
// its maker, of those who may read it now (domain Readers). A setting outlives
// someone's place in the project: taking someone off a team takes them off its
// projects and leaves their settings, so a new task's name and description
// were pushed to people taken off its team. With no answer of either, nobody
// hears of it by setting.
func newTaskHearers(ctx context.Context, projectID, taskUUID, makerUUID string, mentioned []string) []string {
	hearers, err := taskHearers(ctx, projectID, taskUUID, makerUUID, mentioned, false)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/sendNewTaskNotification could not read who hears of task %s, telling nobody of it by setting: %+v", taskUUID, err)
		return nil
	}
	return hearers
}

// taskHearers is who of a project's people hears of something in its task by
// their setting for the project, never the actor, of those who may read the
// task now; with onlyMentioned, of the mentioned alone (a mention a save
// adds, tellTaskMentionsAdded).
func taskHearers(ctx context.Context, projectID, taskUUID, actorUUID string, mentioned []string, onlyMentioned bool) ([]string, error) {
	return hearersBy(ctx, newTaskReaders, projectID, taskUUID, actorUUID, mentioned, onlyMentioned)
}

// hearersBy is taskHearers with who may read the task decided by readers.
func hearersBy(ctx context.Context, readersOf func(context.Context, string, []string) (map[string]bool, error), projectID, taskUUID, actorUUID string, mentioned []string, onlyMentioned bool) ([]string, error) {
	eligible, err := newTaskEligible(ctx, projectID, actorUUID, mentioned, onlyMentioned)
	if err != nil || len(eligible) == 0 {
		return nil, err
	}
	readers, err := readersOf(ctx, taskUUID, eligible)
	if err != nil {
		return nil, err
	}
	hearers := make([]string, 0, len(eligible))
	for _, id := range eligible {
		if readers[id] {
			hearers = append(hearers, id)
		}
	}
	return hearers, nil
}

// Seams for tests: who hears of a new task by their setting, and who may read it.
var (
	newTaskEligible = userProjectNotificationBusiness.GetEligibleUsersForProjectActivity
	newTaskReaders  = domain.Readers
)

func UpdateTaskDesByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskDesc string, mentionUsers []*dgraphStruct.DgraphUser, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted: these writes set its deletion time to the
	// zero (live) value, so a late edit from an open tab, an agent or a sync
	// brought it back in the graph while Postgres still had it deleted.
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}
	// Guard: skip no-op updates (normalize empty HTML paragraphs to empty string)
	normalizeDesc := func(s string) string {
		s = strings.TrimSpace(s)
		if s == "<p></p>" || s == "<p><br></p>" {
			return ""
		}
		return s
	}
	oldDesc := ""
	if dgraphTaskInfo.Description != nil {
		oldDesc = normalizeDesc(*dgraphTaskInfo.Description)
	}
	newDesc := normalizeDesc(taskDesc)
	if oldDesc == newDesc {
		return nil
	}

	currentTime := time.Now()
	zeroUnixTime := time.Time{}
	activityUUID := uuid.New()

	// Who the description named before this save: only whom it adds is told.
	mentions, tellMentions := notificationBusiness.SaveOfMentions(ctx, "task", taskUUID.String(), mentionUsers)

	err = domain.UpdateTaskByTaskUUID(ctx, taskUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskDesByTaskUUID failed to update task in postgres err: %+v", err)
		return
	}

	plainText := helpers.HTMLToPlainText(taskDesc)
	oldPlainText := ""
	if dgraphTaskInfo.Description != nil {
		oldPlainText = helpers.HTMLToPlainText(*dgraphTaskInfo.Description)

	}

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:         "uid(task)",
		Uuid:        taskUUID.String(),
		Description: &taskDesc,
		UpdatedAt:   &currentTime,
		Mentions: &dgraphStruct.DgraphMentions{
			Uid:       "uid(me)",
			UpdatedAt: &currentTime,
			Mentions:  mentionUsers,
			TaskUuid:  taskUUID.String(),
		},
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid: activityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_DESC,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime:   &currentTime,
			PrevState: oldPlainText,
			NextState: plainText,
		}},
		DeletedAt: &zeroUnixTime,
	}
	_, err = domain.CreateOrUpdateDgraphTaskDescWithMentions(ctx, dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskDesByTaskUUID failed to update task desc in dgraph err: %+v", err)
		return
	}
	refsBusiness.Saved(ctx, refsBusiness.Task, taskUUID.String(), taskDesc, false)
	if tellMentions {
		tellTaskMentionsAdded(ctx, userInfo, dgraphTaskInfo, "", taskDesc, mentions)
	}

	taskOpenSearch := &openSearchStruct.OpenSearchTask{
		Uuid:            dgraphTask.Uuid,
		TaskUpdatedAt:   currentTime.Unix(),
		TaskDescription: &plainText,
	}

	helpers.GoSafeNamed("domain.UpdateTaskInOpenSearch", func() { domain.UpdateTaskInOpenSearch(taskOpenSearch) })

	assigneeUUID := ""
	if dgraphTaskInfo.Assignee != nil {
		assigneeUUID = dgraphTaskInfo.Assignee.Uuid
	}
	go integrationBusiness.SyncTaskToGoogleCalendar(context.Background(), taskUUID.String(), assigneeUUID)

	helpers.GoSafeNamed("syncBusiness.EnqueueGitHubSync", func() {
		syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "description", map[string]interface{}{"description": taskDesc})
	})

	return
}

func UpdateTaskNameByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskName string, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted: these writes set its deletion time to the
	// zero (live) value, so a late edit from an open tab, an agent or a sync
	// brought it back in the graph while Postgres still had it deleted.
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}

	currentTime := time.Now()
	zeroUnixTime := time.Time{}
	activityUUID := uuid.New()

	err = domain.UpdateTaskByTaskUUID(ctx, taskUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskNameByTaskUUID failed to update task in postgres err: %+v", err)
		return
	}

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:  "uid(task)",
		Uuid: taskUUID.String(),
		Name: taskName,
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid: activityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_NAME,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime:   &currentTime,
			PrevState: dgraphTaskInfo.Name,
			NextState: taskName,
		}},
		UpdatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}

	_, err = domain.CreateOrUpdateDgraphTask(ctx, dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskNameByTaskUUID failed to update task name in dgraph err: %+v", err)
		return
	}

	taskOpenSearch := &openSearchStruct.OpenSearchTask{
		Uuid:          dgraphTask.Uuid,
		TaskUpdatedAt: currentTime.Unix(),
		TaskName:      taskName,
	}

	helpers.GoSafeNamed("domain.UpdateTaskInOpenSearch", func() { domain.UpdateTaskInOpenSearch(taskOpenSearch) })

	// Chips and task lists in docs read the new name (taskDocSync.go).
	helpers.GoSafeNamed("taskRenamed", func() { taskRenamed(context.WithoutCancel(ctx), taskUUID, dgraphTaskInfo.Project) })

	assigneeUUID := ""
	if dgraphTaskInfo.Assignee != nil {
		assigneeUUID = dgraphTaskInfo.Assignee.Uuid
	}
	go integrationBusiness.SyncTaskToGoogleCalendar(context.Background(), taskUUID.String(), assigneeUUID)

	helpers.GoSafeNamed("syncBusiness.EnqueueGitHubSync", func() {
		syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "name", map[string]interface{}{"name": taskName})
	})
	dispatchTaskChanged(ctx, dgraphTaskInfo, FieldName, dgraphTaskInfo.Name, taskName, userInfo)
	if dgraphTaskInfo.Name != taskName {
		logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindUpdated, Project: projectOf(dgraphTaskInfo),
			Task: &dgraphStruct.DgraphTask{Uuid: taskUUID.String(), Name: taskName}, Fields: []string{"task_name"}})
	}

	return
}

// UpdateTaskAssigneeByTaskUUID gives the task to newAssigneeDgraphInfo (nil
// takes its assignee off), as userInfo. An issue given on GitHub is its
// sender's act: one with no account here is provisioned as an external person
// and named by their login. userInfo is nil only when no one can be named
// (that provisioning failed): whom it's given to is told by no name
// ("Someone") and the change is no one's.
func UpdateTaskAssigneeByTaskUUID(ctx context.Context, taskUUID uuid.UUID, newAssigneeDgraphInfo *dgraphStruct.DgraphUser, dgraphOldUserUID string, dgraphTaskUID string, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted: these writes set its deletion time to the
	// zero (live) value, so a late edit from an open tab, an agent or a sync
	// brought it back in the graph while Postgres still had it deleted.
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}
	// Handed only to someone who can be given work and who may read it
	// already (Unseeing), from every path that assigns: the app, an agent, a
	// rule; GitHub's sync and an import's re-check as data moves.
	if newAssigneeDgraphInfo != nil {
		if err = principalBusiness.Unassignable(newAssigneeDgraphInfo, principalBusiness.Assigned); err != nil {
			return err
		}
		if err = Unseeing(ctx, taskUUID.String(), dgraphTaskInfo, newAssigneeDgraphInfo); err != nil {
			return err
		}
	}

	dgraphTask, taskOpenSearch := assigneeWrite(taskUUID.String(), dgraphTaskInfo.Assignee, newAssigneeDgraphInfo, userInfo, time.Now(), time.Time{})
	_, err = domain.UpdateDgraphTaskAssignee(ctx, dgraphTask, dgraphOldUserUID, dgraphTaskUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskAssigneeByTaskUUID failed to update task in dgraph err: %+v", err)
		return
	}

	helpers.GoSafeNamed("domain.UpdateTaskInOpenSearch", func() { domain.UpdateTaskInOpenSearch(taskOpenSearch) })

	if userUUIDOf(dgraphTaskInfo.Assignee) != userUUIDOf(newAssigneeDgraphInfo) {
		aiAssignee(ctx, taskUUID.String(), userUUIDOf(newAssigneeDgraphInfo))
		logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindUpdated, Project: projectOf(dgraphTaskInfo),
			Task: &dgraphStruct.DgraphTask{Uuid: taskUUID.String(), Assignee: newAssigneeDgraphInfo}, Fields: []string{"task_assignee"}})
	}
	// The Google copies follow the hand-over in one ordered call: out of the
	// previous assignee's calendar first, then into the new assignee's.
	if from, to := userUUIDOf(dgraphTaskInfo.Assignee), userUUIDOf(newAssigneeDgraphInfo); from != "" || to != "" {
		task := taskUUID.String()
		integrationBusiness.MoveTaskGoogleCopy(pgexec.Detached(ctx), task, from, to) // its place in the task's line is taken here, in request order
	}

	assigneeUUID := ""
	if newAssigneeDgraphInfo != nil {
		assigneeUUID = newAssigneeDgraphInfo.Uid
	}
	go syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "assignee", map[string]interface{}{"assignee_uuid": assigneeUUID})

	// Notify listeners that the task was assigned, so an AI teammate assigned
	// to work it can pick it up (durable agent-task queue). Only on a real
	// change to a new assignee. The assignee's USER uuid (not the dgraph uid)
	// is sent so the agent-principal resolver can match it. Loop-safe: an
	// agent's own writes are workflow-tagged and skipped by the event bus.
	if newAssigneeDgraphInfo != nil && newAssigneeDgraphInfo.Uuid != "" &&
		(dgraphTaskInfo.Assignee == nil || dgraphTaskInfo.Assignee.Uuid != newAssigneeDgraphInfo.Uuid) {
		go dispatchTaskAssignedEvent(context.WithoutCancel(ctx), taskUUID, dgraphTaskInfo, newAssigneeDgraphInfo.Uuid, userInfo)
	}

	// Email the new assignee, but only if it's an actual change (not a
	// re-assign to the same person, and not the actor assigning to themselves),
	// and never of a move of data (QuietMove).
	if !helpers.Quiet(ctx) && newAssigneeDgraphInfo != nil &&
		newAssigneeDgraphInfo.Uuid != "" &&
		newAssigneeDgraphInfo.Uuid != userUUIDOf(userInfo) &&
		(dgraphTaskInfo.Assignee == nil || dgraphTaskInfo.Assignee.Uuid != newAssigneeDgraphInfo.Uuid) {
		taskName := ""
		if dgraphTaskInfo.Name != "" {
			taskName = dgraphTaskInfo.Name
		}
		avatar := ""
		if userInfo != nil {
			avatar = userBusiness.GetSignedProfileURL(ctx, userInfo.ProfileKey)
		}
		notificationBusiness.DispatchTaskAssignment(
			userUUIDOf(userInfo),
			userInfo.DisplayName(),
			avatar,
			taskUUID.String(),
			taskName,
			"",
			newAssigneeDgraphInfo.Uuid,
		)
	}

	return
}

// dispatchTaskAssignedEvent emits the "task.assigned" event used to hand a task
// off to an AI teammate when the assignee is an agent principal. Best-effort;
// callers run it in a goroutine. The assignee's USER uuid is sent so the
// agent-principal resolver can match it.
func dispatchTaskAssignedEvent(ctx context.Context, taskUUID uuid.UUID, dgraphTaskInfo *dgraphStruct.DgraphTask, assigneeUUID string, actor *dgraphStruct.DgraphUser) {
	webhookBusiness.DispatchEvent(ctx, "task.assigned", AssignedEventData(taskUUID, dgraphTaskInfo, assigneeUUID, actor))
}

// AssignedEventData is the task.assigned event's payload: the one shape an
// AI teammate's hand-off reads, whether the event carries it or a rule hands
// the work over itself (business/Workflow agent.go).
func AssignedEventData(taskUUID uuid.UUID, dgraphTaskInfo *dgraphStruct.DgraphTask, assigneeUUID string, actor *dgraphStruct.DgraphUser) map[string]interface{} {
	payload := map[string]interface{}{
		"task_id":     taskUUID.String(),
		"assignee_id": assigneeUUID,
	}
	if dgraphTaskInfo != nil {
		payload["name"] = dgraphTaskInfo.Name
		if dgraphTaskInfo.Description != nil {
			payload["description"] = *dgraphTaskInfo.Description
		}
		if dgraphTaskInfo.Project != nil {
			payload["project_id"] = dgraphTaskInfo.Project.Uuid
		}
	}
	if actor != nil {
		payload["assigned_by_name"] = actor.DisplayName()
		// Who handed the work over: the person told when the agent needs them.
		payload["assigned_by"] = actor.Uuid
	}
	return payload
}

// TaskDates are the dates to set on a task. A nil date is left as it is; the
// zero time clears one.
type TaskDates struct {
	Start *time.Time
	Due   *time.Time
}

// ErrTaskDeleted is a change to a task someone has deleted: a timeline still
// showing it, say, as nothing tells an open timeline. Writing it would bring
// the task back in Dgraph alone, while Postgres and search still had it gone.
var ErrTaskDeleted = errors.New("task deleted")

// UpdateTaskDates sets a task's start and due dates in one write: a timeline
// that moves a task changes both, and two writes could leave one undone. Each
// date that changes gets its line in the task's history; one set to what it
// already was gets none. A task with an assignee is resynced to their calendar.
func UpdateTaskDates(ctx context.Context, taskUUID uuid.UUID, dates TaskDates, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) error {
	if dgraphTaskInfo.DeletedAt != nil && dgraphTaskInfo.DeletedAt.Year() > 1970 {
		return ErrTaskDeleted
	}
	now := time.Now()
	write := datesWrite("uid(task)", taskUUID, dates, dgraphTaskInfo, userInfo, now)
	if write == nil {
		return nil
	}
	if err := domain.UpdateTaskByTaskUUID(ctx, taskUUID, now); err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskDates postgres err: %+v", err)
		return err
	}
	if _, err := domain.CreateOrUpdateDgraphTask(ctx, write); err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskDates dgraph err: %+v", err)
		return err
	}
	afterDates(ctx, dgraphTaskInfo, dates, userInfo)
	return nil
}

// datesWrite is the graph write that gives a task (by uid, or "uid(task)"
// for an upsert) its new dates, with a history line for each that changed;
// nil when neither did. Pure.
func datesWrite(uid string, taskUUID uuid.UUID, dates TaskDates, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser, now time.Time) *dgraphStruct.DgraphTask {
	write := &dgraphStruct.DgraphTask{Uid: uid, Uuid: taskUUID.String(), UpdatedAt: &now}
	record := func(kind string, before, after *time.Time) {
		write.Activity = append(write.Activity, &dgraphStruct.DgraphTaskActivity{
			Uuid:      uuid.NewString(),
			Type:      kind,
			CreatedBy: &dgraphStruct.DgraphUser{Uid: userInfo.Uid},
			LogTime:   &now,
			PrevState: unixOf(before),
			NextState: unixOf(after),
		})
	}
	if dates.Start != nil && !sameTime(dgraphTaskInfo.StartDate, dates.Start) {
		write.StartDate = dates.Start
		record(dgraphStruct.ACTIVITY_TYPE_START_DATE, dgraphTaskInfo.StartDate, dates.Start)
	}
	if dates.Due != nil && !sameTime(dgraphTaskInfo.DueDate, dates.Due) {
		write.DueDate = dates.Due
		record(dgraphStruct.ACTIVITY_TYPE_END_DATE, dgraphTaskInfo.DueDate, dates.Due)
	}
	if len(write.Activity) == 0 {
		return nil
	}
	return write
}

// afterDates tells what follows a task's new dates (dgraphTaskInfo is the
// task as it was before them): its assignee's calendar, the rules watching
// its due date (task.changed), and everyone with its project open. Off the
// request.
func afterDates(ctx context.Context, dgraphTaskInfo *dgraphStruct.DgraphTask, dates TaskDates, userInfo *dgraphStruct.DgraphUser) {
	taskUUID := dgraphTaskInfo.Uuid
	if dgraphTaskInfo.Assignee != nil && dgraphTaskInfo.Assignee.Uuid != "" {
		go integrationBusiness.SyncTaskToGoogleCalendar(context.Background(), taskUUID, dgraphTaskInfo.Assignee.Uuid)
	}
	if dates.Due != nil && !sameTime(dgraphTaskInfo.DueDate, dates.Due) {
		dispatchTaskChanged(ctx, dgraphTaskInfo, FieldDue, dayOf(dgraphTaskInfo.DueDate), dayOf(dates.Due), userInfo)
	}
	// Everyone with the project open sees the new dates without a refresh.
	if dgraphTaskInfo.Project != nil && dgraphTaskInfo.Project.Uuid != "" {
		start, due := dgraphTaskInfo.StartDate, dgraphTaskInfo.DueDate
		if dates.Start != nil {
			start = dates.Start
		}
		if dates.Due != nil {
			due = dates.Due
		}
		var fields []string
		if dates.Start != nil {
			fields = append(fields, "task_start_date")
		}
		if dates.Due != nil {
			fields = append(fields, "task_due_date")
		}
		logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindUpdated, Project: dgraphTaskInfo.Project.Uuid,
			Task: &dgraphStruct.DgraphTask{Uuid: taskUUID, StartDate: start, DueDate: due}, Fields: fields})
		go mqttBusiness.PublishTaskDates(&mqttStruct.MqttTaskDates{
			TaskUuid: taskUUID, ProjectUuid: dgraphTaskInfo.Project.Uuid,
			StartDate: wireDate(start), DueDate: wireDate(due), By: userInfo.Uuid,
		})
	}
}

// wireDate is a date as the app reads one, "" when it is unset.
func wireDate(t *time.Time) string {
	if t == nil || t.Year() <= 1970 {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// unixOf is a date as a task's history writes it, in seconds; an unset one is
// the zero time's.
func unixOf(t *time.Time) string {
	if t == nil {
		return strconv.FormatInt(time.Time{}.Unix(), 10)
	}
	return strconv.FormatInt(t.Unix(), 10)
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// UpdateTaskDueDateByTaskUUID sets a task's due date; see UpdateTaskDates.
func UpdateTaskDueDateByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskDueDate *time.Time, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) error {
	return UpdateTaskDates(ctx, taskUUID, TaskDates{Due: taskDueDate}, dgraphTaskInfo, userInfo)
}

// UpdateTaskStartDateByTaskUUID sets a task's start date; see UpdateTaskDates.
func UpdateTaskStartDateByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskStartDate *time.Time, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) error {
	return UpdateTaskDates(ctx, taskUUID, TaskDates{Start: taskStartDate}, dgraphTaskInfo, userInfo)
}

// UpdateTaskStatusByTaskUUID moves a task to a status: a built-in key or label,
// or one of its project's custom statuses by id or name (see
// business/TaskStatus). Every change of a task's status goes through here, so
// the activity log, search, GitHub sync and webhooks see all of them. Asking
// for the status the task is already in does nothing.
func UpdateTaskStatusByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskStatus string, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted: these writes set its deletion time to the
	// zero (live) value, so a late edit from an open tab, an agent or a sync
	// brought it back in the graph while Postgres still had it deleted.
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}
	projectID := ""
	if dgraphTaskInfo.Project != nil {
		projectID = dgraphTaskInfo.Project.Uuid
	}
	next, err := taskStatusBusiness.Resolve(ctx, projectID, taskStatus)
	if err != nil {
		return err
	}
	return setStatus(ctx, taskUUID, next, dgraphTaskInfo, userInfo)
}

// setStatus is UpdateTaskStatusByTaskUUID once the status is resolved: a
// caller that resolved it already (MoveTask) doesn't resolve it again.
func setStatus(ctx context.Context, taskUUID uuid.UUID, next taskStatusBusiness.Resolved, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted (UpdateTaskStatusByTaskUUID).
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}
	projectID := ""
	if dgraphTaskInfo.Project != nil {
		projectID = dgraphTaskInfo.Project.Uuid
	}
	prev := taskStatusBusiness.Of(dgraphTaskInfo)
	if prev.Category == next.Category && prev.CustomID == next.CustomID {
		return nil
	}
	// The gate notes whether the task has an open request for WentOn to
	// close after the move (moveNote); only those two see the note.
	moveCtx := withMoveNote(ctx, taskUUID)
	if StatusGate != nil {
		if err := StatusGate(moveCtx, dgraphTaskInfo, prev, next, userInfo); err != nil {
			return err
		}
	}

	currentTime := time.Now()
	zeroUnixTime := time.Time{}

	// The write says, fresh, whether the task links GitHub and whether its
	// project runs cycles on a schedule, so a change of a task or project
	// with neither reads neither again (H4W).
	project := uuid.NullUUID{}
	if p, perr := uuid.Parse(projectID); perr == nil {
		project = uuid.NullUUID{UUID: p, Valid: true}
	}
	touch, err := domain.TouchForStatus(ctx, taskUUID, project, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskStatusByTaskUUID failed to update task in postgres err: %+v", err)
		return
	}
	if touch.Found && !touch.Scheduled && project.Valid {
		ctx = helpers.WithNoCycleSchedule(ctx, project.UUID)
	}

	// The activity names statuses as they read: a built-in key the app turns
	// into its label, or a custom status's name as it was at the time.
	activityState := func(r taskStatusBusiness.Resolved) string {
		if r.CustomName != "" {
			return r.CustomName
		}
		return r.Category
	}
	change := StatusChange(userInfo.Uid, currentTime, activityState(prev), activityState(next))
	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:         "uid(task)",
		Uuid:        taskUUID.String(),
		Status:      next.Category,
		StatusSince: &currentTime,
		Activity:    []*dgraphStruct.DgraphTaskActivity{change},
		UpdatedAt:   &currentTime,
		DeletedAt:   &zeroUnixTime,
	}
	var clear []string
	if next.CustomID != "" {
		dgraphTask.CustomStatus, dgraphTask.CustomStatusName = &next.CustomID, &next.CustomName
	} else if prev.CustomID != "" {
		clear = []string{"task_custom_status", "task_custom_status_name"}
	}

	err = domain.UpdateDgraphTaskClearing(ctx, dgraphTask, clear)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskStatusByTaskUUID failed to update task in dgraph err: %+v", err)
		return
	}
	dgraphTaskInfo.Status = next.Category
	dgraphTaskInfo.CustomStatus, dgraphTaskInfo.CustomStatusName = dgraphTask.CustomStatus, dgraphTask.CustomStatusName
	logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindUpdated, Project: projectID, Task: dgraphTask,
		Fields: []string{"task_status", "task_custom_status", "task_custom_status_name", "task_status_since"}})
	if WentOn != nil {
		WentOn(moveCtx, taskUUID, false)
	}

	taskOpenSearch := &openSearchStruct.OpenSearchTask{
		Uuid:          taskUUID.String(),
		TaskStatus:    next.Category,
		TaskUpdatedAt: currentTime.Unix(),
	}

	helpers.GoSafeNamed("domain.UpdateTaskInOpenSearch", func() { domain.UpdateTaskInOpenSearch(taskOpenSearch) })

	// GitHub knows open and closed, which the category decides. A task the
	// write found linking no issue or pull request has nothing to sync.
	if prev.Category != next.Category && touch.Linked {
		go syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "status", map[string]interface{}{"status": next.Category})
	}

	// Settings, Notifications offers email for this; nothing sent it.
	var people []string
	projectName := ""
	if dgraphTaskInfo.Assignee != nil {
		people = append(people, dgraphTaskInfo.Assignee.Uuid)
	}
	if dgraphTaskInfo.CreatedBy != nil {
		people = append(people, dgraphTaskInfo.CreatedBy.Uuid)
	}
	if dgraphTaskInfo.Project != nil {
		projectName = dgraphTaskInfo.Project.Name
	}
	if !helpers.Quiet(ctx) { // a move of data tells nobody (QuietMove)
		// The mover's picture is only for the notification: worked out there.
		profileKey := userInfo.ProfileKey
		notificationBusiness.DispatchTaskStatusChange(userInfo.Uuid, userInfo.DisplayName(),
			func(ctx context.Context) string { return userBusiness.GetSignedProfileURL(ctx, profileKey) },
			taskUUID.String(), dgraphTaskInfo.Name, projectName, prev.Display(), next.Display(),
			change.Uuid, people)
	}

	go webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "task.status_changed", map[string]interface{}{
		"task_id":         taskUUID.String(),
		"old_status":      prev.Category,
		"new_status":      next.Category,
		"old_status_name": prev.Display(),
		"new_status_name": next.Display(),
		"old_custom_id":   prev.CustomID,
		"new_custom_id":   next.CustomID,
		"project_id":      projectID,
		"updated_by":      userInfo.Uid,
		// What a workflow's message says: "{by} moved {task} to {status}".
		"task_name":       dgraphTaskInfo.Name,
		"project_name":    projectName,
		"updated_by_name": userInfo.DisplayName(),
		"updated_by_uuid": userInfo.Uuid,
	})

	// A repeating task makes its next occurrence when it is done.
	if next.Category == dgraphStruct.TASK_STATUS_DONE && prev.Category != dgraphStruct.TASK_STATUS_DONE {
		repeatIfRecurring(ctx, taskUUID, userInfo)
	}

	return
}

// noPriority is what setting priority p takes off a task: its priority, for
// none. The graph's predicate and search's field share the name.
func noPriority(p string) []string {
	if p == "" {
		return []string{"task_priority"}
	}
	return nil
}

func UpdateTaskPriorityByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskPriority string, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// A deleted task stays deleted: these writes set its deletion time to the
	// zero (live) value, so a late edit from an open tab, an agent or a sync
	// brought it back in the graph while Postgres still had it deleted.
	if dgraphTaskInfo != nil && helpers.IsSoftDeleted(dgraphTaskInfo.DeletedAt) {
		return ErrTaskDeleted
	}

	currentTime := time.Now()
	zeroUnixTime := time.Time{}
	activityUUID := uuid.New()

	err = domain.UpdateTaskByTaskUUID(ctx, taskUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskPriorityByTaskUUID failed to update task in postgres err: %+v", err)
		return
	}

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:      "uid(task)",
		Uuid:     taskUUID.String(),
		Priority: taskPriority,
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid: activityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_PRIORITY,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime:   &currentTime,
			PrevState: dgraphTaskInfo.Priority,
			NextState: taskPriority,
		}},
		UpdatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}

	// No priority takes the value off, in the graph and in search: "" written
	// over it would be left out of the write and keep the old one.
	clear := noPriority(taskPriority)
	err = domain.UpdateDgraphTaskClearing(ctx, dgraphTask, clear)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskPriorityByTaskUUID failed to update task in dgraph err: %+v", err)
		return
	}

	taskOpenSearch := &openSearchStruct.OpenSearchTask{
		Uuid:          taskUUID.String(),
		TaskPriority:  taskPriority,
		TaskUpdatedAt: currentTime.Unix(),
	}

	helpers.GoSafeNamed("domain.UpdateTasksInOpenSearch", func() {
		domain.UpdateTasksInOpenSearch([]*openSearchStruct.OpenSearchTask{taskOpenSearch}, clear...)
	})
	dispatchTaskChanged(ctx, dgraphTaskInfo, FieldPriority, dgraphTaskInfo.Priority, taskPriority, userInfo)
	// Made Urgent, its assignee is told at once (urgent.go).
	if becameUrgent(dgraphTaskInfo.Priority, taskPriority) {
		noteUrgent(ctx, urgentChange{task: dgraphTaskInfo, change: activityUUID.String(), by: userInfo})
	}
	if dgraphTaskInfo.Priority != taskPriority {
		logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindUpdated, Project: projectOf(dgraphTaskInfo),
			Task: &dgraphStruct.DgraphTask{Uuid: taskUUID.String(), Priority: taskPriority}, Fields: []string{"task_priority"}})
	}

	return
}

func UpdateTaskLabelByTaskUUID(ctx context.Context, taskUUID uuid.UUID, taskLabel string, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	// The label holds the task's tags; every writer (the app, GitHub, the API,
	// agents) stores them the same way.
	taskLabel = helpers.NormaliseTags(taskLabel)

	currentTime := time.Now()
	activityUUID := uuid.New()

	err = domain.UpdateTaskByTaskUUID(ctx, taskUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskLabelByTaskUUID failed to update task in postgres err: %+v", err)
		return
	}

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:   "uid(task)",
		Uuid:  taskUUID.String(),
		Label: &taskLabel,
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid: activityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_LABEL,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime:   &currentTime,
			NextState: taskLabel,
		}},
		UpdatedAt: &currentTime,
	}

	if dgraphTaskInfo.Label != nil {
		dgraphTask.Activity[0].PrevState = *dgraphTaskInfo.Label
	}

	_, err = domain.CreateOrUpdateDgraphTaskLabel(ctx, dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateTaskLabelByTaskUUID failed to update task in dgraph err: %+v", err)
		return
	}

	taskOpenSearch := &openSearchStruct.OpenSearchTask{
		Uuid:          taskUUID.String(),
		TaskUpdatedAt: currentTime.Unix(),
		TaskLabel:     &taskLabel,
	}

	helpers.GoSafeNamed("domain.UpdateTaskInOpenSearch", func() { domain.UpdateTaskInOpenSearch(taskOpenSearch) })

	oldLabel := ""
	if dgraphTaskInfo.Label != nil {
		oldLabel = *dgraphTaskInfo.Label
	}
	dispatchTaskChanged(ctx, dgraphTaskInfo, FieldTags, oldLabel, taskLabel, userInfo)
	if oldLabel != taskLabel {
		logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindUpdated, Project: projectOf(dgraphTaskInfo),
			Task: &dgraphStruct.DgraphTask{Uuid: taskUUID.String(), Label: &taskLabel}, Fields: []string{"task_label"}})
	}
	helpers.GoSafeNamed("syncBusiness.EnqueueGitHubSync", func() {
		syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "label", map[string]interface{}{
			"label":     taskLabel,
			"old_label": oldLabel,
		})
	})

	return
}

// taskSearchCascades runs each task's search marks one at a time in the
// order the task was deleted and restored. Each started on goroutines of
// their own, so a delete and an undo close together raced, and a restore
// whose clear finished before the delete's mark left a live task's comments,
// files and AI embeddings out of search.
var taskSearchCascades helpers.InOrder

// taskInSearch marks a task, and its comments, files and AI embeddings,
// archived at archivedAt in search or, archivedAt nil, live again. A seam for
// tests.
var taskInSearch = func(taskUUID string, archivedAt *int64, updatedAt int64, attachments []*dgraphStruct.DgraphAttachment) {
	domain.UpdateTaskWithAttachmentsInOpenSearch(&openSearchStruct.OpenSearchTask{Uuid: taskUUID, TaskDeletedAt: archivedAt, TaskUpdatedAt: updatedAt}, attachments)
	fields := []string{"comment_task_id", "attachment_task_id", "content_uuid", "task_uuid"}
	indices := []string{"comments", "attachments", "ai_embeddings"}
	if archivedAt != nil {
		_ = globalSearchDomain.SyncCascadingDeletionInOpenSearch(fields, taskUUID, *archivedAt, indices, "cascade")
		return
	}
	_ = globalSearchDomain.SyncCascadingUnarchiveInOpenSearch(fields, taskUUID, indices, "cascade")
}

func ArchiveTaskByTaskUUID(ctx context.Context, taskUUID uuid.UUID, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	currentTime := time.Now()
	activityUUID := uuid.New()

	err = domain.UpdateTaskDeletedTimeByUUID(ctx, taskUUID, &currentTime, &currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveTaskByTaskUUID failed to update delete time for task in postgres err: %+v", err)
		return
	}

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:  "uid(task)",
		Uuid: taskUUID.String(),
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid: activityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_DELETE_TASK,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime: &currentTime,
		}},
		DeletedAt: &currentTime,
	}

	if dgraphTaskInfo.ParentTask != nil {
		patentActivityUUID := uuid.New()

		dgraphTask.ParentTask = &dgraphStruct.DgraphTask{
			Uid: dgraphTaskInfo.ParentTask.Uid,
		}

		dgraphTask.ParentTask.Activity = []*dgraphStruct.DgraphTaskActivity{{
			Uuid: patentActivityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_DELETE_SUB_TASK,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime: &currentTime,
		}}
	}

	_, err = domain.CreateOrUpdateDgraphTask(ctx, dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ArchiveTaskByTaskUUID failed to update delete time for task in dgraph err: %+v", err)
		return
	}
	if WentOn != nil {
		WentOn(ctx, taskUUID, true)
	}

	taskID, archivedAt, attachments := taskUUID.String(), helpers.Int64Pointer(currentTime.Unix()), dgraphTaskInfo.Attachments
	taskSearchCascades.Go(taskID, "task.search-delete", func() { taskInSearch(taskID, archivedAt, currentTime.Unix(), attachments) })

	if dgraphTaskInfo.Assignee != nil && dgraphTaskInfo.Assignee.Uuid != "" {
		// Out of the assignee's calendar, whatever their task sync says (V-1119).
		integrationBusiness.ArchiveTaskGoogleCopy(pgexec.Detached(ctx), taskUUID.String()) // its place in the task's line is taken here, in request order
	}

	// Its entry is its task.deleted too, through the Outbox (taskWebhooks.go),
	// so it carries the name and status that event has always sent.
	logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindDeleted, Project: projectOf(dgraphTaskInfo),
		Task:   &dgraphStruct.DgraphTask{Uuid: taskUUID.String(), DeletedAt: &currentTime, Name: dgraphTaskInfo.Name, Status: dgraphTaskInfo.Status},
		Fields: workFeed.TaskGone})

	if dgraphTaskInfo.Status != "canceled" {
		go syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "status", map[string]interface{}{"status": "canceled"})
	}

	return
}

func UnArchiveTaskByTaskUUID(ctx context.Context, taskUUID uuid.UUID, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) (err error) {
	currentTime := time.Now()
	zeroUnixTime := time.Time{}
	activityUUID := uuid.New()

	err = domain.UpdateTaskDeletedTimeToNullByUUID(ctx, taskUUID, &currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UnArchiveTaskByTaskUUID failed to update delete time for task in postgres err: %+v", err)
		return
	}

	dgraphTask := &dgraphStruct.DgraphTask{
		Uid:  "uid(task)",
		Uuid: taskUUID.String(),
		Activity: []*dgraphStruct.DgraphTaskActivity{{
			Uuid: activityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_UNDELETE_TASK,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime: &currentTime,
		}},
		DeletedAt: &zeroUnixTime,
	}

	if dgraphTaskInfo.ParentTask != nil {
		patentActivityUUID := uuid.New()

		dgraphTask.ParentTask = &dgraphStruct.DgraphTask{
			Uid: dgraphTaskInfo.ParentTask.Uid,
		}

		dgraphTask.ParentTask.Activity = []*dgraphStruct.DgraphTaskActivity{{
			Uuid: patentActivityUUID.String(),
			Type: dgraphStruct.ACTIVITY_TYPE_UNDELETE_SUB_TASK,
			CreatedBy: &dgraphStruct.DgraphUser{
				Uid: userInfo.Uid,
			},
			LogTime: &currentTime,
		}}
	}

	_, err = domain.CreateOrUpdateDgraphTask(ctx, dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UnArchiveTaskByTaskUUID failed to update delete time for task in dgraph err: %+v", err)
		return
	}

	taskID, attachments := taskUUID.String(), dgraphTaskInfo.Attachments
	taskSearchCascades.Go(taskID, "task.search-restore", func() { taskInSearch(taskID, nil, currentTime.Unix(), attachments) })

	if dgraphTaskInfo.Assignee != nil && dgraphTaskInfo.Assignee.Uuid != "" {
		go integrationBusiness.SyncTaskToGoogleCalendar(context.Background(), taskUUID.String(), dgraphTaskInfo.Assignee.Uuid)
	}

	go syncBusiness.EnqueueGitHubSync(ctx, taskUUID, "status", map[string]interface{}{"status": dgraphTaskInfo.Status})

	// Its entry is its task.restored too, through the Outbox (taskWebhooks.go).
	restored := *dgraphTaskInfo
	restored.DeletedAt = nil
	logChange(ctx, userInfo, workFeed.TaskChange{Kind: workFeed.KindRestored, Project: projectOf(dgraphTaskInfo),
		Task: &restored, Fields: append([]string{"task_deleted_at"}, workFeed.TaskBasics...)})

	return
}

// ErrTaskNotVisible is returned when a task exists and the viewer may not see it.
//
// Shaped as "not found" rather than "forbidden" ON PURPOSE. This endpoint is
// addressed by task UUID, so a distinct "forbidden" would confirm that a given
// UUID names a real task, and a caller could walk the space learning which ids
// exist. A viewer with no claim to the task learns nothing either way. It is
// also helpers.ErrNotFound, which helpers.WriteReadFailure answers as a 404.
var ErrTaskNotVisible = helpers.NotFound("task not found")

// CanViewTask reports whether this viewer may read this task, by the task read
// rule (domain/Task TaskReader.MayRead), which Readers asks of many people at
// once for a task's notices and mentions.
//
// Project membership is the common way in, and project admin is not implied by
// it (an admin need not sit in project_members). The assignee is the other: a
// task can be assigned to somebody outside its project, and locking those people
// out of their own work is the failure mode that made the entity-link refusal so
// confusing to debug. The creator of a task in a project reads it only as one of
// its people (the task panel's own read never carried the creator, so it already
// answered someone taken off the project "not found"; search, the task's other
// routes and its emails let them in).
func CanViewTask(task *dgraphStruct.DgraphTask, userDgraphUID string) bool {
	if task == nil || userDgraphUID == "" {
		return false
	}
	p := task.Project
	return domain.TaskReader{
		Member:   p != nil && p.IsProjectMember > 0,
		Admin:    p != nil && p.IsProjectAdmin > 0,
		Assignee: task.Assignee != nil && task.Assignee.Uid == userDgraphUID,
		Creator:  task.CreatedBy != nil && task.CreatedBy.Uid == userDgraphUID,
	}.MayRead(p != nil)
}

// ErrNotAllowed is a task the person may read but not do that with: every
// Work Access refusal is one, and says why in its words.
var ErrNotAllowed = workAccess.ErrNotAllowed

// TaskFor reads a task for a person and checks they may do need with it, by
// Work Access's rule. A task they may not read is ErrTaskNotVisible whether or
// not it exists; one they may read but not do need with is a
// *workAccess.Refusal (ErrNotAllowed), in words; a read that failed is that
// failure, never "not found". The one check for a task named by id, whether a
// request names one task or many. Reading needs no more than the graph's
// answer; anything else reads the person's role in the task's project too.
// The read is who's whoever ctx carries (a job with no one signed in, an
// approval moving a task for its requester), unless ctx reads for no one in
// particular (taskread.AsNobody) or for the system.
func TaskFor(ctx context.Context, taskID uuid.UUID, who *model.UserInfo, need workAccess.Need) (*dgraphStruct.DgraphTask, workAccess.Standing, error) {
	return TaskForAll(ctx, taskID, who, need)
}

// TaskForAll is TaskFor for a request that asks several needs of one task (a
// batch of changes, each its own need): one read, and every need checked on
// it, in order; the first refused is the answer.
func TaskForAll(ctx context.Context, taskID uuid.UUID, who *model.UserInfo, needs ...workAccess.Need) (*dgraphStruct.DgraphTask, workAccess.Standing, error) {
	if who == nil {
		return nil, workAccess.Standing{}, ErrTaskNotVisible
	}
	uid := who.UserDgraphInfo.Uid
	ctx = taskread.ActingAs(ctx, *who)
	task, err := readable(GetDgraphBasicTaskInfo(ctx, taskID.String(), uid))(uid)
	if err != nil || workAccess.OnlyViews(needs...) {
		return task, workAccess.Standing{}, err
	}
	s, f, err := workAccess.OfTask(ctx, who.UserDgraphInfo.Uuid, uid, task)
	if err == nil {
		err = s.CheckTaskOnAll(ctx, f, task.Uuid, needs...)
	}
	if err != nil {
		return nil, s, err
	}
	return task, s, nil
}

// readable is TaskFor's answer to whether a task read for viewerUID (readErr
// is the read's error) is theirs to read. Pure.
func readable(task *dgraphStruct.DgraphTask, readErr error) func(viewerUID string) (*dgraphStruct.DgraphTask, error) {
	return func(viewerUID string) (*dgraphStruct.DgraphTask, error) {
		switch {
		case errors.Is(readErr, helpers.ErrNotFound):
			return nil, ErrTaskNotVisible
		case readErr != nil:
			return nil, readErr
		case task == nil || task.Uuid == "" || !CanViewTask(task, viewerUID):
			return nil, ErrTaskNotVisible
		}
		return task, nil
	}
}

// GetDgraphTaskInfo reads a task AND enforces who may see it.
//
// THE CHECK LIVES HERE, not in the handler, because the handler is not the only
// caller. Eight paths read tasks through this function: the HTTP endpoint, the
// MCP reach tool, agent delegation, the agent work entity, and four pieces of
// background work. The HTTP endpoint had its membership check commented out and
// the others never had one, so an agent or an MCP client could read any task in
// the workspace by uuid. Fixing only the handler would have left those open.
//
// Deliberately NOT pushed into the Dgraph query, which is the textbook answer.
// Doing that here means var blocks and reverse edges replicated across roughly
// twenty task queries in a language where a mistake either leaks everything or
// locks everyone out, and the four signals the decision needs are already in
// this response. The service layer is where the application has the full context
// to decide, and one place to decide it.
func GetDgraphTaskInfo(ctx context.Context, teamUUID string, userDgraphUID string) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	dgraphTask, err = domain.GetDgraphTaskInfoByUUID(ctx, teamUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTaskInfo failed to get task info from dgraph err: %+v", err)
		return
	}
	if dgraphTask == nil {
		return nil, nil
	}

	// Background work has no user whose membership could be checked, and says so
	// explicitly rather than passing a placeholder uid that looks like a person.
	if helpers.IsSystemRead(ctx) {
		return dgraphTask, nil
	}

	if !CanViewTask(dgraphTask, userDgraphUID) {
		return nil, ErrTaskNotVisible
	}
	// A dependency's other task in a project they may not see isn't there
	// for them (DG10).
	if err := workAccess.KeepSeenEnds(ctx, taskread.ReaderOf(ctx), userDgraphUID, dgraphTask); err != nil {
		return nil, err
	}
	// Nor is any task they may not see named, by its history or by a stub.
	if err := keepHistorySeen(ctx, userDgraphUID, dgraphTask); err != nil {
		return nil, err
	}
	// Its key and type, and its sub-tasks', parent's and dependencies'.
	taskKeys.Lay(ctx, dgraphTask)
	return dgraphTask, nil
}

func GetGitHubSyncStatus(ctx context.Context, taskUUID uuid.UUID) (status string, errMsg *string, attempts int, err error) {
	status, errMsg, attempts, err = domain.GetGitHubSyncStatus(ctx, taskUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetGitHubSyncStatus Failed err: %+v", err)
		return "", nil, 0, errors.New("failed to get sync status")
	}
	return
}

func SetGitHubSyncStatus(ctx context.Context, taskUUID uuid.UUID, status string, errMsg *string, attempts int) error {
	err := domain.SetGitHubSyncStatus(ctx, taskUUID, status, errMsg, attempts)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/SetGitHubSyncStatus Failed err: %+v", err)
		return errors.New("failed to set sync status")
	}
	return nil
}

// MergeGitHubMetaIntoTask fetches GitHub metadata from PostgreSQL and overlays it onto the Dgraph task.
func MergeGitHubMetaIntoTask(ctx context.Context, taskUUID uuid.UUID, task *dgraphStruct.DgraphTask) error {
	meta, err := domain.GetGitHubMetaForTask(ctx, taskUUID)
	if err != nil || meta == nil {
		return err
	}

	task.GitHubIssueNumber = meta.IssueNumber
	task.GitHubIssueURL = meta.IssueURL
	task.GitHubPRNumber = meta.PRNumber
	task.GitHubPRURL = meta.PRURL
	task.GitHubBranch = meta.Branch
	task.GitHubPRState = meta.PRState
	task.GitHubPRCheckStatus = meta.PRCheckStatus
	task.GitHubPRReviewState = meta.PRReviewState
	task.GitHubPRIsDraft = meta.PRIsDraft
	return nil
}

// MergeGitHubMetaIntoTasks batch-fetches GitHub metadata and overlays it onto multiple Dgraph tasks.
func MergeGitHubMetaIntoTasks(ctx context.Context, tasks []*dgraphStruct.DgraphTask) error {
	var err error
	pgexec.Together(ctx, GitHubMetaPlanned(ctx, tasks, &err))
	return err
}

// GitHubMetaPlanned is MergeGitHubMetaIntoTasks for a caller that pipelines
// its read with its own (pgexec.Together); *failed is the read's error.
func GitHubMetaPlanned(ctx context.Context, tasks []*dgraphStruct.DgraphTask, failed *error) pgexec.Planned {
	var taskUUIDs []uuid.UUID
	for _, t := range tasks {
		uid, err := uuid.Parse(t.Uuid)
		if err != nil {
			continue
		}
		taskUUIDs = append(taskUUIDs, uid)
	}
	if len(taskUUIDs) == 0 {
		return pgexec.Planned{}
	}
	read, metaOf := domain.GitHubMetaRead(taskUUIDs)
	return pgexec.Planned{Reads: []*pgexec.Read{read}, Then: func() {
		metaMap, err := metaOf()
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/GitHubMetaPlanned couldn't read %d tasks' GitHub facts err: %+v", len(taskUUIDs), err)
			*failed = err
			return
		}
		for _, t := range tasks {
			uid, _ := uuid.Parse(t.Uuid)
			meta, ok := metaMap[uid]
			if !ok {
				continue
			}
			t.GitHubIssueNumber = meta.IssueNumber
			t.GitHubIssueURL = meta.IssueURL
			t.GitHubPRNumber = meta.PRNumber
			t.GitHubPRURL = meta.PRURL
			t.GitHubBranch = meta.Branch
			t.GitHubPRState = meta.PRState
			t.GitHubPRCheckStatus = meta.PRCheckStatus
			t.GitHubPRReviewState = meta.PRReviewState
			t.GitHubPRIsDraft = meta.PRIsDraft
		}
	}}
}

func GetDgraphBasicTaskInfo(ctx context.Context, teamUUID string, userDgraphUID string) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	dgraphTask, err = domain.GetDgraphBasicTaskInfoByUUID(ctx, teamUUID, userDgraphUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphBasicTaskInfo failed to get task info from dgraph err: %+v", err)
		return
	}

	return
}

func GetDgraphBasicTaskInfoWithAttachmentsByUUID(ctx context.Context, teamUUID string, userDgraphUID string) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	dgraphTask, err = domain.GetDgraphBasicTaskInfoWithAttachmentsByUUID(ctx, teamUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphBasicTaskInfoWithAttachmentsByUUID failed to get task info from dgraph err: %+v", err)
		return
	}

	return
}

// GetDgraphTaskActivityList is a page of a task's history; see
// domain.GetDgraphTaskActivityList.
func GetDgraphTaskActivityList(ctx context.Context, taskUUID string, userDgraphUID string, beforeActivityUUID string, first int) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	dgraphTask, err = domain.GetDgraphTaskActivityList(ctx, taskUUID, userDgraphUID, beforeActivityUUID, first)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTaskActivityList failed to get task info from dgraph err: %+v", err)
		return
	}
	if err = keepHistorySeen(ctx, userDgraphUID, dgraphTask); err != nil {
		return nil, err
	}
	return
}

func GetDgraphTaskActivityInfo(ctx context.Context, teamUUID string, activityUUID string, userDgraphUID string) (dgraphTask *dgraphStruct.DgraphTask, err error) {
	dgraphTask, err = domain.GetDgraphTaskActivityInfo(ctx, teamUUID, activityUUID, userDgraphUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphTaskActivityInfo failed to get task info from dgraph err: %+v", err)
		return
	}
	if err = keepHistorySeen(ctx, userDgraphUID, dgraphTask); err != nil {
		return nil, err
	}
	return
}
