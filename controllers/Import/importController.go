// Package controllers exposes admin-only HTTP endpoints for the generic
// import pipeline. All routes assume the chi.Mux is wrapped with
// VerifyAuth + VerifyAdminAuthOnlyPostgres (router.go).
//
// URL shape:
//
//	/admin/import/providers                            — list installed
//	/admin/import/{provider}/jobs           POST       — create live-API job
//	/admin/import/{provider}/upload         POST       — multipart ZIP upload
//	/admin/import/{provider}/presign        POST       — presigned PUT
//	/admin/import/{provider}/finalize/{id}  POST       — after presigned PUT
//	/admin/import/{provider}/connect        POST       — token-based auth
//	/admin/import/{provider}/disconnect     POST       — revoke token
//	/admin/import/{provider}/discover       POST       — list source workspaces
//	/admin/import/jobs                                  — list across providers
//	/admin/import/jobs/{id}                             — get
//	/admin/import/jobs/{id}/plan            POST       — run the plan stage
//	/admin/import/jobs/{id}/run             POST       — start workers
//	/admin/import/jobs/{id}/cancel          POST
//	/admin/import/jobs/{id}/rollback        POST
//	/admin/import/jobs/{id}/staged-zip      DELETE
//	/admin/import/jobs/{id}/errors          GET
package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	importAdapter "github.com/akashc777/OneCamp/adapter/Import"
	importBusiness "github.com/akashc777/OneCamp/business/Import"
	importProvider "github.com/akashc777/OneCamp/business/Import/provider"
	importRun "github.com/akashc777/OneCamp/business/ImportRun"
	slackImportBusiness "github.com/akashc777/OneCamp/business/SlackImport"
	"github.com/akashc777/OneCamp/controllers/httpx"
	importDomain "github.com/akashc777/OneCamp/domain/Import"
	"github.com/akashc777/OneCamp/helpers"
	minioInit "github.com/akashc777/OneCamp/initializers/minioInit"
	importModels "github.com/akashc777/OneCamp/models/postgres/Import"
	userModel "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
	authService "github.com/akashc777/OneCamp/services/Auth"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
)

// uploadSizeCap defends against denial-of-disk by requiring operators
// to set IMPORT_MAX_BYTES if they need >5 GB.
const defaultUploadCap int64 = 5 * 1024 * 1024 * 1024

// ─── Rate limiting ─────────────────────────────────────────────────

// checkImportRateLimit is a thin wrapper around the registry-backed
// rate limiter. The action key encodes the operation name and any
// per-provider qualifier (e.g. "discover:trello") so the registry
// surfaces tractable per-action buckets.
func checkImportRateLimit(ctx context.Context, action string, userID uuid.UUID, max int) redisStore.RateLimitResult {
	return redisStore.AllowFixedWindow(ctx,
		registry.ImportRate,
		[]string{action, userID.String()},
		max,
	)
}

func writeRateLimitExceeded(w http.ResponseWriter, retryAfter int) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	helpers.WriteJSON(w, http.StatusTooManyRequests, helpers.Envolope{"error": "rate limit exceeded"})
}

// ─── Auth helper ───────────────────────────────────────────────────

// requireAdmin is httpx.RequireAdmin, as the pointer this package's
// handlers take.
func requireAdmin(w http.ResponseWriter, r *http.Request) (*userModel.UserInfo, bool) {
	u, ok := httpx.RequireAdmin(w, r)
	if !ok {
		return nil, false
	}
	return &u, true
}

// ─── Providers list ────────────────────────────────────────────────

// HandleListProviders returns metadata about every registered provider.
// Public to admins so the FE knows which providers are installed and
// what capabilities each has.
func HandleListProviders(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	out := make([]importAdapter.ProviderInfo, 0, 8)
	for _, name := range importProvider.Names() {
		p := importProvider.Get(name)
		if p == nil {
			continue
		}
		info := importAdapter.ProviderInfo{
			Name:             name,
			Sources:          p.SupportedSources(),
			Capabilities:     capabilityNames(p.Capabilities()),
			DefaultStatusMap: p.DefaultStatusMap(),
			DefaultPriority:  p.DefaultPriorityMap(),
		}
		if conn := importBusiness.OfferedSignIn(p); conn != nil {
			info.SignIn = &importAdapter.SignInInfo{Configured: conn.Configured(), Setup: conn.Setup, Optional: conn.Optional}
		}
		out = append(out, info)
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"providers": out})
}

func capabilityNames(c importProvider.Capability) []string {
	out := []string{}
	for bit, name := range capabilityNameMap {
		if c&bit != 0 {
			out = append(out, name)
		}
	}
	return out
}

var capabilityNameMap = map[importProvider.Capability]string{
	importProvider.CapTeams:        "teams",
	importProvider.CapProjects:     "projects",
	importProvider.CapTasks:        "tasks",
	importProvider.CapSubtasks:     "subtasks",
	importProvider.CapTaskComments: "task_comments",
	importProvider.CapAttachments:  "attachments",
	importProvider.CapChannels:     "channels",
	importProvider.CapDMs:          "dms",
	importProvider.CapMessages:     "messages",
	importProvider.CapReactions:    "reactions",
	importProvider.CapPages:        "pages",
	importProvider.CapBoards:       "boards",
	importProvider.CapTables:       "tables",
}

// ─── CreateJob (live-API) ──────────────────────────────────────────

// HandleCreateJob opens a new import_jobs row for a live-API source.
// No file upload is involved; the worker uses the per-user OAuth token
// stored via /connect or the OAuth callback.
func HandleCreateJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provName := chi.URLParam(r, "provider")
	if importProvider.Get(provName) == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "unknown provider"})
		return
	}

	if res := checkImportRateLimit(ctx, "create:"+provName, user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}

	var body importAdapter.CreateJobRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "invalid body"})
		return
	}
	body.SourceWorkspaceName = strings.TrimSpace(body.SourceWorkspaceName)
	if body.SourceWorkspaceName == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "source_workspace_name required"})
		return
	}
	source := body.Source
	if source == "" {
		source = importModels.SourceAPI
	}

	jobId := uuid.New()
	optionsJSON, _ := json.Marshal(body.Options)
	job := &importModels.Job{
		Id:                  jobId,
		Provider:            provName,
		SourceWorkspaceName: body.SourceWorkspaceName,
		Source:              source,
		Status:              importModels.StatusValidating,
		Options:             optionsJSON,
		TriggeredBy:         &user.UserPostgresInfo.Id,
	}
	if err := importModels.CreateJob(ctx, job); err != nil {
		if errors.Is(err, importModels.ErrConflictActiveJob) {
			helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
				"error": "another import is already active for this provider/workspace",
				"code":  "active_job",
			})
			return
		}
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}

	// Eager Validate: ping the provider with the saved token so a stale
	// or missing connection surfaces immediately rather than at Plan time.
	// Failure flips the job to 'failed' with a clear message; the FE
	// shows it next to the connection card.
	prov := importProvider.Get(provName)
	if prov != nil {
		opts := importProvider.JobOptions{}
		_ = json.Unmarshal(optionsJSON, &opts)
		if err := prov.Validate(ctx, job, opts); err != nil {
			msg := err.Error()
			_ = importModels.UpdateStatus(ctx, jobId, importModels.StatusFailed,
				strPtr("failed"), &msg)
			helpers.LogWarnWithContext(ctx,
				"Import.HandleCreateJob validate failed provider=%s job=%s err=%+v",
				provName, jobId, err)
			helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{
				"error":  err.Error(),
				"code":   "validate_failed",
				"job_id": jobId,
			})
			return
		}
	}
	helpers.WriteJSON(w, http.StatusCreated, helpers.Envolope{
		"job_id":                jobId,
		"provider":              provName,
		"source_workspace_name": body.SourceWorkspaceName,
	})
}

// ─── Upload + Presign + Finalize ───────────────────────────────────

// HandlePresignUpload returns a presigned PUT URL for ZIP-shaped
// providers (e.g., Trello board JSON, Notion ZIP). The client PUTs to
// MinIO directly, then calls /finalize.
func HandlePresignUpload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provName := chi.URLParam(r, "provider")
	if importProvider.Get(provName) == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "unknown provider"})
		return
	}
	if res := checkImportRateLimit(ctx, "presign:"+provName, user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}

	var body importAdapter.PresignRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "invalid body"})
		return
	}
	body.SourceWorkspaceName = strings.TrimSpace(body.SourceWorkspaceName)
	if body.SourceWorkspaceName == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "source_workspace_name required"})
		return
	}
	if body.FileSize <= 0 {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "file_size must be positive"})
		return
	}
	maxBytes := uploadCap()
	if body.FileSize > maxBytes {
		helpers.WriteJSON(w, http.StatusRequestEntityTooLarge, helpers.Envolope{
			"error":     uploadTooLarge(body.FileSize, maxBytes),
			"max_bytes": maxBytes,
		})
		return
	}

	source := body.Source
	if source == "" {
		source = importModels.SourceExportZip
	}

	jobId := uuid.New()
	bucket := stagedZipBucket()
	objectKey := fmt.Sprintf("imports/%s/%s/raw", provName, jobId)

	presigned, err := minioInit.MinioClient.PresignedPutObject(ctx, bucket, objectKey, time.Hour)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Import presign failed: %+v", err)
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": "presign failed"})
		return
	}

	rawKey := objectKey
	job := &importModels.Job{
		Id:                  jobId,
		Provider:            provName,
		SourceWorkspaceName: body.SourceWorkspaceName,
		Source:              source,
		RawObjectKey:        &rawKey,
		Status:              importModels.StatusPending,
		TriggeredBy:         &user.UserPostgresInfo.Id,
	}
	if err := importModels.CreateJob(ctx, job); err != nil {
		if errors.Is(err, importModels.ErrConflictActiveJob) {
			helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
				"error": "another import is already active for this provider/workspace",
				"code":  "active_job",
			})
			return
		}
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	helpers.WriteJSON(w, http.StatusCreated, importAdapter.PresignResponse{
		JobId:               jobId,
		Provider:            provName,
		SourceWorkspaceName: body.SourceWorkspaceName,
		RawObjectKey:        rawKey,
		UploadURL:           presigned.String(),
		ExpiresIn:           int64((time.Hour).Seconds()),
		Method:              http.MethodPut,
		Headers: map[string]string{
			"Content-Type": "application/octet-stream",
		},
	})
}

// HandleFinalizeUpload verifies the staged object exists and advances
// the job to 'validating' so the standard /plan endpoint can run.
func HandleFinalizeUpload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provName := chi.URLParam(r, "provider")
	if importProvider.Get(provName) == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "unknown provider"})
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	job, err := importModels.GetJob(ctx, jobId)
	if err != nil || job == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "job not found"})
		return
	}
	if job.Provider != provName {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "provider mismatch"})
		return
	}
	if job.TriggeredBy == nil || *job.TriggeredBy != user.UserPostgresInfo.Id {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"error": "not your upload"})
		return
	}
	if job.Status != importModels.StatusPending {
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "finalize requires a pending job",
			"code":  "invalid_status",
		})
		return
	}
	if job.RawObjectKey == nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": "missing raw_object_key"})
		return
	}
	bucket := stagedZipBucket()
	stat, err := minioInit.MinioClient.StatObject(ctx, bucket, *job.RawObjectKey, minio.StatObjectOptions{})
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
			"error": "uploaded object not found; presigned PUT did not succeed",
			"code":  "no_object",
		})
		return
	}
	if stat.Size <= 0 {
		_, _ = leavePending(ctx, jobId, importModels.StatusFailed, strPtr("uploaded object is empty"))
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "uploaded object is empty"})
		return
	}
	if stat.Size > uploadCap() {
		_ = minioInit.MinioClient.RemoveObject(ctx, bucket, *job.RawObjectKey, minio.RemoveObjectOptions{})
		_, _ = leavePending(ctx, jobId, importModels.StatusFailed, strPtr(uploadTooLarge(stat.Size, uploadCap())))
		helpers.WriteJSON(w, http.StatusRequestEntityTooLarge, helpers.Envolope{
			"error":     uploadTooLarge(stat.Size, uploadCap()),
			"max_bytes": uploadCap(),
			"actual":    stat.Size,
		})
		return
	}

	// Eager Validate before flipping to 'validating'. For ZIP-shaped
	// providers this is a cheap structural check (e.g. board JSON
	// decodes, has an id). Surfacing this synchronously gives the FE
	// a clean error instead of waiting for Plan to fail deep in the
	// pipeline.
	prov := importProvider.Get(provName)
	if prov != nil {
		opts := importProvider.JobOptions{}
		_ = json.Unmarshal(job.Options, &opts)
		if err := prov.Validate(ctx, job, opts); err != nil {
			msg := err.Error()
			_, _ = leavePending(ctx, jobId, importModels.StatusFailed, &msg)
			helpers.LogWarnWithContext(ctx,
				"Import.HandleFinalizeUpload validate failed provider=%s job=%s err=%+v",
				provName, jobId, err)
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{
				"error":  err.Error(),
				"code":   "validate_failed",
				"job_id": jobId,
			})
			return
		}
	}

	moved, err := leavePending(ctx, jobId, importModels.StatusValidating, nil)
	switch {
	case errors.Is(err, importModels.ErrConflictActiveJob):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "another import is already active for this provider/workspace",
			"code":  "active_job",
		})
		return
	case err != nil:
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	case !moved:
		p := importBusiness.JobChanged
		helpers.WriteJSON(w, p.Status, helpers.Envolope{"error": p.Msg, "code": p.Code})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"job_id": jobId,
		"size":   stat.Size,
	})
}

// leavePending moves a job waiting for its upload on to status (its stage
// named the same), and reports whether it did. From pending only: an import
// discarded while its file uploaded was brought back to waiting, or failed,
// by the upload finishing.
func leavePending(ctx context.Context, jobId uuid.UUID, status string, errMsg *string) (bool, error) {
	return importModels.UpdateStatusFrom(ctx, jobId, []string{importModels.StatusPending}, status, strPtr(status), errMsg)
}

// ─── Plan / Run / Cancel / Rollback / Get ──────────────────────────

// HandlePlan delegates to importBusiness.BuildPlan and persists any
// operator-confirmed status / priority mappings.
func HandlePlan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	job, err := importModels.GetJob(ctx, jobId)
	if err != nil || job == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "job not found"})
		return
	}
	if refuseMemberRead(w, job) {
		return
	}
	switch job.Status {
	case importModels.StatusValidating, importModels.StatusPlanned:
	case importModels.StatusFailed:
		// The lease first: the run that failed may still be ending, and
		// planning it again wrote its options and chunks under that run's
		// workers. Held until the plan is stored; planning starts no run.
		lease, err := importRun.Take(jobId)
		if err != nil {
			writeRunAlive(w)
			return
		}
		defer lease.Release()
		// Planned again: back to waiting first, or what stands in the way.
		if problem := importBusiness.PlanAgain(ctx, job); problem != nil {
			helpers.WriteJSON(w, problem.Status, helpers.Envolope{"error": problem.Msg, "code": problem.Code})
			return
		}
	default:
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "Only an import waiting to be planned, or one that failed, can be planned.",
			"code":  "invalid_status",
		})
		return
	}
	var body importAdapter.PlanRequest
	_ = json.NewDecoder(r.Body).Decode(&body)
	if !keepChoices(ctx, w, jobId, body.Options, body.StatusMappings, body.PriorityMappings) {
		return
	}
	plan, err := importBusiness.BuildPlan(ctx, jobId)
	if err != nil {
		if errors.Is(err, importModels.ErrJobChanged) {
			p := importBusiness.JobChanged
			helpers.WriteJSON(w, p.Status, helpers.Envolope{"error": p.Msg, "code": p.Code})
			return
		}
		if errors.Is(err, importModels.ErrConflictActiveJob) {
			helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
				"error": "Another import of this workspace is waiting or running. Finish or discard it first.",
				"code":  "active_job",
			})
			return
		}
		problem := importBusiness.DescribePlanError(ctx, job, err)
		helpers.WriteJSON(w, problem.Status, helpers.Envolope{"error": problem.Msg, "code": problem.Code})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, plan)
}

// HandleRun starts the orchestrator for a planned (or failed-and-retry) job.
func HandleRun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if res := checkImportRateLimit(ctx, "run", user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	job, err := importModels.GetJob(ctx, jobId)
	if err != nil || job == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "job not found"})
		return
	}
	if refuseMemberRead(w, job) {
		return
	}
	if job.Status != importModels.StatusPlanned && job.Status != importModels.StatusFailed {
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "run requires a planned or failed job",
			"code":  "invalid_status",
		})
		return
	}
	// The lease before the options and mappings: a run refused because the
	// last one is still ending leaves them as they were.
	// Given back however this ends, unless the run starts (it gives it back).
	lease, err := importRun.Take(jobId)
	if err != nil {
		writeRunAlive(w)
		return
	}
	defer lease.Release()
	var body importAdapter.RunRequest
	_ = json.NewDecoder(r.Body).Decode(&body)
	var options importAdapter.JobOptions
	if body.Options != nil {
		options = *body.Options
	}
	if !keepChoices(ctx, w, jobId, options, body.StatusMappings, body.PriorityMappings) {
		return
	}
	if !startRunning(w, r, lease, jobId, user, []string{importModels.StatusPlanned, importModels.StatusFailed}) {
		return
	}
	helpers.WriteJSON(w, http.StatusAccepted, helpers.Envolope{"job_id": jobId})
}

// keepChoices saves what an admin chose for an import (its options, and the
// status and priority each of the source's maps to; one left nil stays as it
// was) before it is planned or run, and reports whether it did. When it
// couldn't, it answers which choice wasn't kept (importBusiness.KeepChoices),
// and the import is left as it was. Plan and run both keep them through it.
func keepChoices(ctx context.Context, w http.ResponseWriter, jobId uuid.UUID, options importAdapter.JobOptions, statuses, priorities map[string]string) bool {
	c := importBusiness.Choices{StatusMappings: statuses, PriorityMappings: priorities}
	if options != nil {
		raw, err := json.Marshal(options)
		if err != nil {
			helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"code": "choice_refused", "msg": "This import's options couldn't be read."})
			return false
		}
		c.Options = raw
	}
	err := importBusiness.KeepChoices(ctx, jobId, c)
	if err == nil {
		return true
	}
	if !helpers.WriteRefusal(w, err) {
		helpers.WriteRetryLater(w, "Couldn't save what was chosen for this import.")
	}
	return false
}

// startRunning moves the job to running from one of from and starts its run
// under lease, writing why not when it can't: its last run still ending, its
// label taken by another import, or the job changed in the meantime. Reports
// whether the job is running now.
func startRunning(w http.ResponseWriter, r *http.Request, lease *importRun.Lease, jobId uuid.UUID, user *userModel.UserInfo, from []string) bool {
	started, err := lease.Start(r.Context(), from,
		func() { importBusiness.RunImport(context.Background(), jobId, user) })
	return answerStart(w, r, jobId, started, err)
}

// writeRunAlive answers a start refused because the job's last run is still
// ending (importRun.ErrRunAlive).
func writeRunAlive(w http.ResponseWriter) {
	helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
		"error": "The last run of this import is still stopping. Try again in a moment.",
		"code":  "run_alive",
	})
}

// answerStart writes why a start did not happen, and reports whether it did.
func answerStart(w http.ResponseWriter, r *http.Request, jobId uuid.UUID, started bool, err error) bool {
	switch {
	case errors.Is(err, importRun.ErrRunAlive):
		writeRunAlive(w)
		return false
	case errors.Is(err, importModels.ErrConflictActiveJob):
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "Another import of this workspace is waiting or running. Finish or discard it first.",
			"code":  "active_job",
		})
		return false
	case err != nil:
		helpers.LogErrorWithContext(r.Context(), "Import.startRunning job=%s err=%+v", jobId, err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"error": "Couldn't start the import. Try again."})
		return false
	case !started:
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "This import changed in the meantime. Refresh and try again.",
			"code":  "invalid_status",
		})
		return false
	}
	return true
}

// HandleCancel signals a running import to stop.
func HandleCancel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if res := checkImportRateLimit(ctx, "cancel", user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	if err := importBusiness.CancelImport(ctx, jobId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": err.Error()})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"ok": true})
}

// HandleRollback walks the id_map and soft-deletes everything created
// by this import. Strongly destructive; rate-limited heavily.
func HandleRollback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if res := checkImportRateLimit(ctx, "rollback", user.UserPostgresInfo.Id, 2); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	// The lease first: a run that has just been cancelled may still be ending,
	// its workers finishing the chunk they hold, and what they wrote after the
	// sweep would survive it.
	lease, err := importRun.Take(jobId)
	if err != nil {
		writeRunAlive(w)
		return
	}
	defer lease.Release()
	if err := importBusiness.RollbackImport(ctx, jobId); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": err.Error()})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"ok": true})
}

// HandleListJobs returns recent jobs across all providers, or a single
// provider if `?provider=…` is set. Supports `?limit` (default 50,
// max 200) and `?offset` for pagination.
func HandleListJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provider := r.URL.Query().Get("provider")
	limit := helpers.LimitParam(r.URL.Query(), 50, 200)
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if offset < 0 {
		offset = 0
	}
	jobs, err := importDomain.ListJobs(ctx, provider, limit, offset)
	if err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	views := jobViews(ctx, jobs, viewer.UserPostgresInfo.Id)
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{
		"jobs":   views,
		"limit":  limit,
		"offset": offset,
	})
}

// HandleGetJob returns the full view of a single job.
func HandleGetJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	j, err := importModels.GetJob(ctx, jobId)
	if err != nil || j == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "job not found"})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, jobViews(ctx, []*importModels.Job{j}, viewer.UserPostgresInfo.Id)[0])
}

// HandleImportPeople returns who an import brought across that the admin can
// invite now, how many it can't and why, and the plan's room for them. The
// invitations themselves go through the workspace's invitation endpoint, one
// per person, so each has the seat check, the email and the link every
// invitation has.
func HandleImportPeople(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, ok := requireAdmin(w, r); !ok {
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	if job, err := importModels.GetJob(ctx, jobId); err != nil || job == nil {
		if errors.Is(err, importModels.ErrJobNotFound) {
			helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "This import is no longer here."})
			return
		}
		helpers.LogErrorWithContext(ctx, "Import.HandleImportPeople get job=%s err=%+v", jobId, err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"error": "Couldn't load the people from this import. Try again."})
		return
	}
	people, err := importBusiness.PeopleToInvite(ctx, jobId)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Import.HandleImportPeople job=%s err=%+v", jobId, err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"error": "Couldn't load the people from this import. Try again."})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, people)
}

// HandleImportOutcomes returns how the caller's recent imports ended, the ones
// they haven't dismissed: what the admin banner shows.
func HandleImportOutcomes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	outcomes, err := importBusiness.OutcomesFor(ctx, user.UserPostgresInfo.Id, time.Now())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Import.HandleImportOutcomes err=%+v", err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"error": "Couldn't load your imports. Try again."})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"outcomes": outcomes})
}

// HandleOutcomeSeen dismisses how an import ended, for the admin who started
// it, on every device they use.
func HandleOutcomeSeen(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	mine, err := importBusiness.MarkOutcomeSeen(ctx, jobId, user.UserPostgresInfo.Id, time.Now())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "Import.HandleOutcomeSeen job=%s err=%+v", jobId, err)
		helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{"error": "Couldn't dismiss that. Try again."})
		return
	}
	if !mine {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "This import is no longer here."})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"ok": true})
}

// HandleListErrors returns paginated error log entries. A member's own read's
// are shown to that member alone: they name the member's conversations.
func HandleListErrors(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	if j, err := importModels.GetJob(ctx, jobId); err == nil && j != nil &&
		!slackImportBusiness.ContentsShownTo(j.Options, j.TriggeredBy, viewer.UserPostgresInfo.Id) {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"errors": []any{}, "hidden": true})
		return
	}
	severity := r.URL.Query().Get("severity")
	limit := helpers.LimitParam(r.URL.Query(), 100, 500)
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	errs, err := importModels.ListErrors(ctx, jobId, severity, limit, offset)
	if err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"errors": errs})
}

// HandleDeleteStagedZip removes the staged file from MinIO. Idempotent.
func HandleDeleteStagedZip(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if res := checkImportRateLimit(ctx, "delete_zip", user.UserPostgresInfo.Id, 10); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	job, err := importModels.GetJob(ctx, jobId)
	if err != nil || job == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "job not found"})
		return
	}
	switch job.Status {
	case importModels.StatusRunning, importModels.StatusValidating, importModels.StatusPaused:
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "cannot delete staged zip while the job is active",
			"code":  "job_active",
		})
		return
	}
	// The lease first: a run that has just been cancelled or failed may still
	// be ending, or one may have started since the status was read, and either
	// reads the file.
	lease, err := importRun.Take(jobId)
	if err != nil {
		writeRunAlive(w)
		return
	}
	defer lease.Release()
	if err := importBusiness.DeleteStagedZip(ctx, jobId); err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"ok": true})
}

// ─── Connect / Disconnect (token-based providers) ──────────────────

// HandleConnect stores an encrypted access token for the calling admin.
// Used by Trello (API key + token), Asana PAT, Jira PAT, etc.
func HandleConnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provName := chi.URLParam(r, "provider")
	if provName == importModels.ProviderSlack {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "slack does not use token connect"})
		return
	}
	if importProvider.Get(provName) == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "unknown provider"})
		return
	}
	if res := checkImportRateLimit(ctx, "connect:"+provName, user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}

	var body importAdapter.ConnectRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "invalid body"})
		return
	}
	body.AccessToken = strings.TrimSpace(body.AccessToken)
	if body.AccessToken == "" {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"error": "access_token required"})
		return
	}
	tok := &importModels.Token{
		Provider:     provName,
		OwnerUserId:  user.UserPostgresInfo.Id,
		AccessToken:  body.AccessToken,
		RefreshToken: body.RefreshToken,
	}
	if body.SourceAccountId != "" {
		tok.SourceAccountId = &body.SourceAccountId
	}
	if body.SourceAccountName != "" {
		tok.SourceAccountName = &body.SourceAccountName
	}
	if body.Scopes != "" {
		tok.Scopes = &body.Scopes
	}
	if body.ExpiresAtUnix > 0 {
		t := time.Unix(body.ExpiresAtUnix, 0)
		tok.ExpiresAt = &t
	}
	if len(body.Metadata) > 0 {
		md, _ := json.Marshal(body.Metadata)
		tok.Metadata = md
	}
	// Ask the provider what the token can see before saving it: a token it
	// refuses, or a site that can't be reached, is said now, in words, instead
	// of being saved as "connected" and failing at plan time.
	if _, problem := importBusiness.SaveConnection(ctx, importProvider.Get(provName), tok, siteOf(tok.Metadata)); problem != nil {
		helpers.LogWarnWithContext(ctx, "Import.HandleConnect failed provider=%s code=%s", provName, problem.Code)
		helpers.WriteJSON(w, problem.Status, helpers.Envolope{"error": problem.Msg, "code": problem.Code})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, importAdapter.ConnectResponse{
		Provider:          provName,
		SourceAccountName: body.SourceAccountName,
		ExpiresAt:         tok.ExpiresAt,
		Scopes:            tok.Scopes,
	})
}

// HandleDisconnect deletes the per-provider token row.
func HandleDisconnect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provName := chi.URLParam(r, "provider")
	if err := importModels.DeleteToken(ctx, provName, user.UserPostgresInfo.Id); err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	// Token gone → discovery cache must go too, otherwise a re-connect
	// to a different account would surface the previous user's data.
	_ = redisStore.Delete(ctx, registry.ImportDiscover, []string{provName, user.UserPostgresInfo.Id.String()})
	importProvider.InvalidateImportTokenSource(provName, user.UserPostgresInfo.Id)
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"ok": true})
}

// HandleListConnections returns the connections this admin has.
func HandleListConnections(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	tokens, err := importModels.ListTokens(ctx, user.UserPostgresInfo.Id)
	if err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"connections": tokens})
}

// ─── helpers ───────────────────────────────────────────────────────

// jobViews is the jobs as the screens show viewer them, their counts and
// mappings read for all of them at once (five statements in all, where it was
// five a job).
func jobViews(ctx context.Context, jobs []*importModels.Job, viewer uuid.UUID) []importAdapter.JobView {
	ids := make([]uuid.UUID, len(jobs))
	for i, j := range jobs {
		ids[i] = j.Id
	}
	counts, _ := importModels.JobCounts(ctx, ids)
	status, priority, _ := importModels.JobMappings(ctx, ids)
	views := make([]importAdapter.JobView, 0, len(jobs))
	for _, j := range jobs {
		views = append(views, jobToView(j, counts[j.Id], status[j.Id], priority[j.Id], viewer))
	}
	return views
}

// jobToView is a job as viewer is shown it: all of it, but for a member's own
// read of their Slack DMs, which anyone else is shown without what's in it
// (business/SlackImport member_view.go).
func jobToView(j *importModels.Job, c importModels.JobCount, status, priority map[string]string, viewer uuid.UUID) importAdapter.JobView {
	view := importAdapter.JobView{
		Id:                  j.Id,
		Provider:            j.Provider,
		SourceWorkspaceName: j.SourceWorkspaceName,
		Source:              j.Source,
		Status:              j.Status,
		Stage:               j.Stage,
		StartedAt:           j.StartedAt,
		CompletedAt:         j.CompletedAt,
		ErrorMessage:        j.ErrorMessage,
		TriggeredBy:         j.TriggeredBy,
		CreatedAt:           j.CreatedAt,
		UpdatedAt:           j.UpdatedAt,
		Progress:            j.Progress,
	}
	_ = json.Unmarshal(j.Options, &view.Options)
	if len(j.Plan) > 0 {
		var plan importProvider.Plan
		if err := json.Unmarshal(j.Plan, &plan); err == nil {
			view.Plan = &plan
		}
	}
	view.ChunksTotal, view.ChunksDone, view.ChunksFailed = c.ChunksTotal, c.ChunksDone, c.ChunksFailed
	view.ItemsImported, view.ErrorsTotal = c.ItemsImported, c.ErrorsTotal
	view.StatusMappings, view.PriorityMappings = status, priority
	if !slackImportBusiness.ContentsShownTo(j.Options, j.TriggeredBy, viewer) {
		view.Plan = nil
		view.ErrorMessage = slackImportBusiness.HiddenFailure(view.ErrorMessage)
		view.Progress = slackImportBusiness.HiddenProgress(view.Progress)
	}
	return view
}

// refuseMemberRead answers 409, and true, for a member's own read of their
// Slack DMs: it plans and runs itself, as its member, and an admin's plan, run
// or retry of it would bring it in as the admin, with options of theirs.
func refuseMemberRead(w http.ResponseWriter, job *importModels.Job) bool {
	if !slackImportBusiness.MemberRead(job.Options) {
		return false
	}
	helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{"msg": slackImportBusiness.MemberReadRefused, "code": "member_read"})
	return true
}

// siteOf is the address a self-addressed provider (Jira) was connected to,
// from its token's metadata, for saying which address couldn't be reached.
func siteOf(metadata json.RawMessage) string {
	var md struct {
		SiteURL string `json:"site_url"`
	}
	if len(metadata) > 0 {
		_ = json.Unmarshal(metadata, &md)
	}
	return strings.TrimRight(strings.TrimSpace(md.SiteURL), "/")
}

// uploadTooLarge is the answer for an upload over the cap, in sizes people
// read.
func uploadTooLarge(size, limit int64) string {
	return fmt.Sprintf("That file is %s, and this server takes uploads up to %s. "+
		"Whoever runs it can raise the limit (IMPORT_MAX_BYTES).", helpers.ReadableBytes(size), helpers.ReadableBytes(limit))
}

func uploadCap() int64 {
	if v := os.Getenv("IMPORT_MAX_BYTES"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultUploadCap
}

func stagedZipBucket() string {
	return importBusiness.StagedZipBucket()
}

func strPtr(s string) *string { return &s }

// HandleDiscover lists resources visible to the admin's connected
// provider token (Trello boards, Asana workspaces, Jira projects,
// Notion task databases, Todoist projects). Used by the FE to populate
// the "pick a workspace/board" dropdown when creating a new job.
//
// Returns 404 if the provider doesn't implement the optional
// Discoverer interface (e.g., Slack).
//
// Results are cached in Redis for 5 minutes per (provider, owner_user_id)
// to bound outbound API calls. Repeatedly opening the connect dialog
// — a common pattern when the admin is comparing providers — used to
// burn one Asana / Jira / Notion API roundtrip per click. The cache
// is invalidated on connect (token rotation) and disconnect (token
// removal) so a freshly-rotated token never serves stale results.
func HandleDiscover(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	provName := chi.URLParam(r, "provider")
	prov := importProvider.Get(provName)
	if prov == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "unknown provider"})
		return
	}
	disc, ok := prov.(importProvider.Discoverer)
	if !ok {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{
			"error": "provider does not support discovery",
			"code":  "no_discover",
		})
		return
	}
	if res := checkImportRateLimit(ctx, "discover:"+provName, user.UserPostgresInfo.Id, 30); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}

	// Cache fast path. Hits Redis only — no provider API call.
	var cached []importProvider.DiscoverItem
	if hit, _ := redisStore.GetJSON(ctx, registry.ImportDiscover, []string{provName, user.UserPostgresInfo.Id.String()}, &cached); hit {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"items": cached, "cached": true})
		return
	}

	tok, err := importModels.LoadToken(ctx, provName, user.UserPostgresInfo.Id)
	if err != nil {
		// No saved token, or one that can't be read any more, is
		// "not_connected", which the card answers with Reconnect: it was
		// "no_token", which the card didn't know, so the list showed an error
		// and nothing to do. A database that didn't answer is a 503.
		if !errors.Is(err, importModels.ErrTokenNotFound) && !errors.Is(err, importModels.ErrTokenUnreadable) {
			helpers.LogErrorWithContext(ctx, "Import discover could not load the token provider=%s err=%+v", provName, err)
			helpers.WriteJSON(w, http.StatusServiceUnavailable, helpers.Envolope{
				"error": "Couldn't read the saved connection just now. Try again in a moment.",
				"code":  "unavailable",
			})
			return
		}
		problem := importBusiness.DescribeProviderError(provName, "", err)
		helpers.WriteJSON(w, problem.Status, helpers.Envolope{"error": problem.Msg, "code": problem.Code})
		return
	}
	items, err := disc.Discover(ctx, user.UserPostgresInfo.Id.String(), tok)
	if err != nil {
		// Said in words, with a code the web app turns into "Reconnect" for a
		// refused token. Never a 401: the web app reads that as its own
		// session ending.
		problem := importBusiness.DescribeProviderError(provName, siteOf(tok.Metadata), err)
		helpers.LogWarnWithContext(ctx, "Import discover failed provider=%s code=%s", provName, problem.Code)
		helpers.WriteJSON(w, problem.Status, helpers.Envolope{"error": problem.Msg, "code": problem.Code})
		return
	}

	// Best-effort cache write. A Redis hiccup just means the next call
	// repeats the upstream API hit, not a correctness issue.
	_ = redisStore.SetJSON(ctx, registry.ImportDiscover, []string{provName, user.UserPostgresInfo.Id.String()}, items)

	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"items": items})
}

// HandleRetryFailedChunks resets every failed chunk in a job to
// pending with attempts=0, then re-runs the orchestrator if the job
// is in a terminal state. Used by an admin "retry stuck chunks"
// button when a transient upstream blip burned a chunk's retry budget.
//
// Status precondition: the job must NOT currently be running (we don't
// race the worker pool against the reset). Operators cancel first if
// needed.
func HandleRetryFailedChunks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	if res := checkImportRateLimit(ctx, "retry", user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}
	jobId, validID := helpers.UUIDParam(w, r, "jobId")
	if !validID {
		return
	}
	job, err := importModels.GetJob(ctx, jobId)
	if err != nil || job == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"error": "job not found"})
		return
	}
	if refuseMemberRead(w, job) {
		return
	}
	switch job.Status {
	case importModels.StatusRunning, importModels.StatusValidating, importModels.StatusPaused:
		helpers.WriteJSON(w, http.StatusConflict, helpers.Envolope{
			"error": "cannot retry while the job is active; cancel first",
			"code":  "job_active",
		})
		return
	}
	// The lease first: a run that has just been cancelled or failed may still
	// be ending, and chunks put back to pending under it would be claimed by
	// its workers as well as the new run's.
	// Given back however this ends, unless the run starts (it gives it back).
	lease, err := importRun.Take(jobId)
	if err != nil {
		writeRunAlive(w)
		return
	}
	defer lease.Release()
	n, err := importModels.RetryFailedChunks(ctx, jobId)
	if err != nil {
		helpers.WriteJSON(w, http.StatusInternalServerError, helpers.Envolope{"error": err.Error()})
		return
	}
	if n == 0 {
		helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"reset": 0, "rerun": false})
		return
	}
	// Flip job to running and kick a fresh orchestrator goroutine. The
	// orchestrator picks up only the (now-reset) pending chunks for
	// each stage, so completed work isn't redone.
	started, err := lease.Start(ctx, []string{importModels.StatusFailed, importModels.StatusCancelled, importModels.StatusCompleted},
		func() { importBusiness.RunImport(context.Background(), jobId, user) })
	if !answerStart(w, r, jobId, started, err) {
		return
	}
	helpers.WriteJSON(w, http.StatusAccepted, helpers.Envolope{"reset": n, "rerun": true})
}

// importOAuthRedirectURI is where a provider sends an admin back after they
// sign in: the API itself, so the session cookie comes with them (as the
// GitHub and apps sign-ins do).
func importOAuthRedirectURI() string {
	host := os.Getenv("BACKEND_DOMAIN")
	if host == "" {
		return "http://localhost:3000/admin/import/oauth/callback"
	}
	return "https://" + host + "/admin/import/oauth/callback"
}

// HandleOAuthURL handles GET /admin/import/{provider}/oauth-url: the page
// where the admin signs in to a provider that has no tokens to paste.
func HandleOAuthURL(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user, ok := requireAdmin(w, r)
	if !ok {
		return
	}
	prov := importProvider.Get(chi.URLParam(r, "provider"))
	if prov == nil {
		helpers.WriteNotFound(w, "unknown provider")
		return
	}
	if res := checkImportRateLimit(ctx, "connect:"+prov.Name(), user.UserPostgresInfo.Id, 5); !res.Allowed {
		writeRateLimitExceeded(w, res.RetryAfterSeconds())
		return
	}
	// ?site= is the address the admin named, for a sign-in that can reach
	// several (Atlassian's); none is fine when it reaches one.
	url, problem := importBusiness.StartOAuthConnect(ctx, prov, user.UserPostgresInfo.Id, importOAuthRedirectURI(), strings.TrimSpace(r.URL.Query().Get("site")))
	if problem != nil {
		// {"msg", "code"}: the one error shape, with what the app acts on.
		helpers.WriteJSON(w, problem.Status, helpers.Envolope{"msg": problem.Msg, "code": problem.Code})
		return
	}
	helpers.WriteJSON(w, http.StatusOK, helpers.Envolope{"url": url})
}

// HandleOAuthCallback handles GET /admin/import/oauth/callback, where the
// provider sends the admin back: the sign-in is saved, and the admin returns
// to the import page, which says how it went.
func HandleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	back := func(q string) {
		http.Redirect(w, r, authService.FrontendBaseURL()+"/app/admin?tab=import&"+q, http.StatusFound)
	}
	user, ok := httpx.UserFrom(r)
	if !ok || user == nil {
		back("connect_error=sign_in_expired")
		return
	}
	if r.URL.Query().Get("error") != "" {
		// The admin said no at the provider.
		back("connect_error=cancelled")
		return
	}
	prov, problem := importBusiness.FinishOAuthConnect(ctx, r.URL.Query().Get("state"), r.URL.Query().Get("code"), user.UserPostgresInfo.Id, importOAuthRedirectURI())
	if problem != nil {
		helpers.LogWarnWithContext(ctx, "Import.HandleOAuthCallback provider=%s code=%s", prov, problem.Code)
		back("connect_error=" + url.QueryEscape(problem.Code) + "&provider=" + url.QueryEscape(prov))
		return
	}
	back("connected=" + url.QueryEscape(prov))
}
