package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/storesdown"
)

// A read or a change of a task that the stores didn't answer is the server's
// fault, so it is a 5xx, which the app says in its own words for a server
// problem and offers to try again. It was a 400 (DESIGN-REVIEWER-10), which
// the app shows as the person's own mistake ("That didn't work · Failed to
// update task name in dgraph"), with nothing in what they sent to correct;
// and a 404 forced for a fault (CODE-REVIEWER-905, M2) tells them the task
// is gone. Every Task handler ERRCODES-1 changed is asked here, with what it
// needs to reach a store, while the graph, Postgres and Redis are down.
func TestATaskChangeTheStoresDidNotAnswerIsTheServers(t *testing.T) {
	storesdown.Use(t)
	me := userModels.UserInfo{UserDgraphInfo: dgraphStruct.DgraphUser{Uid: "0x1", Uuid: uuid.NewString()}}
	task, project, comment, other := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	due := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	onTask := func(fields map[string]any) map[string]any {
		fields["task_uuid"], fields["task_project_uuid"] = task, project
		return fields
	}
	onComment := map[string]any{"task_comment_uuid": comment, "task_uuid": task, "task_comment_body": "<p>looks good</p>"}
	reaction := map[string]any{"comment_id": comment, "reaction_emoji_id": "1f44d", "reaction_dgraph_id": "0x9"}
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		body    map[string]any
		params  map[string]string
	}{
		{"rename", UpdateTaskName, onTask(map[string]any{"task_name": "Ship it"}), nil},
		{"status", UpdateTaskStatus, onTask(map[string]any{"task_status": "done"}), nil},
		{"priority", UpdateTaskPriority, onTask(map[string]any{"task_priority": "high"}), nil},
		{"tags", UpdateTaskLabel, onTask(map[string]any{}), nil},
		{"archive", ArchiveTask, onTask(map[string]any{}), nil},
		{"unarchive", UnArchiveTask, onTask(map[string]any{}), nil},
		{"description", UpdateTaskDesc, onTask(map[string]any{"task_description": "<p>the plan</p>"}), nil},
		{"due date", UpdateTaskDueDate, onTask(map[string]any{"task_due_date": due}), nil},
		{"start date", UpdateTaskStartDate, onTask(map[string]any{"task_start_date": due}), nil},
		{"dates", UpdateTaskDates, onTask(map[string]any{"task_start_date": due, "task_due_date": due}), nil},
		{"estimate", UpdateTaskEstimate, onTask(map[string]any{"task_estimate_minutes": 30}), nil},
		{"points", UpdateTaskPoints, onTask(map[string]any{"task_estimate_points": 3}), nil},
		{"assignee", UpdateTaskAssignee, onTask(map[string]any{"task_assignee_uuid": other}), nil},
		{"move", MoveTask, onTask(map[string]any{"task_status": "done", "before_task_uuid": other}), nil},
		{"new task", CreateTask, onTask(map[string]any{"task_name": "Write the post"}), nil},
		{"new subtask", CreateSubTask, onTask(map[string]any{"task_name": "Draft it"}), nil},
		{"attach files", AddAttachmentsToTask, onTask(map[string]any{"task_attachments": []map[string]any{{"attachment_uuid": other}}}), nil},
		{"remove a file", RemoveAttachmentFromTask, map[string]any{"attachment_obj_key": other, "task_uuid": task}, nil},
		{"new comment", CreateTaskComment, onComment, nil},
		{"edit a comment", UpdateTaskCommentBody, onComment, nil},
		{"delete a comment", DeleteTaskComment, onComment, nil},
		{"react to a comment", CreateOrUpdateReactionOnCommentTask, reaction, nil},
		{"take back a reaction", DeleteTaskCommentReaction, reaction, nil},
		{"activity", GetTaskActivityList, nil, map[string]string{"task_uuid": task}},
		{"one activity", GetTaskActivityInfo, nil, map[string]string{"task_uuid": task, "activity_uuid": other}},
		{"impact", TaskImpact, nil, map[string]string{"task_uuid": task}},
		{"link an issue", LinkTaskToGitHub, map[string]any{"url": "https://github.com/acme/web/issues/5"}, map[string]string{"task_uuid": task}},
		{"branch", CreateGitHubBranchForTask, map[string]any{"branch_name": "fix-login"}, map[string]string{"task_uuid": task}},
		{"pull request", CreateGitHubPRForTask, map[string]any{"title": "Fix login"}, map[string]string{"task_uuid": task}},
		{"retry the sync", RetryGitHubSync, nil, map[string]string{"task_uuid": task}},
	} {
		raw, _ := json.Marshal(c.body)
		rc := chi.NewRouteContext()
		for k, v := range c.params {
			rc.URLParams.Add(k, v)
		}
		ctx, cancel := context.WithTimeout(context.WithValue(context.WithValue(context.Background(), helpers.UserInfoContextKey, me), chi.RouteCtxKey, rc), 10*time.Second)
		rec := httptest.NewRecorder()
		c.handler(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(ctx))
		cancel()
		var body struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code < 500 || strings.HasPrefix(strings.ToLower(body.Msg), "failed to") {
			t.Errorf("%s while the stores don't answer: %d %q, want a 5xx in words for people", c.name, rec.Code, body.Msg)
		}
	}
}
