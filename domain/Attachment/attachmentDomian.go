package Domain

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Attachment"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	OpenSearchModels "github.com/akashc777/OneCamp/models/openSearch/Attachment"
	OpenSearchBulkModels "github.com/akashc777/OneCamp/models/openSearch/Bulk"
	"github.com/akashc777/OneCamp/models/pgexec"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	models "github.com/akashc777/OneCamp/models/postgres/Attachment"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

//CREATE TABLE IF NOT EXISTS attachment(
//"id" uuid PRIMARY KEY NOT NULL DEFAULT uuid_generate_v4(),
//"project_id" uuid REFERENCES teams(id),
//"obj_key" varchar NOT NULL,
//"created_by" uuid REFERENCES users(id),
//"created_at" TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
//"updated_at" TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
//"deleted_at" TIMESTAMP WITH TIME ZONE DEFAULT NOW()
//);

func CreateAttachment(ctx context.Context, attachmentUUID uuid.UUID, objKey string, createdByUUID uuid.UUID, srcKey string, srcValue string) (err error) {

	query := `
		INSERT INTO attachments (id, obj_key, src_key, src_value, created_by)
		VALUES ($1, $2, $3, $4, $5)
	`
	err = models.CreateAttachment(query, attachmentUUID, objKey, srcKey, srcValue, createdByUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateProject Failed to create new attachment err: %+v",
			err)
		return
	}
	return
}

// CreateAttachmentsOfPlace gives one place a row for each of these files, by
// the new row's id, each on its stored object and made by createdByUUID: one
// statement however many files there are (a board version's pictures when
// it is restored into a copy).
func CreateAttachmentsOfPlace(ctx context.Context, objKeys map[uuid.UUID]string, createdByUUID uuid.UUID, srcKey string, srcValue string) error {
	if len(objKeys) == 0 {
		return nil
	}
	ids := make([]string, 0, len(objKeys))
	keys := make([]string, 0, len(objKeys))
	for id, key := range objKeys {
		ids = append(ids, id.String())
		keys = append(keys, key)
	}
	query := `
		INSERT INTO attachments (id, obj_key, src_key, src_value, created_by)
		SELECT f.id, f.obj_key, $3, $4, $5
		FROM unnest($1::uuid[], $2::varchar[]) AS f(id, obj_key)
	`
	if err := models.CreateAttachmentsOfPlace(ctx, query, ids, keys, srcKey, srcValue, createdByUUID); err != nil {
		helpers.LogErrorWithContext(ctx, "domain/CreateAttachmentsOfPlace failed to create %d attachments err: %+v", len(ids), err)
		return err
	}
	return nil
}

func CreateAttachmentForChannelsAndChats(ctx context.Context, attachmentUUID uuid.UUID, objKey string, createdByUUID uuid.UUID, channelUUIDs []string, chatUUIDs []string) (err error) {
	if len(channelUUIDs) == 0 && len(chatUUIDs) == 0 {
		return nil // No attachments to create
	}

	query := `INSERT INTO attachments (id, obj_key, src_key, src_value, created_by) VALUES `
	var values []interface{}
	var placeholders []string
	paramIndex := 1

	for _, channelUUID := range channelUUIDs {
		placeholders = append(placeholders, fmt.Sprintf("($%d, $%d, $%d, $%d, $%d)", paramIndex, paramIndex+1, paramIndex+2, paramIndex+3, paramIndex+4))
		values = append(values, attachmentUUID, objKey, postgressStruct.ATTACHMENT_SRC_CHANNEL, channelUUID, createdByUUID)
		paramIndex += 5
	}

	for _, chatUUID := range chatUUIDs {
		placeholders = append(placeholders, fmt.Sprintf("($%d, $%d, $%d, $%d, $%d)", paramIndex, paramIndex+1, paramIndex+2, paramIndex+3, paramIndex+4))
		values = append(values, attachmentUUID, objKey, helpers.ConversationFileKind(chatUUID), chatUUID, createdByUUID)
		paramIndex += 5
	}

	query += strings.Join(placeholders, ", ")

	err = models.CreateAttachmentForChannelsAndChats(query, values...)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/CreateAttachmentForChannelsAndChats Failed to create new attachment err: %+v",
			err)
		return err
	}

	return nil
}

func UpdateAttachmentInOpenSearch(openSearchAttachment *openSearchStruct.OpenSearchAttachment) {
	ctx := context.Background()
	err := OpenSearchModels.UpdateAttachmentInOpenSearch(ctx, openSearchAttachment)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpdateAttachmentInOpenSearch Failed to update attachment in open search err: %+v",
			err)
		return
	}
	return
}

//func CheckIfProjectExistByProjectNameAndTeamID(projectName string, teamUUID uuid.UUID) (exist bool, err error) {
//	query := `
//        SELECT EXISTS (
//            SELECT 1
//            FROM projects
//            WHERE project_name = $1 AND team_id = $2
//        );
//    `
//
//	exist, err = models.CheckIfProjectExistByProjectNameAndTeamUUID(query, projectName, teamUUID)
//	if err != nil {
//		helpers.LogErrorWithContext(ctx,
//			"domain/CheckIfProjectExistByProjectNameAndTeamID Failed to check project by project name and teamID err: %+v",
//			err)
//		return
//	}
//
//	return
//}

//func UpdateAttachmentByAttachmentUUID(attachmentUUID uuid.UUID, currentTime time.Time) (err error) {
//	query := `
//        UPDATE projects
//        SET project_name = $1, updated_at = $2
//		WHERE id = $3`
//
//	err = models.UpdateProjectNameByProjectUUID(query, newProjectName, currentTime, projectUUID)
//
//	if err != nil {
//		helpers.LogErrorWithContext(ctx,
//			"domain/UpdateTeamNameByTeamUUID Failed to update project name by project uuid err: %+v",
//			err)
//		return
//	}
//
//	return
//}

// scanAttachment reads a file's row, as its id, storage key, place, maker and
// times are selected in that order.
func scanAttachment(r pgexec.Row) (*models.Attachment, error) {
	var a models.Attachment
	var createdAt, deletedAt sql.NullTime
	err := r.Scan(&a.Uuid, &a.ObjKey, &a.SrcKey, &a.SrcValue, &a.CreatedBy, &createdAt, &deletedAt)
	a.CreatedAt, a.DeletedAt = createdAt.Time, deletedAt.Time
	return &a, err
}

// ImportKeptFile is the file with id when an import keeps it under a task or
// under a comment (business/Import attachment_worker, src_key "task" or
// "comment"): its row, and false, with no error, when there is none.
func ImportKeptFile(ctx context.Context, id uuid.UUID) (*models.Attachment, bool, error) {
	return pgexec.QueryOne(ctx, `
		SELECT id, obj_key, src_key, src_value, created_by, created_at, deleted_at
		FROM attachments
		WHERE id = $1 AND src_key IN ($2, $3)`, scanAttachment, id, postgressStruct.ATTACHMENT_SRC_TASK, postgressStruct.ATTACHMENT_SRC_COMMENT)
}

// AttachmentsOfPlace is the files with these ids kept at this place (src_key
// and src_value), live or not, by id: one statement for an agent's images,
// where each was one (backend audit U2a).
func AttachmentsOfPlace(ctx context.Context, ids []string, srcKey, srcValue string) (map[string]*models.Attachment, error) {
	out := make(map[string]*models.Attachment, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := pgexec.Query(ctx, `
		SELECT id, obj_key, src_key, src_value, created_by, created_at, deleted_at
		FROM attachments
		WHERE id = ANY($1::uuid[]) AND src_key = $2 AND src_value = $3`, scanAttachment, pq.Array(ids), srcKey, srcValue)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/AttachmentsOfPlace err: %+v", err)
		return nil, err
	}
	for _, a := range rows {
		out[a.Uuid.String()] = a
	}
	return out, nil
}

func GetAttachmentByObjUUID(ctx context.Context, objUUID string, srcKey string) (attachment *models.Attachment, err error) {
	query := `
		SELECT id, obj_key, src_key, src_value, created_by, created_at, deleted_at
		FROM attachments
		WHERE id = $1
		AND src_key = $2
	`
	attachment, err = models.GetAttachmentByObjUUID(query, objUUID, srcKey)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/GetAttachmentByObjUUID Failed to get attachment from postgres err: %+v",
			err)
		return
	}
	return
}

// UpdateDgraphAttachment sets dgraphAttachment on the nodes of its file (its
// Uuid), and writes nothing when the graph holds none.
func UpdateDgraphAttachment(ctx context.Context, dgraphAttachment *dgraphStruct.DgraphAttachment) error {
	dgraphAttachment.DType = []string{"Attachment"}
	query := fmt.Sprintf(`query {
		attachment as var(func: eq(attachment_uuid, "%+v"))
	}`, dgraphAttachment.Uuid)
	if err := dgraphModels.UpdateDgraphAttachment(ctx, dgraphAttachment, query); err != nil {
		helpers.LogErrorWithContext(ctx, "domain/UpdateDgraphAttachment Failed to update attachment err: %+v", err)
		return err
	}
	return nil
}

func BulkAddAttachmentsToDgraph(ctx context.Context, dgraphAttachments []*dgraphStruct.DgraphAttachment) (dgraphAttachmentUUID []string, err error) {

	for i, _ := range dgraphAttachments {
		dgraphAttachments[i].DType = []string{"Attachment"}
	}

	dgraphAttachmentUUID, err = dgraphModels.BulkAddAttachmentsToDgraph(ctx, dgraphAttachments)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/BulkAddAttachmentsToDgraph Failed to add attachments in dgraph err: %+v",
			err,
		)
		return
	}

	return
}

// BulkArchiveAttachmentsInDgraph sets attachment_deleted_at on multiple attachments in a single Dgraph mutation (batched).
func BulkArchiveAttachmentsInDgraph(ctx context.Context, attachmentUUIDs []string) error {
	if len(attachmentUUIDs) == 0 {
		return nil
	}
	now := time.Now()
	const batchSize = 500
	for start := 0; start < len(attachmentUUIDs); start += batchSize {
		end := start + batchSize
		if end > len(attachmentUUIDs) {
			end = len(attachmentUUIDs)
		}
		batch := attachmentUUIDs[start:end]
		query := "query {\n"
		attachments := make([]*dgraphStruct.DgraphAttachment, len(batch))
		for i, uuidStr := range batch {
			query += fmt.Sprintf("  at%d as var(func: eq(attachment_uuid, \"%s\"))\n", i, uuidStr)
			attachments[i] = &dgraphStruct.DgraphAttachment{
				DType:     []string{"Attachment"},
				Uid:       fmt.Sprintf("uid(at%d)", i),
				DeletedAt: &now,
			}
		}
		query += "}"
		err := dgraphModels.BulkSoftDeleteDgraphAttachments(ctx, attachments, query)
		if err != nil {
			helpers.LogErrorWithContext(ctx, "domain/BulkArchiveAttachmentsInDgraph failed for batch %d-%d: %v", start, end, err)
			return err
		}
	}
	return nil
}

// BulkRestoreAttachmentsInDgraph clears attachment_deleted_at on multiple attachments in a single Dgraph mutation (batched).
func BulkRestoreAttachmentsInDgraph(ctx context.Context, attachmentUUIDs []string) error {
	if len(attachmentUUIDs) == 0 {
		return nil
	}
	zeroTime := time.Time{}
	const batchSize = 500
	for start := 0; start < len(attachmentUUIDs); start += batchSize {
		end := start + batchSize
		if end > len(attachmentUUIDs) {
			end = len(attachmentUUIDs)
		}
		batch := attachmentUUIDs[start:end]
		query := "query {\n"
		attachments := make([]*dgraphStruct.DgraphAttachment, len(batch))
		for i, uuidStr := range batch {
			query += fmt.Sprintf("  at%d as var(func: eq(attachment_uuid, \"%s\"))\n", i, uuidStr)
			attachments[i] = &dgraphStruct.DgraphAttachment{
				DType:     []string{"Attachment"},
				Uid:       fmt.Sprintf("uid(at%d)", i),
				DeletedAt: &zeroTime,
			}
		}
		query += "}"
		err := dgraphModels.BulkSoftDeleteDgraphAttachments(ctx, attachments, query)
		if err != nil {
			helpers.LogErrorWithContext(ctx, "domain/BulkRestoreAttachmentsInDgraph failed for batch %d-%d: %v", start, end, err)
			return err
		}
	}
	return nil
}

// UpsertAttachmentInOpenSearchSafe adds a single OpenSearchAttachment
// to the attachments index. Mirrors the inline logic in
// CreatePostWithAttachmentsInOpenSearch / CreateChatWithAttachmentsInOpenSearch
// but exposed as a stand-alone helper so the Slack-import retrofit pass
// can index a single file without going through the parent's full
// create-with-attachments pipeline.
//
// Side-effect-only: errors are logged, not returned, because callers
// fire-and-forget (the canonical attachment row in Postgres + Dgraph is
// already written; OpenSearch drift is reconcilable).
func UpsertAttachmentInOpenSearchSafe(att *openSearchStruct.OpenSearchAttachment) {
	if att == nil || att.Uuid == "" {
		return
	}
	ctx := context.Background()
	bulk := fmt.Sprintf(`{ "create" : { "_index" : "%s", "_id" : "%s" } }`+"\n", openSearchStruct.ATTACHMENT_INDEX, att.Uuid)
	body, err := json.Marshal(att)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpsertAttachmentInOpenSearchSafe marshal failed att=%s err=%+v",
			att.Uuid, err)
		return
	}
	bulk += string(body) + "\n"

	if err := OpenSearchBulkModels.BulkCreateInOpenSearch(bulk); err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/UpsertAttachmentInOpenSearchSafe bulk create failed att=%s err=%+v",
			att.Uuid, err)
	}
}

// IndexAttachmentEntries writes attachments' search entries whole, in one
// bulk request: index, so writing one again replaces it. The cluster's
// refusal of any entry is an error.
func IndexAttachmentEntries(ctx context.Context, entries []*openSearchStruct.OpenSearchAttachment) error {
	var bulk strings.Builder
	for _, e := range entries {
		if e == nil || e.Uuid == "" {
			continue
		}
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		fmt.Fprintf(&bulk, `{ "index" : { "_index" : %q, "_id" : %q } }`+"\n%s\n", openSearchStruct.ATTACHMENT_INDEX, e.Uuid, body)
	}
	if bulk.Len() == 0 {
		return nil
	}
	return OpenSearchBulkModels.BulkIndexChecked(ctx, bulk.String())
}

// ForgetAttachmentEntry removes an attachment's search entry outright: a file
// version a newer one replaced in search (docs F1). One that isn't there is
// not an error.
func ForgetAttachmentEntry(ctx context.Context, attachmentUUID string) error {
	return OpenSearchModels.DeleteAttachmentInOpenSearch(ctx, attachmentUUID)
}

// ownUploads is, of the attachments named ($1), the ones $2 uploaded, each
// with the place its upload went to and the storage key it stored.
const ownUploads = `
	SELECT id, src_key, src_value, obj_key FROM attachments
	WHERE id = ANY($1::uuid[]) AND created_by = $2`

// An Upload is where a file was uploaded to (its src_key and src_value) and
// the storage key its upload stored.
type Upload struct {
	SrcKey, SrcValue, ObjKey string
}

// OwnUploads is, by id, each of ids that the person with uploader (their
// account id) uploaded, with where it went; any other id is missing from the
// map. A file is one row (its id is the row's), so one read answers for every
// place a write sends a list to.
func OwnUploads(ctx context.Context, ids []uuid.UUID, uploader uuid.UUID) (map[uuid.UUID]Upload, error) {
	out := map[uuid.UUID]Upload{}
	if len(ids) == 0 {
		return out, nil
	}
	type row struct {
		id uuid.UUID
		up Upload
	}
	rows, err := pgexec.Query(ctx, ownUploads, func(r pgexec.Row) (row, error) {
		var x row
		err := r.Scan(&x.id, &x.up.SrcKey, &x.up.SrcValue, &x.up.ObjKey)
		return x, err
	}, ids, uploader)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/OwnUploads Failed err: %+v", err)
		return nil, err
	}
	for _, x := range rows {
		out[x.id] = x.up
	}
	return out, nil
}
