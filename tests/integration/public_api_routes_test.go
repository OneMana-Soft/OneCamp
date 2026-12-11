//go:build integration
// +build integration

package integration_test

// Every public API route works with a valid token holding its scope, in
// whichever edition this is built as, against real Postgres, Dgraph and Redis.
//
// Posting a message, searching and touching a task went through the AI
// assistant's tool executors, which the AI-free edition stubs: there each
// answered 501 "AI features are not supported on this build", while tokens
// with those scopes could be made, so "post to #deploys from CI" failed on
// every AI-free install (SA-BUG-11). The test walks the router's /v1 routes,
// so a route added without a case here fails it too.
//
// Run: go test -tags=integration ./tests/integration/ -run TestEveryPublicAPIRouteAnswers -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	channelAdapter "github.com/akashc777/OneCamp/adapter/Channel"
	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/services/collab"
	"github.com/akashc777/OneCamp/tests/integration"
)

// liveAccepts is the Live Doc Writer taking every first body and every
// addition, with no collaboration service running.
type liveAccepts struct{ collab.Writer }

func (liveAccepts) Seed(context.Context, string, string, collab.Options) (collab.Result, error) {
	return collab.Result{}, nil
}

func (liveAccepts) Append(context.Context, string, string, collab.Options) (collab.Result, error) {
	return collab.Result{Blocks: 1}, nil
}

// publicAPIEnv starts what the /v1 routes stand on: Postgres with every
// migration, Redis, a stubbed broker, Dgraph and no settings cached from an
// earlier test. It returns them with a
// function that makes a member as sign-up does, in both stores, so the token
// middleware can load them.
func publicAPIEnv(t *testing.T) (*integration.Env, *integration.DgraphEnv, func(email, name string) userModels.UserInfo) {
	t.Helper()
	t.Setenv("JWT_SECRET", "public-api-routes-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)
	person := func(email, name string) userModels.UserInfo {
		t.Helper()
		id, _, err := userBusiness.CreateUserWithMethod(ctx, email, name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
		pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, id)
		if err != nil || pg == nil {
			t.Fatalf("load %s: %v", name, err)
		}
		node, err := userDomain.GetDgraphUserInfoByUUID(ctx, id.String())
		if err != nil || node == nil {
			t.Fatalf("load %s's node: %v", name, err)
		}
		return userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *node}
	}
	return env, dg, person
}

// apiCaller calls routes with token as its bearer, and answers the status
// and the JSON body.
func apiCaller(t *testing.T, routes http.Handler, token string) func(method, path string, body any) (int, map[string]any) {
	return func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
}

func TestEveryPublicAPIRouteAnswers(t *testing.T) {
	env, dg, person := publicAPIEnv(t)
	ctx := context.Background()
	// The calendar's routes answer from its one store, moved already: a fresh
	// database has nothing to move.
	t.Setenv("CALENDAR_STORE", "postgres")
	integration.MarkCalendarMoved(t, env.PG)
	// Search answers with nothing found; writes are accepted.
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[],"timed_out":false,"hits":{"total":{"value":0,"relation":"eq"},"hits":[]},"responses":[]}`)
	}))
	t.Cleanup(search.Close)
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client
	savedLive := collab.Live
	collab.Live = liveAccepts{}
	t.Cleanup(func() { collab.Live = savedLive })

	owner := person("ci@example.test", "CI Owner")
	if err := userBusiness.CreateAdminUser(ctx, "ci@example.test"); err != nil {
		t.Fatal(err)
	}
	owner.UserPostgresInfo.IsAdmin = true
	jonas := person("jonas@example.test", "Jonas")

	err, deploys := channelBusiness.CreateChannel(ctx, &channelAdapter.InputCreateChannel{ChannelName: "deploys"}, &owner)
	if err != nil {
		t.Fatalf("make #deploys: %v", err)
	}
	project := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO projects (id, project_name, created_by) VALUES ($1, 'Website', $2)`, project, owner.UserPostgresInfo.Id); err != nil {
		t.Fatal(err)
	}
	dg.Mutate(t, []map[string]any{
		{"uid": owner.UserDgraphInfo.Uid, "user_projects": []map[string]any{{"uid": "_:p"}}},
		{"uid": "_:p", "dgraph.type": "Project", "project_uuid": project.String(), "project_name": "Website",
			"project_deleted_at": "0001-01-01T00:00:00Z",
			"project_members":    []map[string]any{{"uid": owner.UserDgraphInfo.Uid}},
			"project_admins":     []map[string]any{{"uid": owner.UserDgraphInfo.Uid}},
			"project_team":       map[string]any{"dgraph.type": "Team", "team_uuid": uuid.NewString(), "team_name": "Web"}},
	})
	table, err := dataTableBusiness.CreateTable(ctx, dataTableBusiness.TableInput{Name: "Releases", Visibility: "workspace"},
		dataTableBusiness.Actor{UserID: owner.UserPostgresInfo.Id, IsAdmin: true})
	if err != nil {
		t.Fatalf("make a table: %v", err)
	}
	// The Name column every new table starts with: the rows API's cells.
	cols, err := dataTableModel.ListFields(ctx, table.Id)
	if err != nil || len(cols) == 0 {
		t.Fatalf("the table's Name column: %v", err)
	}
	nameCol := cols[0].Id.String()
	made, err := apiTokenBusiness.CreateToken(ctx, "ci", apiTokenBusiness.AllScopes, 30, owner.UserPostgresInfo.Id, nil, true)
	if err != nil {
		t.Fatalf("make a token: %v", err)
	}

	routes := router.Routes()
	call := apiCaller(t, routes, made.Plaintext)

	// One case per route, in an order where each has what it needs.
	var taskID, docID, rowID, spareID, fieldID, viewID, threadID, commentID, madeID, eventID, versionID string
	// The rows batch's change set, and a time just after it: what a row and
	// the table are put back to.
	var batchSet string
	var batchedAt time.Time
	var eventSequence any // the made event's sequence, which a change names
	// A call recording's key there isn't (calls_recording_oracle_test.go's).
	noRecording := "EG_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12] + "_none"
	type step struct {
		route string // "METHOD /pattern" as the router has it
		run   func() (int, map[string]any)
	}
	steps := []step{
		{"GET /v1/me", func() (int, map[string]any) { return call("GET", "/v1/me", nil) }},
		// The reference the registry writes (business/PublicAPI).
		{"GET /v1/openapi.json", func() (int, map[string]any) { return call("GET", "/v1/openapi.json", nil) }},
		{"GET /v1/unread", func() (int, map[string]any) { return call("GET", "/v1/unread", nil) }},
		{"GET /v1/attention", func() (int, map[string]any) { return call("GET", "/v1/attention", nil) }},
		{"GET /v1/tables", func() (int, map[string]any) { return call("GET", "/v1/tables", nil) }},
		{"GET /v1/tables/{id}", func() (int, map[string]any) { return call("GET", "/v1/tables/"+table.Id.String(), nil) }},
		{"POST /v1/tables/{id}/aggregate", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/aggregate", map[string]any{"aggregate": "count"})
		}},
		{"POST /v1/tables/{id}/rows", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows", map[string]any{"values": map[string]any{}})
		}},
		// The rows API: a batch makes two rows; the first is read, changed and
		// traced, the second goes to the trash and is brought back.
		{"POST /v1/tables/{id}/rows/batch", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tables/"+table.Id.String()+"/rows/batch", map[string]any{"create": []any{
				map[string]any{"values": map[string]any{nameCol: "Release notes"}},
				map[string]any{"values": map[string]any{nameCol: "Launch post"}}}})
			if made, ok := out["created"].([]any); ok && len(made) == 2 {
				first, _ := made[0].(map[string]any)
				second, _ := made[1].(map[string]any)
				rowID, _ = first["id"].(string)
				spareID, _ = second["id"].(string)
			}
			batchSet, _ = out["change_set"].(string)
			batchedAt = time.Now()
			return code, out
		}},
		{"POST /v1/tables/{id}/rows/query", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows/query", map[string]any{"limit": 10})
		}},
		{"POST /v1/tables/{id}/rows/get", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows/get", map[string]any{"ids": []any{rowID}})
		}},
		{"GET /v1/tables/{id}/rows/{row}", func() (int, map[string]any) {
			return call("GET", "/v1/tables/"+table.Id.String()+"/rows/"+rowID, nil)
		}},
		{"PATCH /v1/tables/{id}/rows/{row}", func() (int, map[string]any) {
			return call("PATCH", "/v1/tables/"+table.Id.String()+"/rows/"+rowID, map[string]any{"values": map[string]any{nameCol: "Release notes, out"}})
		}},
		{"GET /v1/tables/{id}/rows/{row}/history", func() (int, map[string]any) {
			return call("GET", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/history", nil)
		}},
		{"DELETE /v1/tables/{id}/rows/{row}", func() (int, map[string]any) {
			return call("DELETE", "/v1/tables/"+table.Id.String()+"/rows/"+spareID, nil)
		}},
		{"GET /v1/tables/{id}/trash", func() (int, map[string]any) { return call("GET", "/v1/tables/"+table.Id.String()+"/trash", nil) }},
		{"POST /v1/tables/{id}/trash/restore", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/trash/restore", map[string]any{"rows": []any{spareID}})
		}},
		// The first row put back as the batch made it, then the table as it was
		// just after that batch: the owner may do both (who else may is
		// TestPuttingBackARowOrATableAnswersByTheCallersAccess).
		{"POST /v1/tables/{id}/rows/{row}/restore", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/restore", map[string]any{"change_set": batchSet})
		}},
		{"POST /v1/tables/{id}/rows/restore-to", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows/restore-to", map[string]any{"at": batchedAt.Format(time.RFC3339Nano)})
		}},
		// A table's named versions (B1): one named, listed, renamed and
		// deleted; putting the table back to one is restore-to with its at.
		{"POST /v1/tables/{id}/versions", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tables/"+table.Id.String()+"/versions", map[string]any{"name": "Before the import", "at": batchedAt.Format(time.RFC3339Nano)})
			versionID, _ = out["id"].(string)
			return code, out
		}},
		{"GET /v1/tables/{id}/versions", func() (int, map[string]any) { return call("GET", "/v1/tables/"+table.Id.String()+"/versions", nil) }},
		{"PATCH /v1/tables/{id}/versions/{version}", func() (int, map[string]any) {
			return call("PATCH", "/v1/tables/"+table.Id.String()+"/versions/"+versionID, map[string]any{"name": "After the import"})
		}},
		{"DELETE /v1/tables/{id}/versions/{version}", func() (int, map[string]any) {
			return call("DELETE", "/v1/tables/"+table.Id.String()+"/versions/"+versionID, nil)
		}},
		// A table's fields and views: one made, renamed and deleted, and a
		// batch of each that makes one.
		{"GET /v1/tables/{id}/fields", func() (int, map[string]any) { return call("GET", "/v1/tables/"+table.Id.String()+"/fields", nil) }},
		{"POST /v1/tables/{id}/fields", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tables/"+table.Id.String()+"/fields", map[string]any{"name": "Owner", "type": "text"})
			fieldID, _ = out["id"].(string)
			return code, out
		}},
		{"PATCH /v1/tables/{id}/fields/{field}", func() (int, map[string]any) {
			return call("PATCH", "/v1/tables/"+table.Id.String()+"/fields/"+fieldID, map[string]any{"name": "Writer"})
		}},
		{"DELETE /v1/tables/{id}/fields/{field}", func() (int, map[string]any) {
			return call("DELETE", "/v1/tables/"+table.Id.String()+"/fields/"+fieldID, nil)
		}},
		{"POST /v1/tables/{id}/fields/batch", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/fields/batch", map[string]any{"key": "routes-fields",
				"create": []any{map[string]any{"name": "Due", "type": "date"}}})
		}},
		{"GET /v1/tables/{id}/views", func() (int, map[string]any) { return call("GET", "/v1/tables/"+table.Id.String()+"/views", nil) }},
		{"POST /v1/tables/{id}/views", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tables/"+table.Id.String()+"/views", map[string]any{"name": "Board", "type": "board"})
			viewID, _ = out["id"].(string)
			return code, out
		}},
		{"PATCH /v1/tables/{id}/views/{view}", func() (int, map[string]any) {
			return call("PATCH", "/v1/tables/"+table.Id.String()+"/views/"+viewID, map[string]any{"name": "Kanban"})
		}},
		{"DELETE /v1/tables/{id}/views/{view}", func() (int, map[string]any) {
			return call("DELETE", "/v1/tables/"+table.Id.String()+"/views/"+viewID, nil)
		}},
		{"POST /v1/tables/{id}/views/batch", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/views/batch", map[string]any{"key": "routes-views",
				"create": []any{map[string]any{"name": "Calendar grid", "type": "grid"}}})
		}},
		// A row's comments: one that starts a thread, and the row's threads.
		{"POST /v1/tables/{id}/rows/{row}/comments", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/comments", map[string]any{"text": "Out on Monday?"})
			threadID, _ = out["thread_id"].(string)
			commentID, _ = out["comment_uuid"].(string)
			return code, out
		}},
		{"GET /v1/tables/{id}/rows/{row}/comments", func() (int, map[string]any) {
			return call("GET", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/comments", nil)
		}},
		// A row's thread resolved and reopened, and its comment edited and
		// deleted.
		{"POST /v1/tables/{id}/rows/{row}/threads/{thread}/resolve", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/threads/"+threadID+"/resolve", nil)
		}},
		{"POST /v1/tables/{id}/rows/{row}/threads/{thread}/reopen", func() (int, map[string]any) {
			return call("POST", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/threads/"+threadID+"/reopen", nil)
		}},
		{"PATCH /v1/tables/{id}/rows/{row}/threads/{thread}/comments/{comment}", func() (int, map[string]any) {
			return call("PATCH", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/threads/"+threadID+"/comments/"+commentID, map[string]any{"text": "Out on Tuesday?"})
		}},
		{"DELETE /v1/tables/{id}/rows/{row}/threads/{thread}/comments/{comment}", func() (int, map[string]any) {
			return call("DELETE", "/v1/tables/"+table.Id.String()+"/rows/"+rowID+"/threads/"+threadID+"/comments/"+commentID, nil)
		}},
		// A table of its own: made, renamed, deleted to the tables' trash and
		// brought back.
		{"POST /v1/tables", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tables", map[string]any{"name": "Launch checklist"})
			madeID, _ = out["id"].(string)
			return code, out
		}},
		{"PATCH /v1/tables/{id}", func() (int, map[string]any) {
			return call("PATCH", "/v1/tables/"+madeID, map[string]any{"name": "Launch list", "icon": "🚀"})
		}},
		{"DELETE /v1/tables/{id}", func() (int, map[string]any) { return call("DELETE", "/v1/tables/"+madeID, nil) }},
		{"GET /v1/tables/trash", func() (int, map[string]any) { return call("GET", "/v1/tables/trash", nil) }},
		{"POST /v1/tables/{id}/restore", func() (int, map[string]any) { return call("POST", "/v1/tables/"+madeID+"/restore", nil) }},
		{"POST /v1/tasks", func() (int, map[string]any) {
			code, out := call("POST", "/v1/tasks", map[string]any{"task_name": "Ship the release notes", "project_uuid": project.String(), "priority": "high"})
			if d, ok := out["data"].(map[string]any); ok {
				taskID, _ = d["task_uuid"].(string)
			}
			return code, out
		}},
		{"POST /v1/tasks/{id}/status", func() (int, map[string]any) {
			return call("POST", "/v1/tasks/"+taskID+"/status", map[string]any{"status": "inProgress"})
		}},
		{"GET /v1/tasks/{id}/links", func() (int, map[string]any) { return call("GET", "/v1/tasks/"+taskID+"/links", nil) }},
		{"GET /v1/tasks", func() (int, map[string]any) { return call("GET", "/v1/tasks?search=release", nil) }},
		{"GET /v1/projects", func() (int, map[string]any) { return call("GET", "/v1/projects", nil) }},
		// The calendar (gcal-15): an event made, read, listed, changed, put in
		// the trash and brought back, and free times found.
		{"GET /v1/calendars", func() (int, map[string]any) { return call("GET", "/v1/calendars", nil) }},
		{"POST /v1/events", func() (int, map[string]any) {
			at := time.Now().UTC().Add(72 * time.Hour).Truncate(time.Hour)
			code, out := call("POST", "/v1/events", map[string]any{"title": "Release review",
				"start": map[string]any{"at": at.Format(time.RFC3339), "zone": "UTC"}, "end": map[string]any{"at": at.Add(time.Hour).Format(time.RFC3339), "zone": "UTC"}})
			eventID, _ = out["id"].(string)
			eventSequence = out["sequence"]
			return code, out
		}},
		{"GET /v1/events", func() (int, map[string]any) {
			from := time.Now().UTC()
			return call("GET", "/v1/events?from="+from.Format(time.RFC3339)+"&to="+from.Add(7*24*time.Hour).Format(time.RFC3339), nil)
		}},
		{"GET /v1/events/{id}", func() (int, map[string]any) { return call("GET", "/v1/events/"+eventID, nil) }},
		{"PATCH /v1/events/{id}", func() (int, map[string]any) {
			return call("PATCH", "/v1/events/"+eventID, map[string]any{"title": "Release review, moved", "sequence": eventSequence})
		}},
		{"POST /v1/events/find-time", func() (int, map[string]any) {
			from := time.Now().UTC().Add(24 * time.Hour)
			return call("POST", "/v1/events/find-time", map[string]any{"duration_minutes": 30,
				"from": from.Format(time.RFC3339), "to": from.Add(5 * 24 * time.Hour).Format(time.RFC3339)})
		}},
		{"DELETE /v1/events/{id}", func() (int, map[string]any) { return call("DELETE", "/v1/events/"+eventID, nil) }},
		{"POST /v1/events/{id}/restore", func() (int, map[string]any) { return call("POST", "/v1/events/"+eventID+"/restore", nil) }},
		{"POST /v1/messages/channel", func() (int, map[string]any) {
			return call("POST", "/v1/messages/channel", map[string]any{"channel_uuid": deploys.String(), "text": "Deployed v2.72.1\n\n- api\n- web"})
		}},
		{"POST /v1/messages/dm", func() (int, map[string]any) {
			return call("POST", "/v1/messages/dm", map[string]any{"to_uuid": jonas.UserDgraphInfo.Uuid, "text": "The deploy is out."})
		}},
		{"GET /v1/search", func() (int, map[string]any) { return call("GET", "/v1/search?q=deploy", nil) }},
		{"POST /v1/search", func() (int, map[string]any) { return call("POST", "/v1/search", map[string]any{"query": "deploy"}) }},
		{"POST /v1/docs", func() (int, map[string]any) {
			code, out := call("POST", "/v1/docs", map[string]any{"markdown": "# Release notes\n\n- api\n- web"})
			if d, ok := out["data"].(map[string]any); ok {
				docID, _ = d["uuid"].(string)
			}
			return code, out
		}},
		{"GET /v1/docs/{id}", func() (int, map[string]any) { return call("GET", "/v1/docs/"+docID, nil) }},
		{"POST /v1/docs/{id}/append", func() (int, map[string]any) {
			return call("POST", "/v1/docs/"+docID+"/append", map[string]any{"markdown": "Shipped at 9."})
		}},
		{"GET /v1/docs", func() (int, map[string]any) { return call("GET", "/v1/docs?scope=mine", nil) }},
		// A recording's transcript is read and corrected only by someone in
		// its call (zoom-05 Head A, V-1126). The token's member is in none:
		// both answer as for a recording there isn't (missingRecording).
		{"GET /v1/calls/recordings/{key}/transcript", func() (int, map[string]any) {
			return call("GET", "/v1/calls/recordings/"+noRecording+"/transcript?format=txt", nil)
		}},
		{"PATCH /v1/calls/recordings/{key}/transcript/lines/{line_uid}", func() (int, map[string]any) {
			return call("PATCH", "/v1/calls/recordings/"+noRecording+"/transcript/lines/0x1",
				map[string]any{"text": "other words", "was": "words"})
		}},
		{"POST /v1/mcp", func() (int, map[string]any) {
			return call("POST", "/v1/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
				"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "ci", "version": "1"}}})
		}},
	}

	mounted := map[string]bool{}
	if err := chi.Walk(routes.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// The registry's own tests register routes of their own, "/test-…"
		// (public_api_shape_test.go): they aren't public.
		if strings.HasPrefix(route, "/v1/") && !strings.HasPrefix(route, "/v1/test-") {
			mounted[method+" "+strings.TrimSuffix(route, "/")] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(mounted) == 0 {
		t.Fatal("found no /v1 routes to check")
	}
	// The MCP server is the AI edition's own: built without AI, it answers
	// 501 and says why. It is the one route that may; the six that did by
	// accident are the bug this test is for.
	aiBuilt := helpers.FeatureRegistered(helpers.FeatureNameAI)
	// The recording routes' answer to a member in none of its call's places:
	// the 404 of a recording there isn't, the same as an outsider's to a real
	// one, so a key can't be probed.
	missingRecording := map[string]string{
		"GET /v1/calls/recordings/{key}/transcript":                    "There's no transcript here.",
		"PATCH /v1/calls/recordings/{key}/transcript/lines/{line_uid}": "That line isn't in this transcript.",
	}
	covered := map[string]bool{}
	for _, s := range steps {
		covered[s.route] = true
		if !mounted[s.route] {
			continue // a route this edition doesn't mount (/attention is the AI edition's)
		}
		code, out := s.run()
		if !aiBuilt && s.route == "POST /v1/mcp" {
			if code != http.StatusNotImplemented {
				t.Errorf("%s answered %d on a build without AI, want its 501: %v", s.route, code, out)
			}
			continue
		}
		if want, ok := missingRecording[s.route]; ok {
			if code != http.StatusNotFound || out["msg"] != want {
				t.Errorf("%s answered %d %v to a member in no call, want the missing recording's 404 %q", s.route, code, out, want)
			}
			continue
		}
		if code < 200 || code > 299 {
			t.Errorf("%s answered %d: %v", s.route, code, out)
		}
	}
	for route := range mounted {
		if !covered[route] {
			t.Errorf("%s has no case here: add one, so every public route is checked", route)
		}
	}
	if taskID == "" {
		t.Error("POST /v1/tasks named no task_uuid")
	}
	if docID == "" {
		t.Error("POST /v1/docs named no uuid")
	}
	if rowID == "" || spareID == "" || batchSet == "" {
		t.Errorf("POST /v1/tables/{id}/rows/batch named rows %q, %q and change set %q", rowID, spareID, batchSet)
	}
	if fieldID == "" || viewID == "" {
		t.Errorf("POST /v1/tables/{id}/fields and /views named field %q and view %q", fieldID, viewID)
	}
	if threadID == "" || commentID == "" || madeID == "" {
		t.Errorf("the comment named thread %q and comment %q; POST /v1/tables named table %q", threadID, commentID, madeID)
	}
}

// TestPuttingBackARowOrATableAnswersByTheCallersAccess: the owner puts a row
// and a table back in TestEveryPublicAPIRouteAnswers; here the same two routes
// answer everyone else, each with a real row and change to put back. A row
// goes back for a member the table lets edit it; a whole table only for one
// who manages it (its owner or a workspace admin), so a member granted edit is
// refused that. One who may only view is refused both, and so is a member on a
// private table they can't open. On /v1 every refusal is the table rows
// routes' one answer (unseen: 404 "there is no such table, or you can't open
// it", so a token can't probe what it may not change); its words tell it from
// a missing row's 404, and a refusal stores no change set.
func TestPuttingBackARowOrATableAnswersByTheCallersAccess(t *testing.T) {
	env, _, person := publicAPIEnv(t)
	ctx := context.Background()
	// The workspace's admin, as in TestEveryPublicAPIRouteAnswers; a token
	// acts as the member it is, so the tables being theirs is what counts.
	owner := person("owner@example.test", "Owner")
	if err := userBusiness.CreateAdminUser(ctx, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	editor := person("editor@example.test", "Editor")
	viewer := person("viewer@example.test", "Viewer")
	outsider := person("outsider@example.test", "Outsider")
	w := &tableWorld{t: t, ctx: ctx, env: env, people: map[string]dataTableBusiness.Actor{"owner": {UserID: owner.UserPostgresInfo.Id}}}
	// thing is a table with one row made and then changed: the row's
	// first change and the time it was stored are what is put back to.
	thing := func(tableName string) (tb *dataTableModel.DataTable, row, set uuid.UUID, at time.Time) {
		tb = w.table("owner", tableName)
		name := w.field("owner", tb, "Name", "text", nil)
		ids, made := w.make(t, "owner", tb, map[string]interface{}{name: "A"})
		w.patch(t, "owner", tb, ids[0], map[string]interface{}{name: "A2"})
		return tb, ids[0], made, w.setAt(t, made)
	}
	deals, dealRow, dealSet, dealAt := thing("Deals")
	// Members comment on Deals' rows (a table's general level is edit or
	// comment); only the editor is chosen to edit them.
	comment := dataTableModel.GeneralComment
	if _, _, err := dataTableBusiness.SetEditing(ctx, deals.Id, dataTableBusiness.EditingChange{General: &comment, Add: []uuid.UUID{editor.UserPostgresInfo.Id}}, w.people["owner"]); err != nil {
		t.Fatalf("set Deals to comment, the editor granted edit: %v", err)
	}
	private, privateRow, privateSet, privateAt := thing("Private")
	if _, err := env.PG.Exec(`UPDATE data_tables SET visibility = $2 WHERE id = $1`, private.Id, dataTableModel.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}

	routes := router.Routes()
	as := func(who userModels.UserInfo) func(method, path string, body any) (int, map[string]any) {
		t.Helper()
		made, err := apiTokenBusiness.CreateToken(ctx, "put back", apiTokenBusiness.AllScopes, 30, who.UserPostgresInfo.Id, nil, false)
		if err != nil {
			t.Fatalf("a token for %s: %v", who.UserPostgresInfo.Id, err)
		}
		return apiCaller(t, routes, made.Plaintext)
	}
	// check sends one put back as who and wants its answer; a refusal must be
	// the table's own answer and store nothing.
	const refused = http.StatusNotFound
	check := func(who string, call func(method, path string, body any) (int, map[string]any), tb *dataTableModel.DataTable, route, path string, body map[string]any, want int) {
		t.Helper()
		before, _ := w.setsOf(t, tb)
		code, out := call("POST", path, body)
		if code != want {
			t.Errorf("%s: %s answered %d %v, want %d", who, route, code, out, want)
			return
		}
		if want != refused {
			return
		}
		if e, _ := out["error"].(map[string]any); e == nil || e["message"] != v1api.Refuse(v1api.Unseen, "").Message {
			t.Errorf("%s: %s refused with %v, want the one unseen answer %q", who, route, out, v1api.Refuse(v1api.Unseen, "").Message)
		}
		if after, _ := w.setsOf(t, tb); after != before {
			t.Errorf("%s: %s was refused but stored %d change sets", who, route, after-before)
		}
	}
	// In this order: the refusals first, then the writes that go through.
	cases := []struct {
		who                string
		call               func(method, path string, body any) (int, map[string]any)
		tb                 *dataTableModel.DataTable
		row, set           uuid.UUID
		at                 time.Time
		rowWant, tableWant int
	}{
		{"a member who may only view", as(viewer), deals, dealRow, dealSet, dealAt, refused, refused},
		{"a member on a private table they can't open", as(outsider), private, privateRow, privateSet, privateAt, refused, refused},
		{"a member granted edit, who doesn't manage the table", as(editor), deals, dealRow, dealSet, dealAt, http.StatusCreated, refused},
		// The private table's own owner: its row and change are real, so the
		// outsider's refusal is the table's answer, not a missing fixture's.
		{"the private table's owner", as(owner), private, privateRow, privateSet, privateAt, http.StatusCreated, http.StatusCreated},
	}
	for _, c := range cases {
		base := "/v1/tables/" + c.tb.Id.String() + "/rows/"
		check(c.who, c.call, c.tb, "POST /v1/tables/{id}/rows/{row}/restore", base+c.row.String()+"/restore",
			map[string]any{"change_set": c.set.String()}, c.rowWant)
		check(c.who, c.call, c.tb, "POST /v1/tables/{id}/rows/restore-to", base+"restore-to",
			map[string]any{"at": c.at.Format(time.RFC3339Nano)}, c.tableWant)
	}
}
