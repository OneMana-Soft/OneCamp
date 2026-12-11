package domain

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	docDomain "github.com/akashc777/OneCamp/domain/Doc"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Comment"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	OpenSearchBulkModels "github.com/akashc777/OneCamp/models/openSearch/Bulk"
	OpenSearchModels "github.com/akashc777/OneCamp/models/openSearch/Comment"
	models "github.com/akashc777/OneCamp/models/postgres/Comment"
	"github.com/google/uuid"
)

func CreateComment(ctx context.Context, commentUUID uuid.UUID, userUUID uuid.UUID, currentTime time.Time) (err error) {
	// updated_at too, so an imported reply (currentTime its original time)
	// isn't "edited" the moment it lands.
	query := `
		INSERT INTO comments (id, created_by, created_at, updated_at)
		VALUES ($1, $2, $3, $3)
	`
	err = models.CreateComment(query, commentUUID, userUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateComment Failed to create new comment err: %+v",
			err)
		return
	}
	return
}

// UpsertComment inserts a comment row, or updates updated_at if the id already
// exists. Used by surfaces (e.g. board comments) that re-sync the same comment
// id on edits, so the create/update path is idempotent and never errors on a
// duplicate primary key.
func UpsertComment(ctx context.Context, commentUUID uuid.UUID, userUUID uuid.UUID, currentTime time.Time) (err error) {
	query := `
		INSERT INTO comments (id, created_by, created_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (id) DO UPDATE SET updated_at = $3
	`
	err = models.CreateComment(query, commentUUID, userUUID, currentTime)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpsertComment Failed to upsert comment err: %+v",
			err)
		return
	}
	return
}

func UpdateCommentByUUID(ctx context.Context, commentUUID uuid.UUID, currentTime time.Time) (err error) {
	query := `
		UPDATE comments
        SET updated_at = $1
		WHERE id = $2
	`
	err = models.UpdateCommentByUUID(query, commentUUID, currentTime)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateCommentByUUID Failed to update comment err: %+v",
			err)
		return
	}
	return
}

func SoftDeletePostByUUIUD(ctx context.Context, commentUUID uuid.UUID, current time.Time) (err error) {
	query := `
		UPDATE comments
        SET deleted_at = $1
		WHERE id = $2
	`
	err = models.UpdateCommentByUUID(query, commentUUID, current)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/SoftDeletePostByUUIUD Failed to delete comment err: %+v",
			err)
		return
	}
	return
}

func HardDeleteCommentByUUID(ctx context.Context, commentUUID uuid.UUID) (err error) {
	query := `
		DELETE FROM comments
        WHERE id = $1
	`
	err = models.HardDeleteCommentByUUID(query, commentUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/HardDeleteCommentByUUID Failed to delete comment err: %+v",
			err)
		return
	}
	return
}

func CreateDgraphCommentInADoc(ctx context.Context, dgraphDoc *dgraphStruct.DgraphDoc, commentUUID string) (commentUid string, err error) {

	query := fmt.Sprintf(`query {
									  doc as var(func: eq(doc_uuid, "%+v"))
									  co as var(func: eq(comment_uuid, "%+v"))
								  }`, dgraphDoc.Uuid, commentUUID)

	commentUid, err = dgraphModels.CreateOrUpdateCommentInDoc(ctx, query, dgraphDoc)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateDgraphCommentInADoc Failed to create comment in doc err: %+v",
			err)
		return
	}
	return
}

func CreateDgraphCommentInAPost(ctx context.Context, dgraphPost *dgraphStruct.DgraphPost, commentUUID string) (commentUid string, err error) {

	query := fmt.Sprintf(`query {
									  po as var(func: eq(post_uuid, "%+v"))
									  co as var(func: eq(comment_uuid, "%+v"))
								  }`, dgraphPost.Uuid, commentUUID)

	commentUid, err = dgraphModels.CreateOrUpdateCommentInPost(ctx, query, dgraphPost)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateCommentInAPost Failed to create comment in post err: %+v",
			err)
		return
	}
	return
}

func CreateDgraphCommentInATask(ctx context.Context, dgraphTask *dgraphStruct.DgraphTask, commentUUID string) (commentUid string, err error) {

	query := fmt.Sprintf(`query {
									  ta as var(func: eq(task_uuid, "%+v"))
									  co as var(func: eq(comment_uuid, "%+v"))
								  }`, dgraphTask.Uuid, commentUUID)

	commentUid, err = dgraphModels.CreateOrUpdateCommentInTask(ctx, query, dgraphTask)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateDgraphCommentInATask Failed to create comment in post err: %+v dgraph: %+v",
			err, dgraphTask)
		return
	}
	return
}

func CreateOrUpdateCommentInChat(ctx context.Context, dgraphChat *dgraphStruct.DgraphChat, commentUUID string) (commentUid string, err error) {

	query := fmt.Sprintf(`query {
									  cha as var(func: eq(chat_uuid, "%+v"))
									  co as var(func: eq(comment_uuid, "%+v"))
								  }`, dgraphChat.Uuid, commentUUID)

	commentUid, err = dgraphModels.CreateOrUpdateCommentInChat(ctx, query, dgraphChat)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateOrUpdateCommentInChat Failed to create/update comment in chat err: %+v",
			err)
		return
	}
	return
}

// UpdateDgraphCommentAndResetMentions saves a reply's edit and puts its
// mentions back to the people it names now. Its mention node is found by
// mention_comment_uuid, as a post's is by mention_post_uuid: it was looked up
// by mention_comment_id, which no node has, so an edit kept the people it
// dropped and wrote a second node for the rest (F-23).
func UpdateDgraphCommentAndResetMentions(ctx context.Context, dgraphPost *dgraphStruct.DgraphComment, commentUUID string) (err error) {

	query := fmt.Sprintf(`query {
									  co as var(func: eq(comment_uuid, "%+v"))
									  me as var(func: eq(mention_comment_uuid, "%+v"))
								  }`, commentUUID, commentUUID)

	delStringJSON := `{
		"uid": "uid(me)",
		"mention_users": null
	}`
	err = dgraphModels.UpdateComment(ctx, query, dgraphPost, delStringJSON)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateComment Failed to update comment err: %+v",
			err)
		return
	}
	return
}

func GetDgraphPostCommentsInfoByUUID(ctx context.Context, postUUID string) (dgraphPost *dgraphStruct.DgraphPost, err error) {
	variables := make(map[string]string)
	variables["$id"] = postUUID

	query := `query PostInfo($id: string){
				postInfo(func: eq(post_uuid, $id)) {
					post_uuid
					post_comments @filter(not gt(comment_deleted_at, "1970-01-01T00:00:00Z")) {
						comment_uuid
						comment_by {
							user_uuid
						}
					}
				}
			}`

	dgraphPost, err = dgraphModels.GetDgraphPostCommentsInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphPostCommentsInfoByUUID Failed to get post from dgraph err: %+v",
			err,
		)
		return
	}

	return

}

func GetDgraphTaskCommentUUIDsInfo(ctx context.Context, taskUUID string) (dgraphTask *dgraphStruct.DgraphTask, err error) {

	variables := make(map[string]string)
	variables["$id"] = taskUUID
	query := `query TaskInfo($id: string){
				taskInfo(func: eq(task_uuid, $id)) {
					task_uuid
					task_comments @filter(not gt(comment_deleted_at, "1970-01-01T00:00:00Z")) {
						comment_uuid
						comment_by {
							user_uuid
						}
					}
					
				}
			}`

	dgraphTask, err = dgraphModels.GetDgraphTaskCommentInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphTaskCommentInfo Failed to get task in dgraph err: %+v",
			err,
		)
		return
	}

	return

}

func GetDgraphTaskCommentInfoByUUID(ctx context.Context, commentUUID string, userDraphUid string) (dgraphComment *dgraphStruct.DgraphComment, err error) {

	variables := make(map[string]string)
	variables["$id"] = commentUUID
	variables["$userId"] = userDraphUid
	query := `query CommentInfo($id: string, $userId: string){
				commentInfo(func: eq(comment_uuid, $id)) {
					uid
					comment_uuid
					comment_by {
						uid
						user_uuid
					}
					comment_task {
						task_uuid
						task_project {
							project_uuid
							project_name
							project_is_member: count(project_members @filter(uid($userId)))
							project_is_admin: count(project_admins @filter(uid($userId))) 
							project_deleted_at
						}
						task_deleted_at
					}
				}
			}`

	dgraphComment, err = dgraphModels.GetDgraphCommentInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphUserInfoByUUID Failed to get comment in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetDgraphDocCommentInfoByUUID(ctx context.Context, commentUUID string, userDraphUid string) (dgraphComment *dgraphStruct.DgraphComment, err error) {

	variables := make(map[string]string)
	variables["$id"] = commentUUID
	variables["$userId"] = docDomain.ViewerUID(userDraphUid)
	// The comment's doc with everything the access rule decides by, for the
	// person (domain/Doc docAccess.go).
	query := `query CommentInfo($id: string, $userId: string){` + docDomain.AccessPrelude("$userId") + `
				commentInfo(func: eq(comment_uuid, $id)) {
					uid
					comment_uuid
					comment_created_at
					comment_by {
						uid
						user_uuid
					}
					comment_doc {
						uid
						doc_uuid` + docDomain.DocAccessFacts + `
						doc_title
						doc_created_by {
							uid
							user_uuid
						}
					}
				}
			}`

	dgraphComment, err = dgraphModels.GetDgraphCommentInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphDocCommentInfoByUUID Failed to get comment in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

// forViewer is a comment read's query and variables for the person reading
// (userUID): with nobody (an import reads as nobody) its per-viewer counts
// (counts) go, with the $userId they need, since the graph refuses uid("").
// Pure.
func forViewer(query, commentUUID, userUID string, counts ...string) (string, map[string]string) {
	variables := map[string]string{"$id": commentUUID}
	if userUID != "" {
		variables["$userId"] = userUID
		return query, variables
	}
	for _, c := range counts {
		query = strings.Replace(query, c, "", 1)
	}
	return strings.Replace(query, ", $userId: string", "", 1), variables
}

func GetDgraphPostCommentInfoByUUID(ctx context.Context, commentUUID string, userDraphUid string) (dgraphComment *dgraphStruct.DgraphComment, err error) {
	query, variables := forViewer(`query CommentInfo($id: string, $userId: string){
				commentInfo(func: eq(comment_uuid, $id)) {
					uid
					comment_uuid
					comment_by {
						uid
						user_uuid
					}
					comment_post {
						post_uuid
						post_channel {
							uid
							ch_uuid
							ch_is_member: count(ch_members @filter(uid($userId)))
							ch_is_admin: count(ch_moderators @filter(uid($userId)))
							ch_deleted_at
						}
						post_by {
							id
							user_uuid
						}
					}
				}
			}`, commentUUID, userDraphUid,
		"ch_is_member: count(ch_members @filter(uid($userId)))",
		"ch_is_admin: count(ch_moderators @filter(uid($userId)))")

	dgraphComment, err = dgraphModels.GetDgraphCommentInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphUserInfoByUUID Failed to get comment in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

// GetDgraphCommentWithPlace reads a thread reply's HTML, its author, and the
// message it answers with that message's place, a channel's post or a DM's or
// group's message, and whether the viewer is in that place (and a channel's
// admin); and a channel reply's live copy in its channel, when it was also
// sent there ("Also send to #channel"), with the same facts of the copy's own.
// One read for a reply of either kind: the hide of a reply's link card
// (business/LinkPreview) decides from it who may change the reply and its
// copy.
func GetDgraphCommentWithPlace(ctx context.Context, commentUUID string, userDgraphUID string) (*dgraphStruct.DgraphComment, error) {
	query, variables := forViewer(`query CommentInfo($id: string, $userId: string){
				commentInfo(func: eq(comment_uuid, $id)) {
					uid
					comment_uuid
					comment_text
					comment_deleted_at
					comment_by {
						uid
						user_uuid
					}
					comment_post {
						post_uuid
						post_deleted_at
						post_channel {
							uid
							ch_uuid
							ch_deleted_at
							ch_is_member: count(ch_members @filter(uid($userId)))
							ch_is_admin: count(ch_moderators @filter(uid($userId)))
						}
					}
					comment_chat {
						chat_uuid
						chat_deleted_at
						chat_from {
							user_uuid
							user_deleted_at
						}
						chat_to {
							user_uuid
							user_deleted_at
						}
						chat_dm {
							dm_grouping_id
							dm_is_member: count(dm_participants @filter(uid($userId)))
						}
					}
					comment_copy: ~post_broadcast_of (first: 1) @filter(type(Post) AND `+dgraphquery.Live("post_deleted_at")+`) {
						post_uuid
						post_text
						post_kind
						post_deleted_at
						post_by {
							user_uuid
						}
						post_channel {
							ch_uuid
							ch_deleted_at
							ch_is_member: count(ch_members @filter(uid($userId)))
							ch_is_admin: count(ch_moderators @filter(uid($userId)))
						}
					}
				}
			}`, commentUUID, userDgraphUID,
		// The reply's place's counts, then its copy's.
		"ch_is_member: count(ch_members @filter(uid($userId)))",
		"ch_is_admin: count(ch_moderators @filter(uid($userId)))",
		"dm_is_member: count(dm_participants @filter(uid($userId)))",
		"ch_is_member: count(ch_members @filter(uid($userId)))",
		"ch_is_admin: count(ch_moderators @filter(uid($userId)))")
	comment, err := dgraphModels.GetDgraphCommentInfoByUUID(ctx, query, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetDgraphCommentWithPlace Failed to get the comment err: %+v", err)
	}
	return comment, err
}

func GetDgraphChatCommentInfoByUUID(ctx context.Context, commentUUID string, userDgraphUID string) (dgraphComment *dgraphStruct.DgraphComment, err error) {
	query, variables := forViewer(`query CommentInfo($id: string, $userId: string){
				commentInfo(func: eq(comment_uuid, $id)) {
					uid
					comment_uuid
					comment_deleted_at
					comment_by {
						uid
						 user_uuid
					}
					comment_chat_grouping_id
					comment_chat {
						 chat_uuid
						chat_deleted_at
						chat_from {
							uid
							 user_uuid
							user_profile_object_key
							user_deleted_at
						}
						chat_to {
							uid
							 user_uuid
							user_profile_object_key
							user_deleted_at
						}
						chat_dm {
							dm_grouping_id
							dm_is_member: count(dm_participants @filter(uid($userId)))
						}
					}
				}
			}`, commentUUID, userDgraphUID,
		"dm_is_member: count(dm_participants @filter(uid($userId)))")

	dgraphComment, err = dgraphModels.GetDgraphCommentInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphChatCommentInfoByUUID Failed to get comment in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func GetDgraphCommentInfoByUUID(ctx context.Context, commentUUID string) (dgraphComment *dgraphStruct.DgraphComment, err error) {
	return getDgraphCommentInfo(ctx, commentUUID, "")
}

// GetDgraphCommentInfoForUser is GetDgraphCommentInfoByUUID that also says
// whether userDgraphUID administers the project of the task the comment is on
// (Task.Project.IsProjectAdmin). Without it that flag was always 0, so a
// project's admins could not remove a comment on their own tasks, a client's
// included: only its author could.
func GetDgraphCommentInfoForUser(ctx context.Context, commentUUID, userDgraphUID string) (*dgraphStruct.DgraphComment, error) {
	return getDgraphCommentInfo(ctx, commentUUID, userDgraphUID)
}

func getDgraphCommentInfo(ctx context.Context, commentUUID, userDgraphUID string) (dgraphComment *dgraphStruct.DgraphComment, err error) {
	variables := make(map[string]string)
	variables["$id"] = commentUUID
	decl, isAdmin := "$id: string", ""
	if userDgraphUID != "" {
		variables["$userUid"] = userDgraphUID
		decl += ", $userUid: string"
		isAdmin = "project_is_admin: count(project_admins @filter(uid($userUid)))"
	}
	query := `query CommentInfo(` + decl + `){
				commentInfo(func: eq(comment_uuid, $id)) {
					uid
					comment_by {
						uid
						 user_uuid
					}
					comment_post {
						 post_uuid
						post_channel {
							uid
							 ch_uuid
							ch_deleted_at
						}
						post_by {
							id
							 user_uuid
						}
					}
					comment_chat {
						 chat_uuid
						chat_from {
							uid
							 user_uuid
							user_profile_object_key
							user_deleted_at
						}
						chat_to {
							uid
							 user_uuid
							user_profile_object_key
							user_deleted_at
						}
					}
					
					comment_task {
						 task_uuid
						task_name
						task_project {
							 project_uuid
							` + isAdmin + `
						}
					}
				}
			}`

	dgraphComment, err = dgraphModels.GetDgraphCommentInfoByUUID(ctx, query, variables)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetDgraphUserInfoByUUID Failed to get comment in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

func UpdateDgraphCommentInAPost(ctx context.Context, dgraphComment *dgraphStruct.DgraphComment) (err error) {

	query := fmt.Sprintf(`query {
									  co as var(func: eq(comment_uuid, "%+v"))
								  }`, dgraphComment.Uuid)

	err = dgraphModels.UpdateComment(ctx, query, dgraphComment, ``)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateDgraphCommentInAPost Failed to update comment in post err: %+v",
			err)
		return
	}
	return
}

func CreateCommentInOpenSearch(openSearchComment *openSearchStruct.OpenSearchComment) (err error) {
	ctx := context.Background()
	err = OpenSearchModels.CreateCommentInOpenSearch(ctx, openSearchComment)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateCommentInOpenSearch Failed to insert to openSearch err: %+v",
			err,
		)
		return
	}

	return
}

func UpdateCommentInOpenSearch(openSearchComment openSearchStruct.OpenSearchComment) {
	ctx := context.Background()
	err := OpenSearchModels.UpdateCommentInOpenSearch(ctx, &openSearchComment)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateCommentInOpenSearch Failed to update in openSearch err: %+v",
			err,
		)
		return
	}
}

func getCommentWithAttachmentBulkOperationStringForOpenSearch(ctx context.Context, openSearchComment *openSearchStruct.OpenSearchComment, openSearchAttachments []*openSearchStruct.OpenSearchAttachment) (bulkActionString string, err error) {

	postCreate := fmt.Sprintf("{ \"create\" : { \"_index\" : \"comments\", \"_id\" : \"%+v\" } }\n", openSearchComment.Uuid)
	postJsonData, err := json.Marshal(openSearchComment)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/getCommentWithAttachmentBulkOperationStringForOpenSearch Error mashiling comment struct to json err: %+v",
			err)
		return
	}

	postCreate += string(postJsonData) + "\n"

	bulkActionString += postCreate

	attachmentCreate := ""

	for _, attachment := range openSearchAttachments {
		tempAttachmentCreate := fmt.Sprintf("{ \"create\" : { \"_index\" : \"attachments\", \"_id\" : \"%+v\" } }\n", attachment.Uuid)
		attachmentJsonData, jsonErr := json.Marshal(attachment)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"models/getPostWithAttachmentString Error mashiling attachment struct to json err: %+v",
				jsonErr)
			err = jsonErr
			return
		}

		tempAttachmentCreate += string(attachmentJsonData) + "\n"
		attachmentCreate += tempAttachmentCreate
	}

	bulkActionString += attachmentCreate

	return
}

func CreateChatCommentWithAttachmentsInOpenSearch(openSearchComment *openSearchStruct.OpenSearchComment, dgraphAttachment []*dgraphStruct.DgraphAttachment) {
	ctx := context.Background()
	var openSearchAttachments []*openSearchStruct.OpenSearchAttachment

	for _, attachment := range dgraphAttachment {
		openSearchAttachments = append(openSearchAttachments, &openSearchStruct.OpenSearchAttachment{
			Uuid:                           attachment.Uuid,
			AttachmentFileName:             attachment.FileName,
			AttachmentByUserUuid:           openSearchComment.CommentByUserUuid,
			AttachmentByProfile:            openSearchComment.CommentByProfile,
			AttachmentByUserFullName:       openSearchComment.CommentByUserFullName,
			AttachmentObjKey:               attachment.ObjectKey,
			AttachmentChatGrpId:            openSearchComment.CommentChatGrpId,
			AttachmentChatParticipants:     openSearchComment.CommentChatParticipants,
			AttachmentChatFromUserUuid:     openSearchComment.CommentChatFromUserUuid,
			AttachmentChatFromUserFullName: openSearchComment.CommentChatFromUserFullName,
			AttachmentChatUuid:             openSearchComment.CommentChatUuid,
			AttachmentCreatedAt:            openSearchComment.CommentCreatedAt,
			AttachmentDeletedAt:            nil,
		})
	}

	bulkOperationString, err := getCommentWithAttachmentBulkOperationStringForOpenSearch(ctx, openSearchComment, openSearchAttachments)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateChatCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreatePostCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's with attachments err: %+v",
			err)
		return
	}
}

// TaskCommentInSearch is a task comment's search entry, for every path that
// writes one (a person's comment, an import's): its text as plain text, its
// task and its task's project. Search shows a task comment to the project's
// people through the project (domain/GlobalSearch, comment_project_id), and
// keeps a restricted task's comments from whoever may not read it through the
// task (models/taskread SearchWithout, comment_task_id), so an entry without
// them is found by no one. Pure.
func TaskCommentInSearch(task *dgraphStruct.DgraphTask, commentUUID string, by *dgraphStruct.DgraphUser, html string, at time.Time) *openSearchStruct.OpenSearchComment {
	entry := &openSearchStruct.OpenSearchComment{
		Uuid:                  commentUUID,
		CommentBody:           helpers.HTMLToPlainText(html),
		CommentTaskUuid:       task.Uuid,
		CommentByUserUuid:     by.Uuid,
		CommentByUserFullName: by.DisplayName(),
		CommentByProfile:      by.ProfileKey,
		CommentCreatedAt:      at.Unix(),
	}
	if task.Project != nil {
		entry.CommentProjectUuid, entry.CommentProjectName = task.Project.Uuid, task.Project.Name
	}
	return entry
}

func CreateTaskCommentWithAttachmentsInOpenSearch(openSearchComment *openSearchStruct.OpenSearchComment, dgraphAttachment []*dgraphStruct.DgraphAttachment) {
	ctx := context.Background()
	var openSearchAttachments []*openSearchStruct.OpenSearchAttachment

	for _, attachment := range dgraphAttachment {
		openSearchAttachments = append(openSearchAttachments, &openSearchStruct.OpenSearchAttachment{
			Uuid:                     attachment.Uuid,
			AttachmentFileName:       attachment.FileName,
			AttachmentByUserUuid:     openSearchComment.CommentByUserUuid,
			AttachmentByProfile:      openSearchComment.CommentByProfile,
			AttachmentByUserFullName: openSearchComment.CommentByUserFullName,
			AttachmentObjKey:         attachment.ObjectKey,
			AttachmentProjectUuid:    openSearchComment.CommentProjectUuid,
			AttachmentProjectName:    openSearchComment.CommentProjectName,
			AttachmentTaskUuid:       openSearchComment.CommentTaskUuid,
			AttachmentCreatedAt:      openSearchComment.CommentCreatedAt,
			AttachmentDeletedAt:      nil,
		})
	}

	bulkOperationString, err := getCommentWithAttachmentBulkOperationStringForOpenSearch(ctx, openSearchComment, openSearchAttachments)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateTaskCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateTaskCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's with attachments err: %+v",
			err)
		return
	}
}

func CreatePostCommentWithAttachmentsInOpenSearch(openSearchComment *openSearchStruct.OpenSearchComment, dgraphAttachment []*dgraphStruct.DgraphAttachment) {
	ctx := context.Background()
	var openSearchAttachments []*openSearchStruct.OpenSearchAttachment

	for _, attachment := range dgraphAttachment {
		openSearchAttachments = append(openSearchAttachments, &openSearchStruct.OpenSearchAttachment{
			Uuid:                     attachment.Uuid,
			AttachmentFileName:       attachment.FileName,
			AttachmentByUserUuid:     openSearchComment.CommentByUserUuid,
			AttachmentByProfile:      openSearchComment.CommentByProfile,
			AttachmentByUserFullName: openSearchComment.CommentByUserFullName,
			AttachmentObjKey:         attachment.ObjectKey,
			AttachmentChannelUuid:    openSearchComment.CommentChannelUuid,
			AttachmentChannelName:    openSearchComment.CommentChannelName,
			AttachmentPostUuid:       openSearchComment.CommentPostUuid,
			AttachmentCreatedAt:      openSearchComment.CommentCreatedAt,
			AttachmentDeletedAt:      nil,
		})
	}

	bulkOperationString, err := getCommentWithAttachmentBulkOperationStringForOpenSearch(ctx, openSearchComment, openSearchAttachments)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreatePostCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreatePostCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's with attachments err: %+v",
			err)
		return
	}
}

func CreateDocCommentWithAttachmentsInOpenSearch(openSearchComment *openSearchStruct.OpenSearchComment, dgraphAttachment []*dgraphStruct.DgraphAttachment) {
	ctx := context.Background()
	var openSearchAttachments []*openSearchStruct.OpenSearchAttachment

	for _, attachment := range dgraphAttachment {
		openSearchAttachments = append(openSearchAttachments, &openSearchStruct.OpenSearchAttachment{
			Uuid:                           attachment.Uuid,
			AttachmentFileName:             attachment.FileName,
			AttachmentByUserUuid:           openSearchComment.CommentByUserUuid,
			AttachmentByProfile:            openSearchComment.CommentByProfile,
			AttachmentByUserFullName:       openSearchComment.CommentByUserFullName,
			AttachmentObjKey:               attachment.ObjectKey,
			AttachmentDocUuid:              openSearchComment.CommentDocUuid,
			AttachmentDocTitle:             openSearchComment.CommentDocTitle,
			AttachmentDocPrivate:           openSearchComment.CommentDocPrivate,
			AttachmentDocReadingUsers:      openSearchComment.CommentDocReadingUsers,
			AttachmentDocEditingUsers:      openSearchComment.CommentDocEditingUsers,
			AttachmentDocCommentingUsers:   openSearchComment.CommentDocCommentingUsers,
			AttachmentDocCreatedByUserUuid: openSearchComment.CommentDocCreatedByUserUuid,
			AttachmentCreatedAt:            openSearchComment.CommentCreatedAt,
			AttachmentDeletedAt:            nil,
		})
	}

	bulkOperationString, err := getCommentWithAttachmentBulkOperationStringForOpenSearch(ctx, openSearchComment, openSearchAttachments)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateDocCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateDocCommentWithAttachmentsInOpenSearch Error getting bulk string for comment's with attachments err: %+v",
			err)
		return
	}
}

func getDeleteCommentWithAttachmentBulkOperationStringForOpenSearch(ctx context.Context, openSearchComment *openSearchStruct.OpenSearchComment, openSearchAttachment []*openSearchStruct.OpenSearchAttachment) (bulkActionString string, err error) {

	postUpdate := fmt.Sprintf("{ \"update\": { \"_index\": \"comments\", \"_id\": \"%+v\" } }\n", openSearchComment.Uuid)
	postUpdateDoc := &openSearchStruct.BulkUpdate{
		Doc: openSearchComment,
	}
	postJsonData, err := json.Marshal(postUpdateDoc)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/getDeleteCommentWithAttachmentBulkOperationStringForOpenSearch Error mashiling post struct to json err: %+v",
			err)
		return
	}

	postUpdate += string(postJsonData) + "\n"

	bulkActionString += postUpdate

	attachmentCreate := ""

	for _, attachment := range openSearchAttachment {
		tempAttachmentCreate := fmt.Sprintf("{ \"update\" : { \"_index\" : \"attachments\", \"_id\" : \"%+v\" } }\n", attachment.Uuid)
		attachmentUpdateDoc := &openSearchStruct.BulkUpdate{
			Doc: attachment,
		}
		attachmentJsonData, _ := json.Marshal(attachmentUpdateDoc)

		if err != nil {
			helpers.LogErrorWithContext(ctx,
				"models/getDeleteCommentWithAttachmentBulkOperationStringForOpenSearch Error mashiling attachment struct to json err: %+v",
				err)
			return
		}

		tempAttachmentCreate += string(attachmentJsonData) + "\n"
		attachmentCreate += tempAttachmentCreate
	}

	bulkActionString += attachmentCreate

	return
}

func DeleteCommentWithAttachmentsInOpenSearch(openSearchComment *openSearchStruct.OpenSearchComment, dgraphAttachment []*dgraphStruct.DgraphAttachment) {
	ctx := context.Background()
	var openSearchUpdateDocs []*openSearchStruct.OpenSearchAttachment

	for _, attachment := range dgraphAttachment {
		openSearchUpdateDocs = append(openSearchUpdateDocs, &openSearchStruct.OpenSearchAttachment{
			Uuid:                attachment.Uuid,
			AttachmentDeletedAt: openSearchComment.CommentDeletedAt,
		})
	}

	bulkOperationString, err := getDeleteCommentWithAttachmentBulkOperationStringForOpenSearch(ctx, openSearchComment, openSearchUpdateDocs)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/DeletePostWithAttachmentsInOpenSearch Error getting bulk string for post's attachments err: %+v",
			err)
		return
	}

	err = OpenSearchBulkModels.BulkCreateInOpenSearch(bulkOperationString)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/DeletePostWithAttachmentsInOpenSearch Error getting bulk string for post with attachments err: %+v",
			err)
		return
	}

}
