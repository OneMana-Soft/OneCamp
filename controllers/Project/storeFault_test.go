package controllers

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

// A read or a change of a project that the stores didn't answer is the
// server's fault: a 5xx to try again, never the asker's 4xx (ERRCODES-1,
// DESIGN-REVIEWER-10), and never a 404 forced for a fault (CODE-REVIEWER-905,
// M2). Every Project handler ERRCODES-1 changed is asked here while the graph,
// Postgres and Redis are down.
func TestAProjectChangeTheStoresDidNotAnswerIsTheServers(t *testing.T) {
	storesdown.Use(t)
	me := userModels.UserInfo{UserDgraphInfo: dgraphStruct.DgraphUser{Uid: "0x1", Uuid: uuid.NewString()}}
	project, team, file := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, c := range []struct {
		name    string
		handler http.HandlerFunc
		body    map[string]any
		params  map[string]string
	}{
		{"rename", UpdateProjectName, map[string]any{"project_uuid": project, "project_name": "Website"}, nil},
		{"new project", CreateProject, map[string]any{"project_name": "Website", "project_team_uuid": team}, nil},
		{"attach files", AddAttachmentToProjectDgraph, map[string]any{"project_uuid": project, "project_attachments": []map[string]any{{"attachment_uuid": file}}}, nil},
		{"remove a file", RemoveAttachmentFromProject, map[string]any{"attachment_obj_key": file}, nil},
		{"archive", ArchiveProject, map[string]any{"project_uuid": project}, nil},
		{"unarchive", UnArchiveProject, map[string]any{"project_uuid": project}, nil},
		{"the projects one admins", GetDgraphProjectListByAdminDgraphUID, nil, nil},
		{"its tasks", GetProjectTaskList, nil, map[string]string{"project_uuid": project}},
		{"its board", GetProjectTaskListForKanban, nil, map[string]string{"project_uuid": project}},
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
