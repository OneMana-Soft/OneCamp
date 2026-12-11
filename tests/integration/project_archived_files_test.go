//go:build integration
// +build integration

package integration_test

// V-1491: an archived project takes no new files until it is restored.
// POST /project/addAttachment let a member of an archived project add a
// file, and the add then set the project's deleted_at to null in Postgres
// only, un-archiving it there while the graph still said archived. The
// upload into it passed too. Now the upload and the add are refused in the
// archived words, and adding a file never changes whether a project is
// archived.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestAnArchivedProjectTakesNoNewFiles$' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	adapter "github.com/akashc777/OneCamp/adapter/Project"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestAnArchivedProjectTakesNoNewFiles(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	startMinio(t)

	const live = "0001-01-01T00:00:00Z"
	ada, team, project := uuid.New(), uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'ada@example.test', 'ada', 'Ada', NOW(), NOW())`, []any{ada}},
		{`INSERT INTO teams (id, team_name, created_by) VALUES ($1, 'Core', $2)`, []any{team, ada}},
		{`INSERT INTO projects (id, project_name, team_id, created_by) VALUES ($1, 'Launch', $2, $3)`, []any{project, team, ada}},
	} {
		if _, err := env.PG.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	// Ada is the project's admin.
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:ada", "dgraph.type": "User", "user_uuid": ada.String(), "user_name": "ada", "user_deleted_at": live, "user_projects": []map[string]any{{"uid": "_:P"}}},
		{"uid": "_:P", "dgraph.type": "Project", "project_uuid": project.String(), "project_name": "Launch", "project_deleted_at": live,
			"project_members": []map[string]any{{"uid": "_:ada"}}, "project_admins": []map[string]any{{"uid": "_:ada"}}},
	})
	asAda := &userModels.UserInfo{
		UserPostgresInfo: userModels.User{Id: ada, EmailID: "ada@example.test"},
		UserDgraphInfo:   dgraphStruct.DgraphUser{Uid: uids["ada"], Uuid: ada.String(), UserName: "ada"},
	}
	upload := func(name string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, _ := mw.CreateFormFile("file", name)
		_, _ = part.Write([]byte("the brief"))
		_ = mw.WriteField("jsonData", fmt.Sprintf(`{"src_key":"project","src_value":%q}`, project.String()))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/uploadFile", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		var signedIn userModels.UserInfo
		signedIn.UserPostgresInfo = asAda.UserPostgresInfo
		rec := httptest.NewRecorder()
		userController.UploadFile(rec, req.WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, signedIn)))
		return rec
	}
	// A file uploaded while the project is live, then the project archived
	// (both stores, as ArchiveProjectUUID leaves them).
	rec := upload("early.txt")
	var up struct {
		ObjectUUID string `json:"object_uuid"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &up)
	if rec.Code != http.StatusOK || up.ObjectUUID == "" {
		t.Fatalf("the upload into the live project answered %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := env.PG.Exec(`UPDATE projects SET deleted_at = NOW() WHERE id = $1`, project); err != nil {
		t.Fatal(err)
	}
	dg.Mutate(t, map[string]any{"uid": uids["P"], "project_deleted_at": time.Now().UTC().Format(time.RFC3339)})
	archivedWords := func(what string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "archived") || !strings.Contains(rec.Body.String(), "Restore it first") {
			t.Errorf("%s: %d %s, want 403 in the archived words", what, rec.Code, rec.Body.String())
		}
	}
	stillArchived := func(what string) {
		t.Helper()
		var archived bool
		if err := env.PG.QueryRow(`SELECT deleted_at IS NOT NULL FROM projects WHERE id = $1`, project).Scan(&archived); err != nil || !archived {
			t.Errorf("%s: the project is no longer archived in Postgres (%v)", what, err)
		}
	}

	card, _ := json.Marshal(map[string]any{
		"project_uuid": project.String(),
		"project_attachments": []map[string]any{{
			"attachment_file_name": "early.txt", "attachment_obj_key": fmt.Sprint(time.Now().UnixMilli()), "attachment_uuid": up.ObjectUUID,
			"attachment_size": 9, "attachment_created_at": time.Now().UTC().Format(time.RFC3339Nano), "attachment_type": "document",
			"attachment_raw_type": "text/plain",
		}},
	})
	// The route refuses the add.
	archivedWords("POST /project/addAttachment to an archived project",
		call(t, projectController.AddAttachmentToProjectDgraph, http.MethodPost, "/project/addAttachment", asAda, string(card), nil))
	stillArchived("after the refused add")
	// And the add itself, however it is reached, never un-archives.
	var input adapter.CreateOrUpdateProjectInput
	if err := json.Unmarshal(card, &input); err != nil {
		t.Fatal(err)
	}
	ada0 := asAda.UserDgraphInfo
	if err := projectBusiness.AddAttachmentToProjectDgraph(ctx, project, &input, &ada0); err != nil {
		t.Fatalf("the add: %v", err)
	}
	stillArchived("after AddAttachmentToProjectDgraph")
	// Nor does a new upload get in first.
	archivedWords("an upload into an archived project", upload("late.txt"))
}
