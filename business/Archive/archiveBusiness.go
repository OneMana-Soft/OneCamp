package business

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	archiveModels "github.com/akashc777/OneCamp/models/postgres/Archive"
	"strconv"
	"strings"
	"time"

	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	attachmentDomain "github.com/akashc777/OneCamp/domain/Attachment"
	chatDomain "github.com/akashc777/OneCamp/domain/Chat"
	docDomain "github.com/akashc777/OneCamp/domain/Doc"
	globalSearchDomain "github.com/akashc777/OneCamp/domain/GlobalSearch"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	recordingDomain "github.com/akashc777/OneCamp/domain/Recording"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	approvalsModel "github.com/akashc777/OneCamp/models/postgres/Approvals"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

// ArchiveAlreadyRunningError is returned when an archive job is already in progress.
type ArchiveAlreadyRunningError struct {
	EntityType string
}

func (e *ArchiveAlreadyRunningError) Error() string {
	return fmt.Sprintf("archive job already running for entity type: %s", e.EntityType)
}

// ErrPolicyNotFound is returned when an archive policy does not exist.
var ErrPolicyNotFound = errors.New("policy not found")

// validEntityTypes is the closed allowlist of entity types that can be archived.
// Keep this in sync with the FE constants.
var validEntityTypes = map[string]bool{
	"posts": true, "chats": true, "tasks": true,
	"recordings": true, "attachments": true, "docs": true,
}

// entityLabels provides human-readable names for entity types.
var entityLabels = map[string]string{
	"posts": "Post", "chats": "Chat", "tasks": "Task",
	"docs": "Document", "recordings": "Recording", "attachments": "Attachment",
}

// entitySupportsUndo indicates which entity types support job undo.
var entitySupportsUndo = map[string]bool{
	"posts": true, "chats": true, "tasks": true, "attachments": true, "docs": true,
}

// entityRestoreQuery holds the RETURNING id::text query per entity type, over
// the ids as one uuid array ($1): compared as uuids, so the primary key's
// index finds them (cast to text, they scanned the table).
// entityRecentCountQuery holds the COUNT query per entity type for recently-archived listings.
// entityRecentListQuery holds the list query per entity type for recently-archived listings.
// ArchivePolicy represents an archive policy.
// ArchivePolicy and ArchiveJob are the model's (models/postgres/Archive).
type ArchivePolicy = archiveModels.ArchivePolicy

// ArchiveJob represents an archive job execution.
type ArchiveJob = archiveModels.ArchiveJob

// ArchiveStats represents archive statistics.
// TODO: add Dgraph-side counts for docs and recordings.
type ArchiveStats struct {
	TotalArchivedPosts       int64 `json:"total_archived_posts"`
	TotalArchivedChats       int64 `json:"total_archived_chats"`
	TotalArchivedTasks       int64 `json:"total_archived_tasks"`
	TotalArchivedRecordings  int64 `json:"total_archived_recordings"`
	TotalArchivedAttachments int64 `json:"total_archived_attachments"`
	TotalArchivedDocs        int64 `json:"total_archived_docs"`
}

// PolicyUpdateInput for updating a policy.
type PolicyUpdateInput struct {
	RetentionDays               *int  `json:"retention_days,omitempty"`
	AutoArchive                 *bool `json:"auto_archive,omitempty"`
	ArchiveCompletedTasks       *bool `json:"archive_completed_tasks,omitempty"`
	ArchiveInactiveChannelsDays *int  `json:"archive_inactive_channels_days,omitempty"`
	CompressAttachments         *bool `json:"compress_attachments,omitempty"`
	PurgeAfterDays              *int  `json:"purge_after_days,omitempty"`
}

// GetArchivePolicies returns all archive policies.
func GetArchivePolicies(ctx context.Context) ([]*ArchivePolicy, error) {
	policies, err := archiveModels.ListPolicies(ctx)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetArchivePolicies Failed err: %+v", err)
		return nil, err
	}
	return policies, nil
}

// UpdateArchivePolicy updates a specific policy.
func UpdateArchivePolicy(ctx context.Context, entityType string, input PolicyUpdateInput) error {
	if input.RetentionDays != nil {
		if *input.RetentionDays < 7 {
			return fmt.Errorf("retention_days must be at least 7")
		}
		if *input.RetentionDays > 3650 {
			return fmt.Errorf("retention_days must be at most 3650")
		}
	}
	if input.ArchiveInactiveChannelsDays != nil && *input.ArchiveInactiveChannelsDays < 1 {
		return fmt.Errorf("archive_inactive_channels_days must be at least 1")
	}
	if input.PurgeAfterDays != nil {
		if err := validatePurgeAfterDays(entityType, *input.PurgeAfterDays); err != nil {
			return err
		}
	}

	rowsAffected, err := archiveModels.UpdatePolicy(ctx, entityType, input.RetentionDays, input.AutoArchive, input.ArchiveCompletedTasks,
		input.ArchiveInactiveChannelsDays, input.CompressAttachments, input.PurgeAfterDays)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UpdateArchivePolicy Failed err: %+v", err)
		return err
	}
	if rowsAffected == 0 {
		return fmt.Errorf("%w for entity type: %s", ErrPolicyNotFound, entityType)
	}

	return nil
}

// RunArchiveJob triggers a manual archive job for the specified entity type.
func RunArchiveJob(ctx context.Context, entityType string, triggeredBy *uuid.UUID) (string, error) {
	if !validEntityTypes[entityType] {
		return "", fmt.Errorf("invalid entity type: %s", entityType)
	}

	// One run of a kind at a time, on any server: the kind's run lock is
	// taken before the check that none is running and held until the run
	// ends, so two runs asked for at once can't each find none and both
	// start. It is let go on every way out: a refusal or error here (the
	// deferred release), and the run's end, error or panic (its goroutine's).
	release, held, err := archiveModels.ClaimRun(ctx, entityType)
	if err != nil {
		return "", fmt.Errorf("failed to check running jobs: %w", err)
	}
	if !held {
		return "", &ArchiveAlreadyRunningError{EntityType: entityType}
	}
	letGo := func() {
		if err := release(); err != nil {
			helpers.LogErrorWithContext(ctx, "business/RunArchiveJob could not let the %s run's lock go: %+v", entityType, err)
		}
	}
	started := false
	defer func() {
		if !started {
			letGo()
		}
	}()

	// DB-level guard: a run of a server that takes no run lock yet.
	if err := checkRunningArchiveJob(ctx, entityType); err != nil {
		return "", err
	}

	policy, found, err := archiveModels.GetPolicy(ctx, entityType)
	if err != nil || !found {
		return "", fmt.Errorf("policy not found for entity type: %s", entityType)
	}

	jobId := uuid.New()
	now := time.Now()

	if err := archiveModels.CreateJob(ctx, jobId, entityType, now, triggeredBy); err != nil {
		return "", fmt.Errorf("failed to create archive job: %w", err)
	}

	// Notify admin clients that a new job has started.
	go mqttBusiness.PublishArchiveJobStatus(&mqttStruct.MqttArchiveJobStatus{
		JobId:      jobId.String(),
		EntityType: entityType,
		Status:     "running",
	})

	// Run the archive process asynchronously, holding the run lock to its end.
	started = true
	helpers.GoSafeNamed("business/Archive/archiveBusiness:RunArchiveJob", func() {
		defer letGo()
		executeArchiveJob(jobId, entityType, policy)
	})

	return jobId.String(), nil
}

// entityOps bundles the archive, restore and Dgraph-sync operations for a single entity type.
//
// All "Bulk*" closures take a slice of UUID strings; both archive and
// restore paths feed the same slices (no UUID parsing) so the closures
// can be the same function pointer used during archive.
//
// OpenSearchArchiveFn / OpenSearchRestoreFn fan out to the global
// search index. They run in goroutines from RestoreItems and the
// archive paths to keep the request-handler latency bounded.
//
// ArchiveFn's ids are what it archived, and only that, even when it
// fails: docs move in batches, and a batch that fails leaves the ones
// before it archived. A run follows its ids into search either way.
type entityOps struct {
	Label               string
	ArchiveFn           func(ctx context.Context, cutoff time.Time, policy *ArchivePolicy) (archived int64, attempted int64, ids []string, err error)
	RestoreDgraphFn     func(ctx context.Context, ids []string) error
	ArchiveDgraphFn     func(ctx context.Context, ids []string) error
	OpenSearchArchiveFn func(ids []string)
	OpenSearchRestoreFn func(ids []string)
	// MemorySourceType is the workspace-memory source_type whose captured
	// items must follow this entity's archive/restore (empty = no memory
	// link, e.g. attachments/recordings). Posts->"post", chats->"chat".
	MemorySourceType string
	// ParseID reads one id of this kind as its archive list gives it,
	// strictly, and answers it written the one way the kind's stores write
	// it; false for anything else, which a restore refuses. Lookup is which
	// of these ids, so read, name an item of this kind here, archived or
	// live (its own store: a row of its table, a doc, a recording filed
	// under its home): a restore naming anything else is refused whole.
	ParseID func(id string) (string, bool)
	Lookup  func(ctx context.Context, ids []string) ([]string, error)
}

// makeOpenSearchArchive builds the closure that fans an archive event
// out to OpenSearch. The cascadeFields map declares which OpenSearch
// fields receive the deletion (e.g. {"post_id":..., "comment_post_id":...})
// so a post archive cascades to its comments and attachments.
func makeOpenSearchArchive(cascadeFields []string, indexes []string) func(ids []string) {
	return func(ids []string) {
		if len(ids) == 0 {
			return
		}
		fields := map[string][]string{}
		for _, f := range cascadeFields {
			fields[f] = ids
		}
		now := time.Now().Unix()
		go func(payload map[string][]string) {
			defer recoverOpenSearchPanic("archive cascade")
			globalSearchDomain.SyncCascadingDeletionInOpenSearchCombined(
				payload, now, indexes, "cascade",
			)
		}(fields)
	}
}

// makeOpenSearchRestore is the un-archive twin of makeOpenSearchArchive.
func makeOpenSearchRestore(cascadeFields []string, indexes []string) func(ids []string) {
	return func(ids []string) {
		if len(ids) == 0 {
			return
		}
		fields := map[string][]string{}
		for _, f := range cascadeFields {
			fields[f] = ids
		}
		go func(payload map[string][]string) {
			defer recoverOpenSearchPanic("restore cascade")
			globalSearchDomain.SyncCascadingUnarchiveInOpenSearchCombined(
				payload, indexes, "cascade",
			)
		}(fields)
	}
}

// makeOpenSearchArchiveSingle is the single-field variant for
// attachments/recordings where there's no cascade table mapping.
func makeOpenSearchArchiveSingle(field string, indexes []string) func(ids []string) {
	return func(ids []string) {
		if len(ids) == 0 {
			return
		}
		now := time.Now().Unix()
		go func(field string, ids []string) {
			defer recoverOpenSearchPanic("archive single cascade")
			globalSearchDomain.SyncCascadingDeletionInOpenSearchMulti(
				field, ids, now, indexes, "cascade",
			)
		}(field, ids)
	}
}

// makeOpenSearchRestoreSingle is the single-field unarchive twin.
func makeOpenSearchRestoreSingle(field string, indexes []string) func(ids []string) {
	return func(ids []string) {
		if len(ids) == 0 {
			return
		}
		go func(field string, ids []string) {
			defer recoverOpenSearchPanic("restore single cascade")
			globalSearchDomain.SyncCascadingUnarchiveInOpenSearchMulti(
				field, ids, indexes, "cascade",
			)
		}(field, ids)
	}
}

// recoverOpenSearchPanic is the standard recover guard for OpenSearch
// cascade goroutines. The cascade is best-effort; a panic must not
// take down the worker.
func recoverOpenSearchPanic(label string) {
	if r := recover(); r != nil {
		helpers.MessageLogs.ErrorLog.Printf("panic in %s OpenSearch cascade: %v", label, r)
	}
}

// entityRegistry maps entity type strings to their operational closures.
var entityRegistry = map[string]entityOps{
	"posts": {
		Label: "Post",
		ArchiveFn: func(ctx context.Context, cutoff time.Time, _ *ArchivePolicy) (int64, int64, []string, error) {
			return archivePosts(ctx, cutoff)
		},
		RestoreDgraphFn:     postDomain.BulkRestorePostsInDgraph,
		ArchiveDgraphFn:     postDomain.BulkArchivePostsInDgraph,
		OpenSearchArchiveFn: makeOpenSearchArchive([]string{"post_id", "comment_post_id", "attachment_post_id", "content_uuid", "post_uuid"}, []string{"posts", "comments", "attachments", "ai_embeddings"}),
		OpenSearchRestoreFn: makeOpenSearchRestore([]string{"post_id", "comment_post_id", "attachment_post_id", "content_uuid", "post_uuid"}, []string{"posts", "comments", "attachments", "ai_embeddings"}),
		MemorySourceType:    "post",
		ParseID:             parseUUID,
		Lookup:              knownRowsOf("posts"),
	},
	"chats": {
		Label: "Chat",
		ArchiveFn: func(ctx context.Context, cutoff time.Time, _ *ArchivePolicy) (int64, int64, []string, error) {
			return archiveChats(ctx, cutoff)
		},
		RestoreDgraphFn:     chatDomain.BulkRestoreChatsInDgraph,
		ArchiveDgraphFn:     chatDomain.BulkArchiveChatsInDgraph,
		OpenSearchArchiveFn: makeOpenSearchArchive([]string{"chat_id", "comment_chat_id", "attachment_chat_id", "content_uuid", "chat_uuid"}, []string{"chats", "comments", "attachments", "ai_embeddings"}),
		OpenSearchRestoreFn: makeOpenSearchRestore([]string{"chat_id", "comment_chat_id", "attachment_chat_id", "content_uuid", "chat_uuid"}, []string{"chats", "comments", "attachments", "ai_embeddings"}),
		MemorySourceType:    "chat",
		ParseID:             parseUUID,
		Lookup:              knownRowsOf("chats"),
	},
	"tasks": {
		Label: "Task",
		ArchiveFn: func(ctx context.Context, cutoff time.Time, policy *ArchivePolicy) (int64, int64, []string, error) {
			return archiveTasks(ctx, cutoff, policy.ArchiveCompletedTasks)
		},
		RestoreDgraphFn:     taskDomain.BulkRestoreTasksInDgraph,
		ArchiveDgraphFn:     taskDomain.BulkArchiveTasksInDgraph,
		OpenSearchArchiveFn: makeOpenSearchArchive([]string{"task_id", "comment_task_id", "attachment_task_id", "content_uuid", "task_uuid"}, []string{"tasks", "comments", "attachments", "ai_embeddings"}),
		OpenSearchRestoreFn: makeOpenSearchRestore([]string{"task_id", "comment_task_id", "attachment_task_id"}, []string{"tasks", "comments", "attachments"}),
		ParseID:             parseUUID,
		Lookup:              knownRowsOf("tasks"),
	},
	"attachments": {
		Label: "Attachment",
		ArchiveFn: func(ctx context.Context, cutoff time.Time, _ *ArchivePolicy) (int64, int64, []string, error) {
			return archiveAttachments(ctx, cutoff)
		},
		RestoreDgraphFn:     attachmentDomain.BulkRestoreAttachmentsInDgraph,
		ArchiveDgraphFn:     attachmentDomain.BulkArchiveAttachmentsInDgraph,
		OpenSearchArchiveFn: makeOpenSearchArchiveSingle("attachment_id", []string{"attachments"}),
		OpenSearchRestoreFn: makeOpenSearchRestoreSingle("attachment_id", []string{"attachments"}),
		ParseID:             parseUUID,
		Lookup:              knownRowsOf("attachments"),
	},
	"recordings": {
		Label: "Recording",
		ArchiveFn: func(ctx context.Context, cutoff time.Time, _ *ArchivePolicy) (int64, int64, []string, error) {
			n, err := archiveRecordings(ctx, cutoff)
			return n, n, nil, err
		},
		OpenSearchRestoreFn: makeOpenSearchRestoreSingle("recording_egress_id", []string{"recordings"}),
		// A recording's id is its key, an egress id or, for a call's
		// transcript, its session key; it has no uuid.
		ParseID: parseRecordingKey,
		// Only those the asking admin may bring back (recordingReach.go).
		Lookup: recordingsTheyMayRestore,
	},
	// Docs live in the graph, so archiveDocs writes them there itself and
	// answers which it archived (there are no Postgres rows to sync). Search
	// follows: each doc's own entry is written from the doc, and its comments',
	// files' and AI entries are cascaded (restoring clears what was cascaded).
	"docs": {
		Label: "Document",
		ArchiveFn: func(ctx context.Context, cutoff time.Time, _ *ArchivePolicy) (int64, int64, []string, error) {
			return archiveDocs(ctx, cutoff)
		},
		OpenSearchArchiveFn: docSearchFollows(makeOpenSearchArchive(docCascadeFields, docCascadeIndexes)),
		OpenSearchRestoreFn: docSearchFollows(makeOpenSearchRestore(docCascadeFields, docCascadeIndexes)),
		ParseID:             parseUUID,
		Lookup:              docsHere,
	},
}

// parseUUID is ParseID for a kind whose ids are uuids: a uuid, written as
// uuids are (lower case, with its dashes).
func parseUUID(id string) (string, bool) {
	u, err := uuid.Parse(id)
	if err != nil {
		return "", false
	}
	return u.String(), true
}

// parseRecordingKey is ParseID for recordings: a recording's key exactly as
// the list gives it (helpers.IsRecordingKey).
func parseRecordingKey(key string) (string, bool) {
	return key, helpers.IsRecordingKey(key)
}

// knownRowsOf is Lookup for a kind kept as rows of table.
func knownRowsOf(table string) func(context.Context, []string) ([]string, error) {
	return func(ctx context.Context, ids []string) ([]string, error) {
		return knownRows(ctx, table, ids)
	}
}

// docsHere is Lookup for docs: which of these uuids name a doc, deleted or
// live.
func docsHere(ctx context.Context, ids []string) ([]string, error) {
	docs, err := docsDeletion(ctx, ids)
	if err != nil {
		return nil, err
	}
	here := make([]string, 0, len(docs))
	for _, d := range docs {
		if d != nil && d.Uuid != "" {
			here = append(here, strings.ToLower(d.Uuid))
		}
	}
	return here, nil
}

// docCascadeFields are the fields a doc's comments, files and AI entries name
// it by: comment_doc_id, attachment_doc_id, and in the AI index content_uuid
// (the doc's own entry) and doc_uuid (its comments'). The docs index's own
// field is doc_uuid; restore used to clear "doc_id", which no index has.
var (
	docCascadeFields  = []string{"comment_doc_id", "attachment_doc_id", "content_uuid", "doc_uuid"}
	docCascadeIndexes = []string{"comments", "attachments", "ai_embeddings"}
)

// docSearchFollows has each doc's own search entry written from the doc
// (archived or restored, whichever it now is), then runs the cascade for
// what is in it.
func docSearchFollows(cascade func(ids []string)) func(ids []string) {
	return func(ids []string) {
		for _, id := range ids {
			docDomain.SyncDocSearch(id, false)
		}
		cascade(ids)
	}
}

// executeArchiveJob runs the actual archiving logic.
func executeArchiveJob(jobId uuid.UUID, entityType string, policy *ArchivePolicy) {
	ctx := context.Background()
	cutoff := time.Now().AddDate(0, 0, -policy.RetentionDays)

	ops, ok := entityRegistry[entityType]
	if !ok {
		helpers.LogErrorWithContext(ctx, "executeArchiveJob: unsupported entity type %s", entityType)
		finishJob(ctx, jobId, entityType, 0, 0, nil, fmt.Errorf("unsupported entity type: %s", entityType))
		return
	}

	archived, attempted, ids, archiveErr := ops.ArchiveFn(ctx, cutoff, policy)

	// Sync Dgraph for entities that support it.
	if archiveErr == nil && len(ids) > 0 && ops.ArchiveDgraphFn != nil {
		if dgraphErr := ops.ArchiveDgraphFn(ctx, ids); dgraphErr != nil {
			helpers.LogErrorWithContext(ctx, "executeArchiveJob Dgraph archive sync failed for %s: %v", entityType, dgraphErr)
			// Non-fatal: job succeeds but Dgraph is out of sync.
		}
	}

	// Fan out to OpenSearch via the registry so each entity's
	// cascade fields stay declarative. The closure handles its own
	// goroutine + recover. Also when the run failed part way: ids are
	// what it archived (entityOps), and a doc run whose later batch
	// failed left the docs its earlier batches archived findable, their
	// comments and files too.
	if len(ids) > 0 && ops.OpenSearchArchiveFn != nil {
		ops.OpenSearchArchiveFn(ids)
	}

	// Cascade into the Workspace Memory layer for entities that can carry
	// captured facts (posts/chats). Archived content must stop surfacing as
	// AI-queryable memory; this is reversible via the restore path's
	// RestoreMemoryBySources. Runs in its own goroutine so a slow memory
	// store never extends the archive job's critical path.
	if archiveErr == nil && len(ids) > 0 && ops.MemorySourceType != "" {
		go func(sourceType string, sourceIDs []string) {
			defer recoverOpenSearchPanic("archive memory cascade")
			ai.ArchiveMemoryBySources(context.Background(), sourceType, sourceIDs)
		}(ops.MemorySourceType, ids)
	}

	finishJob(ctx, jobId, entityType, attempted, archived, ids, archiveErr)

	var finalStatus string
	if archiveErr != nil {
		finalStatus = "failed"
	} else {
		finalStatus = "completed"
	}
	helpers.MessageLogs.InfoLog.Printf("Archive job %s finished: type=%s attempted=%d archived=%d failed=%d status=%s",
		jobId.String(), entityType, attempted, archived, int(attempted-archived), finalStatus)
}

// finishJob records how a run ended (finalizeJob); a seam for tests.
var finishJob = finalizeJob

func finalizeJob(ctx context.Context, jobId uuid.UUID, entityType string, attempted, archived int64, ids []string, jobErr error) {
	status := "completed"
	var errMsg *string
	itemsFailed := int(attempted - archived)
	if jobErr != nil {
		status = "failed"
		e := jobErr.Error()
		errMsg = &e
	}

	// Persist the per-item id list in archive_job_items rather than a
	// JSONB blob on archive_jobs, in one statement.
	if err := archiveModels.AddJobItems(ctx, jobId, ids); err != nil {
		helpers.LogErrorWithContext(ctx, "finalizeJob: failed to persist job items: %v", err)
	}

	if execErr := archiveModels.FinishJob(ctx, jobId, status, time.Now(), attempted, archived, itemsFailed, errMsg); execErr != nil {
		helpers.LogErrorWithContext(ctx, "finalizeJob: failed to finalize job status: %v", execErr)
	}

	// Notify admin clients that the job has reached terminal state.
	mqttPayload := &mqttStruct.MqttArchiveJobStatus{
		JobId:          jobId.String(),
		EntityType:     entityType,
		Status:         status,
		ItemsProcessed: int(attempted),
		ItemsArchived:  int(archived),
		ItemsFailed:    itemsFailed,
	}
	if errMsg != nil {
		mqttPayload.ErrorMessage = *errMsg
	}
	helpers.GoSafeNamed("mqttBusiness.PublishArchiveJobStatus", func() { mqttBusiness.PublishArchiveJobStatus(mqttPayload) })
}

// loadArchiveJobItems returns the entity ids previously archived by a
// job. Reads from archive_job_items first; falls back to the legacy
// metadata.archived_ids JSONB blob for jobs that pre-date migration 68.
func loadArchiveJobItems(ctx context.Context, jobId uuid.UUID, legacyMetadata *string) ([]string, error) {
	out, err := archiveModels.JobItems(ctx, jobId)
	if err != nil {
		return nil, err
	}

	if len(out) > 0 {
		return out, nil
	}

	// Fallback for legacy rows where the ids were embedded in metadata.
	if legacyMetadata != nil && *legacyMetadata != "" {
		var meta struct {
			ArchivedIds []string `json:"archived_ids"`
		}
		if err := json.Unmarshal([]byte(*legacyMetadata), &meta); err == nil {
			return meta.ArchivedIds, nil
		}
	}
	return nil, nil
}

// archiveTable archives a table's live rows made before the cutoff, in one
// statement that answers the ids it took (models ArchiveBefore): it listed
// them and then updated by the same predicate, so a row deleted or restored
// between the two was counted, and recorded, as archived. The OpenSearch
// cascade follows from executeArchiveJob's entity registry.
func archiveTable(ctx context.Context, table string, cutoff time.Time) (rowsAffected int64, total int64, ids []string, err error) {
	ids, err = archiveModels.ArchiveBefore(ctx, table, cutoff)
	if err != nil {
		// One statement, so none of them was archived: no ids, or the run
		// would take live rows out of search (entityOps). How many it set
		// out to take is the run's failed count.
		attempted, _ := archiveModels.CountBefore(ctx, table, cutoff)
		return 0, attempted, nil, err
	}
	return int64(len(ids)), int64(len(ids)), ids, nil
}

func archivePosts(ctx context.Context, cutoff time.Time) (int64, int64, []string, error) {
	return archiveTable(ctx, "posts", cutoff)
}

func archiveChats(ctx context.Context, cutoff time.Time) (int64, int64, []string, error) {
	return archiveTable(ctx, "chats", cutoff)
}

// archiveTaskBatch bounds one run of archiving completed tasks; the next run
// takes the rest.
const archiveTaskBatch = 5000

// archiveTasks archives the tasks made before cutoff: all of them, or only
// the done and canceled ones (archiveCompletedTasks). The tasks it takes go
// on without their open requests, as a deleted task does (business/Task
// WentOn): each closes as moved on, a held move or an ask about the task
// itself, so no waiting list keeps it and a late answer is told it's closed.
func archiveTasks(ctx context.Context, cutoff time.Time, archiveCompletedTasks bool) (int64, int64, []string, error) {
	var ids []string
	if !archiveCompletedTasks {
		archived, total, all, err := archiveTable(ctx, "tasks", cutoff)
		if err != nil {
			return archived, total, nil, err
		}
		ids = all
	} else {
		// Only the done and canceled ones, closed before the cutoff. Their status
		// is in the graph: Postgres has no status column, so this asked it for one
		// and, with the setting on (the default), every task archive failed.
		closed, err := taskDomain.ClosedTaskUUIDsBefore(ctx, cutoff, archiveTaskBatch)
		if err != nil || len(closed) == 0 {
			return 0, 0, nil, err
		}
		if ids, err = archiveModels.ArchiveTasksIn(ctx, cutoff, closed); err != nil {
			return 0, 0, nil, err
		}
	}
	// A failure here leaves the tasks archived and their requests open: logged.
	if len(ids) > 0 {
		if err := approvalsModel.CloseOpenForTasks(ctx, ids, approvalsModel.MovedOn, true); err != nil {
			helpers.LogErrorWithContext(ctx, "archive: closing the open requests of %d archived tasks: %v", len(ids), err)
		}
	}
	return int64(len(ids)), int64(len(ids)), ids, nil
}

// archiveAttachments writes deleted_at without updating updated_at
// (the column is missing on the attachments table). Falls back to the
// generic helper but tolerates the missing column in the UPDATE.
func archiveAttachments(ctx context.Context, cutoff time.Time) (int64, int64, []string, error) {
	return archiveTable(ctx, "attachments", cutoff)
}

func archiveRecordings(ctx context.Context, cutoff time.Time) (int64, error) {
	egressIds, err := recordingDomain.GetRecordingEgressIdsOlderThan(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	if len(egressIds) == 0 {
		return 0, nil
	}

	if err := recordingDomain.BulkArchiveRecordings(ctx, egressIds); err != nil {
		return 0, err
	}
	return int64(len(egressIds)), nil
}

// archiveDocBatch bounds one run of archiving docs; the next run takes the rest.
const archiveDocBatch = 5000

// archiveDocs archives the live docs nobody has changed since the cutoff and
// answers which it archived, which the job records (so it can be undone).
// Every run used to fail: the graph was sent a query that was not valid DQL.
func archiveDocs(ctx context.Context, cutoff time.Time) (int64, int64, []string, error) {
	due, err := docDomain.GetDocsInactiveSince(ctx, cutoff, archiveDocBatch)
	if err != nil || len(due) == 0 {
		return 0, 0, nil, err
	}
	// Whole subtrees only: never a page under one still in use, nor one with a
	// subpage still in use (docTree.go).
	taken, err := archivableDocsOf(ctx, due)
	if err != nil || len(taken) == 0 {
		return 0, int64(len(due)), nil, err
	}
	archived, err := docDomain.BulkArchiveDocs(ctx, taken, cutoff)
	return int64(len(archived)), int64(len(due)), archived, err
}

// GetArchiveJobs returns recent archive job history.
func GetArchiveJobs(ctx context.Context) ([]*ArchiveJob, error) {
	return archiveModels.ListJobs(ctx)
}

// GetArchiveStats returns statistics about archived data.
func GetArchiveStats(ctx context.Context) (*ArchiveStats, error) {
	stats := &ArchiveStats{}

	// Consolidated count: one round-trip for all four Postgres tables.
	counts, err := archiveModels.ArchivedCounts(ctx)
	if err != nil {
		return nil, fmt.Errorf("GetArchiveStats postgres count failed: %w", err)
	}
	stats.TotalArchivedPosts = counts["posts"]
	stats.TotalArchivedChats = counts["chats"]
	stats.TotalArchivedTasks = counts["tasks"]
	stats.TotalArchivedAttachments = counts["attachments"]

	// Dgraph counts for docs and recordings (soft-deleted = gt(deleted_at, sentinel)).
	cutoff := time.Now().AddDate(0, 0, -30).Format(time.RFC3339)
	stats.TotalArchivedDocs, _ = docDomain.CountRecentlyArchivedDocs(ctx, cutoff)
	// Recordings: only those the asker's own restore would bring back, as
	// their list holds them (archiveReachOf), so no number tells an admin of
	// recordings they may not restore (MAIN, 9 Dec 2026). The calendar's
	// rule for the events among them is asked once for them all.
	if reach, err := archiveReachOf(ctx, cutoff); err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetArchiveStats could not read which recordings the asker reaches, so none are counted: %v", err)
	} else {
		stats.TotalArchivedRecordings, _ = recordingDomain.CountRecentlyArchivedRecordings(ctx, cutoff, reach)
	}

	return stats, nil
}

// The archive list's and the restore's reads and writes of rows, runs and
// recordings: production wiring, which tests replace.
var (
	runningArchiveJob     = archiveModels.RunningJobExists
	archivedRows          = archiveModels.RecentlyArchived
	restoreRows           = archiveModels.Restore
	restoreRunRows        = archiveModels.RestoreDeletedBetween
	liveRows              = archiveModels.Live
	knownRows             = archiveModels.Known
	restoreRecordingNodes = recordingDomain.BulkRestoreRecordings
)

// checkRunningArchiveJob returns an error if an archive job is already running for the given entity type.
func checkRunningArchiveJob(ctx context.Context, entityType string) error {
	running, err := runningArchiveJob(ctx, entityType)
	if err != nil {
		return fmt.Errorf("failed to check running jobs: %w", err)
	}
	if running {
		return &ArchiveAlreadyRunningError{EntityType: entityType}
	}
	return nil
}

// ArchiveInGraphAndSearch archives ids of entityType in the graph and search
// as an archive run does once their rows are marked deleted: the graph in one
// write a batch, then search in one update in the background, with the
// entries that name them (a task's comments, files and AI entries). For a
// caller that marked many rows deleted itself: an import's rollback.
func ArchiveInGraphAndSearch(ctx context.Context, entityType string, ids []string) error {
	ops, ok := entityRegistry[entityType]
	if !ok {
		return fmt.Errorf("unsupported entity type: %s", entityType)
	}
	if len(ids) == 0 {
		return nil
	}
	if ops.ArchiveDgraphFn != nil {
		if err := ops.ArchiveDgraphFn(ctx, ids); err != nil {
			return err
		}
	}
	if ops.OpenSearchArchiveFn != nil {
		ops.OpenSearchArchiveFn(ids)
	}
	return nil
}

// A restore that can't be done whole changes nothing: ErrUnknownArchiveKind
// for a kind the archive doesn't keep, ErrBadArchiveID for an id not of its
// kind's shape (entityOps.ParseID), and ErrNotInArchive for one of that shape
// that names nothing here (entityOps.Lookup): another workspace's recording,
// or an item purged since the list was read.
var (
	ErrUnknownArchiveKind = errors.New("the archive keeps no such kind of item")
	ErrBadArchiveID       = errors.New("not an id of that kind")
	ErrNotInArchive       = errors.New("not in the archive")
)

// RestoreItems brings items of a kind back from the archive, by the ids its
// list gave (Settings > Archive), and answers how many came back. Never the
// client's word for it: each id is read strictly as its kind's (ParseID) and
// looked up in the kind's own store (Lookup), and nothing is restored unless
// every one names an item here. A restore while an archive run of the kind is
// under way is held off (ArchiveAlreadyRunningError).
func RestoreItems(ctx context.Context, entityType string, entityIds []string) (int, error) {
	ops, ok := entityRegistry[entityType]
	if !ok {
		return 0, fmt.Errorf("%w: %q", ErrUnknownArchiveKind, entityType)
	}
	ids, err := archiveIDs(entityType, ops, entityIds)
	if err != nil || len(ids) == 0 {
		return 0, err
	}

	// Guard: prevent restore while an archive job is running for the same entity type.
	if err := checkRunningArchiveJob(ctx, entityType); err != nil {
		return 0, err
	}

	known, err := ops.Lookup(ctx, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RestoreItems could not look up the %s asked for: %+v", entityType, err)
		return 0, err
	}
	if missing := firstNotIn(ids, known); missing != "" {
		return 0, fmt.Errorf("%s %s is %w, so nothing was restored", ops.Label, missing, ErrNotInArchive)
	}
	return restoreKind(ctx, entityType, ids)
}

// archiveIDs reads a restore's ids as kind reads them (ops.ParseID), each
// once, in the order given: ErrBadArchiveID names the first that is not of
// the kind's shape. Pure.
func archiveIDs(kind string, ops entityOps, given []string) ([]string, error) {
	ids := make([]string, 0, len(given))
	seen := make(map[string]bool, len(given))
	for i, raw := range given {
		id, ok := ops.ParseID(raw)
		if !ok {
			return nil, fmt.Errorf("entity_ids[%d] is %w (%s)", i, ErrBadArchiveID, kind)
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// firstNotIn is the first of ids that known doesn't hold, "" when it holds
// them all. Pure.
func firstNotIn(ids, known []string) string {
	held := make(map[string]bool, len(known))
	for _, id := range known {
		held[id] = true
	}
	for _, id := range ids {
		if !held[id] {
			return id
		}
	}
	return ""
}

// restoreKind brings back these ids of a kind, read and looked up already
// (RestoreItems). Docs and recordings come back in the graph by their own
// paths, the rest by their rows and then in the graph, search and memory
// (followRows). An id that names nothing is passed over.
//
// The implementation routes through entityRegistry so adding a new
// entity type is one registry entry instead of touching this function.
// Dgraph sync is performed synchronously to match the archive path; OpenSearch
// cascades are async fire-and-forget.
func restoreKind(ctx context.Context, entityType string, ids []string) (int, error) {
	// Recordings and docs aren't backed by Postgres soft-delete; they
	// have their own restore paths.
	switch entityType {
	case "docs":
		// Any deleted doc, archived or deleted by its owner: there is no
		// Trash in the app yet, so this list is how a deleted doc comes back.
		return restoreDocs(ctx, ids, nil)
	case "recordings":
		return restoreRecordings(ctx, ids)
	}

	ops, registered := entityRegistry[entityType]
	if !registered || !archiveModels.Archivable(entityType) {
		return 0, fmt.Errorf("%w: %q", ErrUnknownArchiveKind, entityType)
	}

	if _, err := restoreRows(ctx, entityType, ids); err != nil {
		helpers.LogErrorWithContext(ctx, "business/RestoreItems Failed to bulk restore %s err: %+v", entityType, err)
		return 0, err
	}
	return followRows(ctx, entityType, ops, ids)
}

// followRows brings back in the graph, search and memory the rows of these
// ids that are live, once a restore has brought them back in Postgres, and
// answers how many: what RestoreItems and an undo do after their rows.
func followRows(ctx context.Context, entityType string, ops entityOps, ids []string) (int, error) {
	// Every one of them that is live in Postgres, by this call or by an
	// earlier one that stopped part way, comes back in the graph, search and
	// memory too, so a retry heals what an ended request left: rows live in
	// Postgres that the app, reading the graph, still shows as deleted.
	live, err := liveRows(ctx, entityType, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/RestoreItems Failed to read the restored %s err: %+v", entityType, err)
		return 0, err
	}
	if len(live) == 0 {
		return 0, nil
	}

	// Synchronous Dgraph restore (matches the archive path behaviour). Its
	// error is the caller's: the items aren't back where the app reads them.
	var graphErr error
	if ops.RestoreDgraphFn != nil {
		if graphErr = ops.RestoreDgraphFn(ctx, live); graphErr != nil {
			helpers.LogErrorWithContext(ctx, "RestoreItems Dgraph restore error for %s: %v", entityType, graphErr)
		}
	}

	// Async OpenSearch cascade.
	if ops.OpenSearchRestoreFn != nil {
		ops.OpenSearchRestoreFn(live)
	}

	// Revive the Workspace Memory items the archive cascade removed for
	// these sources (posts/chats). The reason marker ensures we never
	// resurrect memory a user independently hard-deleted. Own goroutine so
	// the restore request isn't coupled to the memory store.
	if ops.MemorySourceType != "" {
		go func(sourceType string, sourceIDs []string) {
			defer recoverOpenSearchPanic("restore memory cascade")
			ai.RestoreMemoryBySources(context.Background(), sourceType, sourceIDs)
		}(ops.MemorySourceType, live)
	}

	return len(live), graphErr
}

// undoRows brings back the rows of these ids, an archive run's own, that
// the run holds deleted still: their deletion time falls in the run's window
// (restoreRunRows). left is how many others of them are deleted, again since,
// which stay deleted. An item of the run purged since is passed over, never a
// reason to leave the rest of the run archived.
func undoRows(ctx context.Context, entityType string, ids []string, run archiveWindow) (restored int, left int, err error) {
	ops, registered := entityRegistry[entityType]
	if !registered || !archiveModels.Archivable(entityType) {
		return 0, 0, fmt.Errorf("%w: %q", ErrUnknownArchiveKind, entityType)
	}
	n, err := restoreRunRows(ctx, entityType, ids, run.From, run.To)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/UndoArchiveJob Failed to restore the %s its run holds deleted err: %+v", entityType, err)
		return 0, 0, err
	}
	restored, err = followRows(ctx, entityType, ops, ids)
	return restored, int(n), err
}

// undoDocs brings back the docs of these ids, an archive run's own, that the
// run holds deleted still (docDomain restoreFilter); left is how many others
// of them are deleted, by their owners or a later run since, which stay
// deleted. They are counted as they are before the restore, which takes none
// of them.
func undoDocs(ctx context.Context, ids []string, run archiveWindow) (restored int, left int, err error) {
	docs, err := docsDeletion(ctx, ids)
	if err != nil {
		return 0, 0, err
	}
	left = deletedSinceRun(docs, run)
	restored, err = restoreDocs(ctx, ids, &run)
	return restored, left, err
}

// deletedSinceRun is how many of these docs are deleted and not by the run:
// not archived, or at a time outside its window. Pure.
func deletedSinceRun(docs []*dgraphStruct.DgraphDoc, run archiveWindow) int {
	n := 0
	for _, d := range docs {
		if d == nil || !helpers.IsSoftDeleted(d.DeletedAt) {
			continue
		}
		if !helpers.IsSoftDeleted(d.ArchivedAt) || d.DeletedAt.Before(run.From) || d.DeletedAt.After(run.To) {
			n++
		}
	}
	return n
}

// archiveWindow is an archive run's window, from its start to its end, both
// included (docDomain.ArchivedBetween; archiveModels.UndoRun).
type archiveWindow = docDomain.ArchivedBetween

// ErrNoRunWindow refuses an undo of a run with no record of when it ran: what
// is still its own can't be told from what was deleted again since. Every run
// records both ends (archiveModels.UndoRun), so this is a hand-edited row.
var ErrNoRunWindow = errors.New("this run has no record of when it ran, so nothing of it was restored")

// ErrUndoUnderWay refuses an undo of a run whose undo is at work now, begun
// by another request: a second one did the whole run's work again.
var ErrUndoUnderWay = errors.New("this run is being restored already")

// UndoArchiveJob reverses an archive run by restoring the exact items it
// archived (archive_job_items, or the legacy metadata.archived_ids blob for
// runs before migration 68) that it holds deleted still, and answers how many
// it restored and how many it left. An item's current deletion is the run's
// own when its deletion time falls in the run's window, from its start to
// its end; one restored and deleted again since, by a later run or by hand,
// has a later time and stays deleted, counted in left (MAIN's ruling, 9 Dec
// 2026: undoing an old run took back a later run's work).
//
// Once begun, it goes on to the end on a context of its own, bounded by
// archiveModels.UndoDeadline. It ran inside the admin's request, and the web
// stops waiting at 30 s, so a big run's undo was cut part way: every row live
// in Postgres, the rest still deleted in the graph the app reads, the run
// still "completed", and Undo again restored nothing (REGRESSION-AUDIT R3, 23
// Oct 2026). Now the run reads "partial" from the moment its undo begins
// until it is undone ("cancelled"); one that fails stays "partial", with why,
// and Undo finishes it. While an undo is at work, another waits for it
// (ErrUndoUnderWay).
func UndoArchiveJob(ctx context.Context, jobId uuid.UUID) (restored int, left int, err error) {
	job, found, err := archiveModels.UndoJob(ctx, jobId)
	if err == nil && !found {
		err = sql.ErrNoRows
	}
	if err != nil {
		return 0, 0, fmt.Errorf("archive job not found: %w", err)
	}
	entityType := job.EntityType
	if job.Status != "completed" && job.Status != "partial" {
		return 0, 0, fmt.Errorf("archive job is not in completed state")
	}
	if !entitySupportsUndo[entityType] {
		return 0, 0, fmt.Errorf("undo not supported for entity type: %s", entityType)
	}
	if job.StartedAt == nil || job.CompletedAt == nil {
		return 0, 0, ErrNoRunWindow
	}
	run := archiveWindow{From: *job.StartedAt, To: *job.CompletedAt}

	idStrs, err := loadArchiveJobItems(ctx, jobId, job.Metadata)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to load archive job items: %w", err)
	}
	if len(idStrs) == 0 {
		return 0, 0, fmt.Errorf("no archived item ids found for job (was this job archived before exact-id tracking was enabled?)")
	}
	// The run's own ids, as its kind reads them: one that doesn't read (a
	// hand-edited row) is passed over rather than holding up the rest.
	ids := make([]string, 0, len(idStrs))
	for _, idStr := range idStrs {
		if id, ok := entityRegistry[entityType].ParseID(idStr); ok {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return 0, 0, fmt.Errorf("no valid archived item ids found")
	}
	if err := checkRunningArchiveJob(ctx, entityType); err != nil {
		return 0, 0, err
	}

	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), archiveModels.UndoDeadline)
	defer cancel()
	claimed, err := archiveModels.ClaimUndo(work, jobId)
	if err != nil {
		helpers.LogErrorWithContext(work, "business/UndoArchiveJob failed to begin undoing run %s: %v", jobId, err)
		return 0, 0, err
	}
	if !claimed {
		underWay, err := archiveModels.UndoUnderWay(work, jobId)
		if err != nil {
			return 0, 0, fmt.Errorf("failed to read whether run %s is being undone: %w", jobId, err)
		}
		if underWay {
			return 0, 0, ErrUndoUnderWay
		}
		return 0, 0, fmt.Errorf("archive job is not in completed state")
	}
	// The admins' other screens read the runs again and show it restoring.
	publishUndoStatus(jobId, entityType, "partial", nil)

	if entityType == "docs" {
		restored, left, err = undoDocs(work, ids, run)
	} else {
		restored, left, err = undoRows(work, entityType, ids, run)
	}
	finishUndo(work, jobId, entityType, restored, err)
	return restored, left, err
}

// finishUndo records how an undo ended, and tells the admins' screens as
// finalizeJob does for a run: undone, or still partly undone, with why.
func finishUndo(ctx context.Context, jobId uuid.UUID, entityType string, restored int, undoErr error) {
	status := "cancelled"
	if undoErr != nil {
		status = "partial"
		helpers.LogErrorWithContext(ctx, "business/UndoArchiveJob stopped undoing %s run %s with %d restored: %v", entityType, jobId, restored, undoErr)
	}
	if err := archiveModels.FinishUndo(ctx, jobId, undoErr); err != nil {
		helpers.LogErrorWithContext(ctx, "business/UndoArchiveJob failed to record how undoing run %s ended: %v", jobId, err)
	}
	publishUndoStatus(jobId, entityType, status, undoErr)
}

// publishUndoStatus tells the admins' screens where a run's undo stands: begun
// or stopped ("partial"), or undone ("cancelled").
func publishUndoStatus(jobId uuid.UUID, entityType, status string, undoErr error) {
	mqttPayload := &mqttStruct.MqttArchiveJobStatus{JobId: jobId.String(), EntityType: entityType, Status: status}
	if undoErr != nil {
		mqttPayload.ErrorMessage = undoErr.Error()
	}
	helpers.GoSafeNamed("mqttBusiness.PublishArchiveJobStatus", func() { mqttBusiness.PublishArchiveJobStatus(mqttPayload) })
}

// ArchivedItem represents a single archived item for the restore UI.
type ArchivedItem struct {
	Id         string    `json:"id"`
	Name       string    `json:"name"`
	ArchivedAt time.Time `json:"archived_at"`
}

// GetRecentlyArchivedItems returns items archived in the last 30 days for browsing.
func GetRecentlyArchivedItems(ctx context.Context, entityType string, limit int, offset int) ([]*ArchivedItem, int64, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}

	label, ok := entityLabels[entityType]
	if !ok {
		return nil, 0, fmt.Errorf("unsupported entity type: %s", entityType)
	}

	switch entityType {
	case "posts", "chats", "tasks", "attachments":
		// supported
	case "docs":
		return getRecentlyArchivedDocs(ctx, limit, offset, label)
	case "recordings":
		return getRecentlyArchivedRecordings(ctx, limit, offset, label)
	default:
		return nil, 0, fmt.Errorf("unsupported entity type: %s", entityType)
	}

	cutoff := time.Now().AddDate(0, 0, -30)
	rows, total, err := archivedRows(ctx, entityType, cutoff, limit, offset)
	if err != nil {
		return nil, 0, err
	}

	var items []*ArchivedItem
	for _, r := range rows {
		item := ArchivedItem{Id: r.ID, ArchivedAt: r.At}
		item.Name = fmt.Sprintf("%s · %s (%s)", label, item.ArchivedAt.Format("Jan 02, 3:04 PM"), item.Id[:8])
		items = append(items, &item)
	}

	return items, total, nil
}

// The restore list's reads of docs: production wiring, which tests replace.
var (
	recentlyDeletedDocs = docDomain.GetRecentlyArchivedDocs
	docsCouldRead       = docDomain.DocsCouldReadFor
)

// getRecentlyArchivedDocs lists the docs deleted in the last 30 days for the
// admin asking (the request's user, in ctx). A private doc they may not read
// shows as "Private doc" with its owner, never its title: an admin restores
// docs, which doesn't make every doc theirs to read. Decided by the doc read
// rule with the deletion set aside (domain/Doc CouldRead, which business/Doc
// decides by; this package can't import business/Doc, which depends on it).
// A doc the rule can't be asked about (the graph didn't answer, or no one is
// asking) shows as private too.
func getRecentlyArchivedDocs(ctx context.Context, limit, offset int, label string) ([]*ArchivedItem, int64, error) {
	cutoff := time.Now().AddDate(0, 0, -30).Format(time.RFC3339)
	docs, total, err := recentlyDeletedDocs(ctx, cutoff, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	ids := make([]string, 0, len(docs))
	for _, d := range docs {
		if d != nil && d.Uuid != "" {
			ids = append(ids, d.Uuid)
		}
	}
	readable := map[string]bool{}
	if viewer, _ := askingUser(ctx); viewer != "" && len(ids) > 0 {
		if got, rerr := docsCouldRead(ctx, ids, viewer); rerr != nil {
			helpers.LogErrorWithContext(ctx, "business/getRecentlyArchivedDocs could not ask who may read the docs, so no title is shown: %v", rerr)
		} else {
			readable = got
		}
	}
	items := make([]*ArchivedItem, 0, len(docs))
	for _, d := range docs {
		if d == nil || d.Uuid == "" || !helpers.IsSoftDeleted(d.DeletedAt) {
			continue
		}
		items = append(items, &ArchivedItem{
			Id:         d.Uuid,
			Name:       docRestoreName(d, readable[strings.ToLower(d.Uuid)]),
			ArchivedAt: *d.DeletedAt,
		})
	}
	return items, total, nil
}

// askingUser is who a request is for: their id and the name others see them
// by, "" for no one.
func askingUser(ctx context.Context) (id, name string) {
	u, ok := userModel.FromContext(ctx)
	if !ok || u == nil {
		return "", ""
	}
	id = u.UserDgraphInfo.Uuid
	if id == "" && u.UserPostgresInfo.Id != uuid.Nil {
		id = u.UserPostgresInfo.Id.String()
	}
	return id, u.UserDgraphInfo.DisplayName()
}

// docRestoreName is how a doc reads in the restore list: its title, and, for
// one its owner deleted rather than one the retention archived, who deleted
// it, so an admin bringing it back knows they are undoing someone's choice.
// The list named every doc "Document · <time> (<id>)", and mixed docs owners
// deleted in with archived ones. A doc the admin may not read (readable
// false) is "Private doc" and whose it is, never its title; the list's time
// says when it went. Pure.
func docRestoreName(d *dgraphStruct.DgraphDoc, readable bool) string {
	title := strings.TrimSpace(d.Title)
	if title == "" {
		title = "Untitled document"
	}
	if !readable {
		title = "Private doc"
	}
	owner := d.CreatedBy.DisplayName()
	if helpers.IsSoftDeleted(d.ArchivedAt) {
		if !readable && owner != "" {
			return title + " · owned by " + owner
		}
		return title
	}
	if owner == "" {
		owner = "its owner"
	}
	return title + " · deleted by " + owner
}

// recentlyArchivedRecordings is the restore list's read of recordings:
// production wiring, which tests replace.
var recentlyArchivedRecordings = recordingDomain.GetRecentlyArchivedRecordings

// getRecentlyArchivedRecordings lists the recordings deleted in the last 30
// days that the admin asking may bring back (archiveReachOf), and how many.
func getRecentlyArchivedRecordings(ctx context.Context, limit, offset int, label string) ([]*ArchivedItem, int64, error) {
	cutoff := time.Now().AddDate(0, 0, -30).Format(time.RFC3339)
	reach, err := archiveReachOf(ctx, cutoff)
	if err != nil {
		return nil, 0, err
	}
	recs, total, err := recentlyArchivedRecordings(ctx, cutoff, reach, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	items := make([]*ArchivedItem, 0, len(recs))
	for _, r := range recs {
		// Only what a restore takes back: a key of a recording's shape.
		if !helpers.IsRecordingKey(r.EgressId) || !helpers.IsSoftDeleted(r.DeletedAt) {
			continue
		}
		items = append(items, &ArchivedItem{
			Id:         r.EgressId,
			Name:       recordingRestoreName(label, r.EgressId, *r.DeletedAt),
			ArchivedAt: *r.DeletedAt,
		})
	}
	return items, total, nil
}

// recordingRestoreName is how a recording reads in the restore list: a call's
// transcript-only node says it is the call's transcript, by its session, not
// "Recording · ... (call-RM_)"; a recording, by its egress id. Pure.
func recordingRestoreName(label, key string, at time.Time) string {
	short := key
	if helpers.IsCallSessionKey(key) {
		label, short = "Call transcript", helpers.CallSessionID(key)
	}
	return fmt.Sprintf("%s · %s (%s)", label, at.Format("Jan 02, 3:04 PM"), short[:min(8, len(short))])
}

// restoreRecordings brings these recordings back by their keys, in the graph
// and then in search, and answers how many.
func restoreRecordings(ctx context.Context, keys []string) (int, error) {
	// Synchronous data-path restore.
	if err := restoreRecordingNodes(ctx, keys); err != nil {
		return 0, err
	}
	// Search follows in the background, by the registry's own restore (it
	// spelled the same cascade out here).
	entityRegistry["recordings"].OpenSearchRestoreFn(keys)
	return len(keys), nil
}

// The doc restore's reads and writes: production wiring, which tests replace.
var (
	docsDeletion    = docDomain.GetDocsDeletion
	restoreDocNodes = docDomain.BulkRestoreDocs
	turnOffDocLinks = func(ctx context.Context, docUUID string) (int64, error) {
		return guestModel.RevokeLiveForResource(ctx, guestModel.ResourceDoc, docUUID)
	}
	tellOwnerLinksOff = pushLinksOffNotice
	// ownerReads is the doc read rule, of many people at once.
	ownerReads = docBusiness.Readers
)

// restoreDocs brings deleted docs back, in the graph and then in search, and
// answers how many it restored (a live doc, or with run one the run doesn't
// hold deleted still, is left as it is and not counted).
//
// A doc its owner deleted comes back with its guest links off: the owner took
// it away from everyone, and its links, dead while it was deleted, opened it
// again to people outside the workspace without the owner's say. They are
// turned off before the restore, so a doc whose links can't be turned off
// stays deleted (and the error is answered), and the owner is told. A doc the
// retention archived keeps its links, whether a run is undone (run: only the
// docs that run holds deleted still, undoDocs) or an admin restores it from
// the list (run nil).
func restoreDocs(ctx context.Context, docUuids []string, run *archiveWindow) (int, error) {
	ownerDeleted := map[string]*dgraphStruct.DgraphDoc{}
	linksOff := map[string]int64{}
	var linksErr error
	if run == nil {
		docs, err := docsDeletion(ctx, docUuids)
		if err != nil {
			return 0, err
		}
		held := map[string]bool{}
		for _, d := range docs {
			if d == nil || d.Uuid == "" || !helpers.IsSoftDeleted(d.DeletedAt) || helpers.IsSoftDeleted(d.ArchivedAt) {
				continue // live, or archived by the retention
			}
			id := strings.ToLower(d.Uuid)
			n, err := turnOffDocLinks(ctx, id)
			if err != nil {
				helpers.LogErrorWithContext(ctx, "business/restoreDocs could not turn off the guest links of doc %s, so it stays deleted: %v", id, err)
				linksErr = fmt.Errorf("a doc its owner deleted was not restored: its guest links could not be turned off: %w", err)
				held[id] = true
				continue
			}
			ownerDeleted[id], linksOff[id] = d, n
		}
		if len(held) > 0 {
			kept := make([]string, 0, len(docUuids))
			for _, id := range docUuids {
				if !held[strings.ToLower(id)] {
					kept = append(kept, id)
				}
			}
			docUuids = kept
		}
	}
	restored, err := restoreDocNodes(ctx, docUuids, run)
	if len(restored) > 0 {
		docSearchRestore(restored)
		byID, byName := askingUser(ctx)
		for _, id := range restored {
			id = strings.ToLower(id)
			d, ok := ownerDeleted[id]
			if !ok || linksOff[id] == 0 {
				continue // no link went
			}
			if o := docDomain.OwnerOf(d); o == nil || o.Uuid == "" || o.Uuid == byID {
				continue // no one but who restored it to tell
			}
			tellOwnerLinksOff(ctx, d, linksOff[id], byName)
		}
	}
	if err == nil {
		err = linksErr
	}
	return len(restored), err
}

// pushLinksOffNotice tells a doc's owner (after a hand-over, the new one:
// docDomain.OwnerOf), on their devices, that someone restored the doc they
// deleted and turned its guest links off (linksOffNotice says what), when they
// may read it now (business/Doc Readers): its title goes to nobody else, and
// to nobody when that can't be said. Nothing told an owner about a restore;
// push is the notice this package can send (email, comments and the activity
// feed are in packages that depend on it). It opens the doc, as a push about a
// doc's comment does, and goes as every push does (notification.Deliver):
// through the push gate, with the desktop app's notice beside it, which a
// desktop-only owner had none of.
func pushLinksOffNotice(ctx context.Context, doc *dgraphStruct.DgraphDoc, links int64, byName string) {
	if doc == nil {
		return
	}
	owner := docDomain.OwnerOf(doc)
	if owner == nil || owner.Uuid == "" {
		return
	}
	can, err := ownerReads(ctx, doc.Uuid, []string{owner.Uuid})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/pushLinksOffNotice could not decide whether the owner of doc %s may read it, so nobody is told: %v", doc.Uuid, err)
		return
	}
	if !can[owner.Uuid] {
		return
	}
	title, body := linksOffNotice(byName, doc.Title, links)
	notificationBusiness.Deliver(ctx, []string{owner.Uuid}, map[string]string{
		firebaseInit.FIREBASE_PUSH_DATA_TYPE:    firebaseInit.FIREBASE_PUSH_DATA_TYPE_DOC_COMMENT,
		firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID: doc.Uuid,
		firebaseInit.FIREBASE_PUSH_DATA_TITLE:   title,
		firebaseInit.FIREBASE_PUSH_DATA_BODY:    body,
	}, "doc_restored:"+doc.Uuid+":"+strconv.FormatInt(time.Now().UnixNano(), 10))
}

// linksOffNotice is what a doc's owner is told when someone restores the doc
// they deleted and its guest links are turned off: who, which doc, and that
// guests get in again only when the owner shares it again. Pure.
func linksOffNotice(byName, title string, links int64) (heading, body string) {
	who := strings.TrimSpace(byName)
	if who == "" {
		who = "An admin"
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Untitled document"
	}
	off := "Its guest link was turned off"
	if links != 1 {
		off = fmt.Sprintf("Its %d guest links were turned off", links)
	}
	return "Your doc was restored", fmt.Sprintf("%s restored “%s”, which you deleted. %s; you can turn guest access back on by sharing it again.", who, title, off)
}

// docSearchRestore is the docs registry entry's search restore, named apart
// so restoreDocs need not read the registry while it is being built.
var docSearchRestore = docSearchFollows(makeOpenSearchRestore(docCascadeFields, docCascadeIndexes))

// StartAutoArchiver runs a background scheduler that executes archive jobs
// based on policies where auto_archive is true. Runs every hour after a 5-minute initial delay.
// The provided context is used for graceful shutdown.
func StartAutoArchiver(ctx context.Context) {
	helpers.GoSafeLoop("business/Archive/archiveBusiness:StartAutoArchiver", func() {
		time.Sleep(5 * time.Minute)
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				helpers.MessageLogs.InfoLog.Println("Auto-archiver shutting down")
				return
			case <-ticker.C:
				policies, err := GetArchivePolicies(ctx)
				if err != nil {
					helpers.LogErrorWithContext(ctx, "StartAutoArchiver failed to fetch policies: %v", err)
				} else {
					for _, policy := range policies {
						if policy.AutoArchive {
							helpers.MessageLogs.InfoLog.Printf("Auto-Archiver executing policy for %s", policy.EntityType)
							_, err := RunArchiveJob(ctx, policy.EntityType, nil)
							if err != nil {
								helpers.LogErrorWithContext(ctx, "StartAutoArchiver failed for %s: %v", policy.EntityType, err)
							}
						}
					}
					// Permanent removal runs on the same tick, after archiving,
					// for every policy that asks for it. Not gated on
					// auto_archive: what was archived by hand is due too.
					RunPurges(ctx, policies, time.Now())
				}
			}
		}
	})
}
