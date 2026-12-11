//go:build integration
// +build integration

package integration_test

// What an asker can't have, and what they asked wrongly, is answered as
// theirs, and never as the server failing (ERRCODES-2, CODE-REVIEWER-905):
//   - a doc's versions, viewers and insights, and a restore, are its
//     editors': someone who can open it is refused in words (403
//     doc_editors_only), and someone who can't hears what a doc that doesn't
//     exist answers, word for word, so nothing tells them it exists;
//   - a version the doc doesn't have is a 404 in words;
//   - a comment on a task kept from the reader is a comment that isn't there;
//   - a file that isn't there, a deleted task's date, and a pull request with
//     GitHub not connected are the asker's 4xx.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestOnlyADocsEditorsHaveItsHistoryAndNobodyElseLearnsItExists|TestATasksAskersMistakesAreTheirsAndAHiddenCommentIsntThere' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	docController "github.com/akashc777/OneCamp/controllers/Doc"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestOnlyADocsEditorsHaveItsHistoryAndNobodyElseLearnsItExists(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	people := map[string]uuid.UUID{"owner": uuid.New(), "editor": uuid.New(), "viewer": uuid.New(), "stranger": uuid.New()}
	var nodes []map[string]any
	for name, id := range people {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, id.String()+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": name})
	}
	doc := uuid.NewString()
	nodes = append(nodes, map[string]any{"uid": "_:doc", "dgraph.type": "Doc", "doc_uuid": doc, "doc_title": "plans",
		"doc_body": "<p>the plan</p>", "doc_private": true, "doc_public_comment": false,
		"doc_created_at": "2026-10-01T00:00:00Z", "doc_deleted_at": "0001-01-01T00:00:00Z",
		"doc_created_by":    map[string]any{"uid": "_:owner"},
		"doc_editing_users": []map[string]any{{"uid": "_:owner"}, {"uid": "_:editor"}},
		"doc_reading_users": []map[string]any{{"uid": "_:viewer"}}})
	uids := dg.Mutate(t, nodes)

	as := func(name string) userModels.UserInfo {
		var u userModels.UserInfo
		u.UserPostgresInfo.Id = people[name]
		u.UserPostgresInfo.EmailID = people[name].String() + "@example.test"
		u.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uids[name], Uuid: people[name].String(), UserName: name}
		return u
	}
	type route struct {
		name    string
		handler http.HandlerFunc
		ask     func(doc string) (query string, body any)
	}
	byQuery := func(doc string) (string, any) { return "doc_uuid=" + doc, nil }
	version := uuid.NewString()
	routes := []route{
		{"its versions", docController.GetDocSnapshots, byQuery},
		{"its viewers", docController.GetDocViewers, byQuery},
		{"its insights", docController.GetDocInsights, byQuery},
		{"a restore", docController.RestoreDocSnapshot, func(doc string) (string, any) {
			return "", map[string]string{"doc_uuid": doc, "snapshot_id": version}
		}},
	}
	do := func(who string, rt route, doc string) (int, string) {
		t.Helper()
		query, body := rt.ask(doc)
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/?"+query, bytes.NewReader(raw))
		req = req.WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, as(who)))
		rec := httptest.NewRecorder()
		rt.handler(rec, req)
		return rec.Code, rec.Body.String()
	}

	for _, rt := range routes {
		t.Run(rt.name, func(t *testing.T) {
			missingCode, missing := do("stranger", rt, uuid.NewString())
			if missingCode != http.StatusNotFound {
				t.Fatalf("a doc that doesn't exist: %d %s, want 404", missingCode, missing)
			}
			if code, body := do("stranger", rt, doc); code != missingCode || body != missing {
				t.Errorf("someone it was never shared with: %d %s, where a doc that doesn't exist answers %d %s", code, body, missingCode, missing)
			}
			var refusal struct {
				Code string `json:"code"`
			}
			code, body := do("viewer", rt, doc)
			if _ = json.Unmarshal([]byte(body), &refusal); code != http.StatusForbidden || refusal.Code != "doc_editors_only" {
				t.Errorf("someone who may only read it: %d %s, want 403 doc_editors_only", code, body)
			}
			code, body = do("editor", rt, doc)
			if rt.name == "a restore" {
				// A version the doc doesn't have: the asker's, in words.
				var out struct {
					Msg string `json:"msg"`
				}
				if _ = json.Unmarshal([]byte(body), &out); code != http.StatusNotFound || out.Msg != "That version isn't there any more. Reload the doc's history." {
					t.Errorf("an editor restoring a version the doc doesn't have: %d %s, want 404 in words", code, body)
				}
			} else if code != http.StatusOK {
				t.Errorf("an editor: %d %s, want 200", code, body)
			}
		})
	}
}

func TestATasksAskersMistakesAreTheirsAndAHiddenCommentIsntThere(t *testing.T) {
	w := seedWorkWorld(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	call := func(who string, h http.HandlerFunc, params map[string]string, body any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		rc := chi.NewRouteContext()
		for k, v := range params {
			rc.URLParams.Add(k, v)
		}
		c := context.WithValue(context.WithValue(ctx, helpers.UserInfoContextKey, w.account(who)), chi.RouteCtxKey, rc)
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(c))
		return rec.Code, rec.Body.String()
	}
	msgOf := func(body string) string {
		var out struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal([]byte(body), &out)
		return out.Msg
	}

	t.Run("a comment on a task kept from the reader isn't there for them", func(t *testing.T) {
		code, body := call("ana", taskController.CreateTaskComment, nil, map[string]any{"task_uuid": w.task, "task_comment_body": "<p>Draft is in</p>"})
		var made struct {
			Data struct {
				ID string `json:"comment_id"`
			} `json:"data"`
		}
		if _ = json.Unmarshal([]byte(body), &made); code != http.StatusOK || made.Data.ID == "" {
			t.Fatalf("ana comments on her task: %d %s", code, body)
		}
		task, err := taskBusiness.GetDgraphBasicTaskInfo(ctx, w.task, w.account("ana").UserDgraphInfo.Uid)
		if err != nil {
			t.Fatal(err)
		}
		if err := workAccess.Restrict(ctx, task, w.people["ana"], nil, time.Now()); err != nil {
			t.Fatalf("restrict: %v", err)
		}
		for _, h := range []struct {
			name    string
			handler http.HandlerFunc
		}{{"deleting it", taskController.DeleteTaskComment}, {"editing it", taskController.UpdateTaskCommentBody}} {
			ask := func(comment string) (int, string) {
				return call("ben", h.handler, nil, map[string]any{"task_comment_uuid": comment, "task_uuid": w.task, "task_comment_body": "<p>mine now</p>"})
			}
			missingCode, missing := ask(uuid.NewString())
			if missingCode != http.StatusNotFound {
				t.Errorf("%s, a comment that doesn't exist: %d %s, want 404", h.name, missingCode, missing)
			}
			if code, body := ask(made.Data.ID); code != missingCode || body != missing {
				t.Errorf("%s, ben, a comment on a task kept from him: %d %s, where one that doesn't exist answers %d %s", h.name, code, body, missingCode, missing)
			}
		}
	})

	t.Run("a file that isn't there is a 404", func(t *testing.T) {
		code, body := call("ana", taskController.RemoveAttachmentFromTask, nil, map[string]any{"attachment_obj_key": uuid.NewString(), "task_uuid": w.assigned})
		if code != http.StatusNotFound || msgOf(body) != "File not found" {
			t.Errorf("removing a file that isn't there: %d %s, want 404 File not found", code, body)
		}
	})

	t.Run("a deleted task's due date is a 404 in words", func(t *testing.T) {
		due := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
		code, body := call("ana", taskController.UpdateTaskDueDate, nil, map[string]any{"task_uuid": w.deleted, "task_project_uuid": w.project, "task_due_date": due})
		if code != http.StatusNotFound || msgOf(body) != "That task was deleted." {
			t.Errorf("a deleted task's due date: %d %s, want 404 That task was deleted.", code, body)
		}
	})

	t.Run("a pull request with GitHub not connected is a 400 in words", func(t *testing.T) {
		w.exec(`INSERT INTO github_links (project_id, repo_owner, repo_name, sync_issues, sync_prs, created_by) VALUES ($1, 'acme', 'web', true, true, $2)`, w.project, w.people["ana"])
		w.exec(`UPDATE tasks SET github_branch = 'fix-copy' WHERE id = $1`, w.assigned)
		code, body := call("ana", taskController.CreateGitHubPRForTask, map[string]string{"task_uuid": w.assigned}, map[string]any{"title": "Fix the copy"})
		if code != http.StatusBadRequest || msgOf(body) != "GitHub not connected" {
			t.Errorf("a pull request with GitHub not connected: %d %s, want 400 GitHub not connected", code, body)
		}
	})
}
