//go:build integration

package integration_test

// P1-A, the assignee's own-task rights: a project's commenter who is a task's
// assignee changes its status, dates, assignee and field values where the
// project's members may work, and nothing else, through REST, an API token
// and MCP alike; each change is in the task's history under their name; a
// hand-over goes only to someone who can already see the task.
// Run: integ_rel.sh <wt> <log> '^TestP1ACommenterAssigneeWorksTheirTask$'

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	mcpBusiness "github.com/akashc777/OneCamp/business/MCPServer"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	taskBulkController "github.com/akashc777/OneCamp/controllers/TaskBulk"
	taskFieldController "github.com/akashc777/OneCamp/controllers/TaskField"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestP1ACommenterAssigneeWorksTheirTask(t *testing.T) {
	env := integration.ConnectServerPostgres(t)
	integration.SetupRedis(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("connect search: %v", err)
	}
	integration.StubMqttClient(t)
	s := newWA2Scale(t, env, integration.SetupDgraph(t))
	s.addTasks(8)
	ctx := context.Background()
	// Cora comments on the project; Eve is outside it; Botty is a bot outside it.
	s.person("cora", true)
	s.exec(`UPDATE project_roles SET role = 'commenter' WHERE project_id = $1 AND user_id = $2`, s.project, s.people["cora"])
	s.person("eve", false)
	botUID := s.person("botty", false)
	s.dg.Mutate(t, []map[string]any{{"uid": botUID, "is_bot": true}})
	field, money := uuid.New(), uuid.New()
	s.exec(`INSERT INTO task_fields (id, project_id, name, type) VALUES ($1, $2, 'Notes', 'text'), ($3, $2, 'Cost', 'money')`, field, s.project, money)

	mine, other, handed, viaAPI, viaMCP, outside := s.tasks[0], s.tasks[1], s.tasks[2], s.tasks[3], s.tasks[4], s.tasks[5]
	post := func(who string, h http.HandlerFunc, body any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		return s.call(who, http.MethodPost, "/", h, map[string]string{"project_uuid": s.project}, raw)
	}
	give := func(who, task, to string) (int, string) {
		t.Helper()
		return post(who, taskController.UpdateTaskAssignee, map[string]any{"task_uuid": task, "task_project_uuid": s.project, "task_assignee_uuid": to})
	}
	read := func(task string) *dgraphStruct.DgraphTask {
		t.Helper()
		got, err := taskBusiness.GetDgraphBasicTaskInfo(ctx, task, s.uids["ana"])
		if err != nil || got == nil {
			t.Fatalf("read %s: %v", task, err)
		}
		return got
	}
	for _, task := range []string{mine, handed, viaAPI, viaMCP, outside} {
		if code, out := give("ana", task, s.people["cora"].String()); code != 200 {
			t.Fatalf("ana gives %s to cora: %d %s", task, code, out)
		}
	}

	// REST: her task's status, dates and a field's value; not its name or
	// priority, not money, and nothing on a task that isn't hers.
	for _, c := range []struct {
		what string
		h    http.HandlerFunc
		body map[string]any
		want int
	}{
		{"status", taskController.UpdateTaskStatus, map[string]any{"task_uuid": mine, "task_status": "inProgress"}, 200},
		{"due date", taskController.UpdateTaskDueDate, map[string]any{"task_uuid": mine, "task_due_date": "2026-12-04T00:00:00Z"}, 200},
		{"start date", taskController.UpdateTaskStartDate, map[string]any{"task_uuid": mine, "task_start_date": "2026-12-01T00:00:00Z"}, 200},
		{"a field's value", taskFieldController.SetTaskField, map[string]any{"task_uuid": mine, "field_id": field.String(), "value": "on it"}, 200},
		{"a money field's value", taskFieldController.SetTaskField, map[string]any{"task_uuid": mine, "field_id": money.String(), "value": 12}, 403},
		{"name", taskController.UpdateTaskName, map[string]any{"task_uuid": mine, "task_name": "Mine now"}, 403},
		{"priority", taskController.UpdateTaskPriority, map[string]any{"task_uuid": mine, "task_priority": "high"}, 403},
		{"another task's status", taskController.UpdateTaskStatus, map[string]any{"task_uuid": other, "task_status": "inProgress"}, 403},
		{"another task's due date", taskController.UpdateTaskDueDate, map[string]any{"task_uuid": other, "task_due_date": "2026-12-04T00:00:00Z"}, 403},
		{"another task's field", taskFieldController.SetTaskField, map[string]any{"task_uuid": other, "field_id": field.String(), "value": "x"}, 403},
	} {
		if _, field := c.body["field_id"]; !field {
			c.body["task_project_uuid"] = s.project // the task handlers' bodies name the project
		}
		if code, out := post("cora", c.h, c.body); code != c.want {
			t.Errorf("cora sets %s: %d, want %d: %s", c.what, code, c.want, out)
		}
	}
	if got := read(mine); got.Status != "inProgress" || got.DueDate == nil {
		t.Errorf("her task after her changes: status %q due %v", got.Status, got.DueDate)
	}
	// Bulk: per task, per op; a deletion stays the deleter's.
	code, out := post("cora", taskBulkController.Bulk, map[string]any{"task_uuids": []string{mine, other}, "op": "status", "value": "inReview"})
	if code != 200 || !strings.Contains(out, mine) || !strings.Contains(out, `"refused"`) || read(other).Status == "inReview" {
		t.Errorf("cora's bulk status: %d %s", code, out)
	}
	if code, out := post("cora", taskBulkController.Bulk, map[string]any{"task_uuids": []string{mine}, "op": "delete"}); code != 200 || !strings.Contains(out, "You can see this task but not delete it.") {
		t.Errorf("cora's bulk delete: %d %s", code, out)
	}

	// A hand-over: to one of the project's people, yes; outside it, by the
	// assignee rule everyone meets, no; to a bot outside it, which the rule
	// lets a member do, no: that stays for those who change the task.
	if code, out := give("cora", outside, s.people["eve"].String()); code != 409 || !strings.Contains(out, "Add them to the project first") {
		t.Errorf("cora hands her task to someone outside: %d %s", code, out)
	}
	if code, out := give("cora", outside, s.people["botty"].String()); code != 409 || !strings.Contains(out, "Add them to the project first") {
		t.Errorf("cora hands her task to a bot outside: %d %s", code, out)
	}
	if code, out := give("cora", handed, s.people["ben"].String()); code != 200 {
		t.Errorf("cora hands her task to ben: %d %s", code, out)
	}
	if code, _ := post("cora", taskController.UpdateTaskStatus, map[string]any{"task_uuid": handed, "task_project_uuid": s.project, "task_status": "done"}); code != 403 {
		t.Errorf("cora changes a task she handed on: %d", code)
	}

	// An API token and MCP: cora's token acts as cora.
	t.Setenv("JWT_SECRET", "p1a-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)
	if err := mcpBusiness.SetAdmission(ctx, true, "*"); err != nil {
		t.Fatalf("turn MCP on: %v", err)
	}
	for _, register := range []func() error{mcpBusiness.RegisterBridgedTools, mcpBusiness.PublishOps} {
		if err := register(); err != nil && !strings.Contains(err.Error(), "already registered") {
			t.Fatalf("register the MCP tools: %v", err)
		}
	}
	tok, err := apiTokenBusiness.CreateToken(ctx, "cora's script", []string{apiTokenBusiness.ScopeTasksRead, apiTokenBusiness.ScopeTasksWrite}, 30, s.people["cora"], nil, false)
	if err != nil {
		t.Fatalf("cora's token: %v", err)
	}
	routes := router.Routes()
	send := func(path string, body any) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		var rd io.Reader = bytes.NewReader(raw)
		req := httptest.NewRequest(http.MethodPost, path, rd)
		req.Header.Set("Authorization", "Bearer "+tok.Plaintext)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	tool := func(name string, args map[string]any) (bool, string) {
		t.Helper()
		code, out := send("/v1/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		out = jhCompact(out) // the server writes JSON indented
		return code == 200 && !strings.Contains(out, `"isError":true`) && !strings.Contains(out, `"error":{`), out
	}
	if code, out := send("/v1/tasks/"+viaAPI+"/status", map[string]any{"status": "done"}); code != 200 || read(viaAPI).Status != "done" {
		t.Errorf("cora's token sets her task's status: %d %s", code, out)
	}
	if code, out := send("/v1/tasks/"+other+"/status", map[string]any{"status": "done"}); code != 403 {
		t.Errorf("cora's token sets another task's status: %d %s", code, out)
	}
	if ok, out := tool("update_task_status", map[string]any{"task_uuid": viaMCP, "status": "inReview"}); !ok || read(viaMCP).Status != "inReview" {
		t.Errorf("MCP sets her task's status: %s", out)
	}
	if ok, out := tool("set_task_due_date", map[string]any{"task_uuid": viaMCP, "due_date": "2026-12-09T00:00:00Z"}); !ok || read(viaMCP).DueDate == nil {
		t.Errorf("MCP sets her task's due date: %s", out)
	}
	if ok, out := tool("update_task_status", map[string]any{"task_uuid": other, "status": "inReview"}); ok || read(other).Status == "inReview" {
		t.Errorf("MCP sets another task's status: %s", out)
	}
	// To a bot outside the project, MCP refuses as REST does (the hand-over
	// mark, aiExecutors' loadTaskForUpdate): her task stays hers.
	if ok, out := tool("assign_task", map[string]any{"task_uuid": viaMCP, "assignee_uuid": s.people["botty"].String()}); ok || read(viaMCP).Assignee == nil || read(viaMCP).Assignee.Uuid != s.people["cora"].String() {
		t.Errorf("MCP hands her task to a bot outside the project: %s", out)
	}
	if ok, out := tool("assign_task", map[string]any{"task_uuid": viaMCP, "assignee_uuid": s.people["ben"].String()}); !ok || read(viaMCP).Assignee == nil || read(viaMCP).Assignee.Uuid != s.people["ben"].String() {
		t.Errorf("MCP hands her task to ben: %s", out)
	}

	// Each change is in the task's history under her name, as anyone's is.
	for task, kinds := range map[string][]string{
		mine:   {dgraphStruct.ACTIVITY_TYPE_STATUS, dgraphStruct.ACTIVITY_TYPE_END_DATE, dgraphStruct.ACTIVITY_TYPE_START_DATE, dgraphStruct.ACTIVITY_TYPE_FIELD},
		handed: {dgraphStruct.ACTIVITY_TYPE_ASSIGNEE},
		viaAPI: {dgraphStruct.ACTIVITY_TYPE_STATUS},
		viaMCP: {dgraphStruct.ACTIVITY_TYPE_STATUS, dgraphStruct.ACTIVITY_TYPE_END_DATE, dgraphStruct.ACTIVITY_TYPE_ASSIGNEE},
	} {
		h, err := taskBusiness.GetDgraphTaskActivityList(ctx, task, s.uids["ana"], "", 50)
		if err != nil || h == nil {
			t.Fatalf("history of %s: %v", task, err)
		}
		hers := map[string]bool{}
		for _, a := range h.Activity {
			// A history line names its maker by uuid.
			if a != nil && a.CreatedBy != nil && a.CreatedBy.Uuid == s.people["cora"].String() {
				hers[a.Type] = true
			}
		}
		for _, k := range kinds {
			if !hers[k] {
				t.Errorf("%s's history has no %s by cora (hers: %v)", task, k, hers)
			}
		}
	}
}
