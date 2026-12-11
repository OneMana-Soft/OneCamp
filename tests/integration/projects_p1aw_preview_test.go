//go:build integration

package integration_test

// P1-AW, the move preview: a project's commenter who is a task's assignee
// moves it (P1-A: its dates are hers to set), so she may first see what the
// move would push along (GET /task/{task_uuid}/impact asks NeedSetDates, as
// the move does), and she sees what a member sees. Nobody else gains.
// Run: integ_rel.sh <wt> <log> '^TestP1AWTheAssigneePreviewsHerOwnMove$'

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestP1AWTheAssigneePreviewsHerOwnMove(t *testing.T) {
	env := integration.ConnectServerPostgres(t)
	integration.SetupRedis(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("connect search: %v", err)
	}
	integration.StubMqttClient(t)
	s := newWA2Scale(t, env, integration.SetupDgraph(t))
	s.addTasks(4)
	ctx := context.Background()
	// Cora comments on the project, Vic views it; Ana runs it, Ben is a member.
	s.person("cora", true)
	s.exec(`UPDATE project_roles SET role = 'commenter' WHERE project_id = $1 AND user_id = $2`, s.project, s.people["cora"])
	s.person("vic", true)
	mine, other, vics := s.tasks[0], s.tasks[1], s.tasks[2]
	for task, to := range map[string]string{mine: "cora", vics: "vic"} {
		raw, _ := json.Marshal(map[string]any{"task_uuid": task, "task_project_uuid": s.project, "task_assignee_uuid": s.people[to].String()})
		if code, out := s.call("ana", http.MethodPost, "/", taskController.UpdateTaskAssignee, map[string]string{"project_uuid": s.project}, raw); code != http.StatusOK {
			t.Fatalf("ana gives a task to %s: %d %s", to, code, out)
		}
	}

	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 3)
	q := "/?" + url.Values{"start": {day.Format(time.RFC3339)}, "due": {day.AddDate(0, 0, 2).Format(time.RFC3339)}, "tz": {"UTC"}}.Encode()
	preview := func(who, task string) (int, dg10Impact, string) {
		t.Helper()
		code, body := s.call(who, http.MethodGet, q, taskController.TaskImpact, map[string]string{"task_uuid": task}, nil)
		var im dg10Impact
		_ = json.Unmarshal([]byte(body), &im)
		return code, im, body
	}

	code, hers, body := preview("cora", mine)
	if code != http.StatusOK {
		t.Fatalf("cora previews moving her own task: %d %s", code, body)
	}
	if code, bens, body := preview("ben", mine); code != http.StatusOK || !reflect.DeepEqual(hers, bens) {
		t.Errorf("ben, a member, previews the same move: %d %s; cora saw %+v", code, body, hers)
	}
	if code, _, body := preview("cora", other); code != http.StatusForbidden {
		t.Errorf("cora previews moving a task that isn't hers: %d %s", code, body)
	}
	if code, _, body := preview("vic", vics); code != http.StatusForbidden {
		t.Errorf("vic, a viewer, previews moving his own task: %d %s", code, body)
	}

	// Her API token is refused at the gate, as any token is: the preview is a
	// session route (router/testdata/route-access.tsv, TOKEN none).
	t.Setenv("JWT_SECRET", "p1aw-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)
	tok, err := apiTokenBusiness.CreateToken(ctx, "cora's script", []string{apiTokenBusiness.ScopeTasksRead, apiTokenBusiness.ScopeTasksWrite}, 30, s.people["cora"], nil, false)
	if err != nil {
		t.Fatalf("cora's token: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/task/"+mine+"/impact"+q[1:], nil)
	req.Header.Set("Authorization", "Bearer "+tok.Plaintext)
	rec := httptest.NewRecorder()
	router.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("cora's token previews her move: %d %s", rec.Code, rec.Body.String())
	}

	// Where only admins change tasks, her own task is no longer hers to move.
	if _, err := policyBusiness.Admin.SetIn(ctx, policyBusiness.ProjectsEditWho.Key, policyBusiness.Scope{Kind: policyBusiness.ScopeProject, ID: s.project},
		json.RawMessage(`"admins"`), policyBusiness.Changer{UserID: s.people["ana"], Email: "ana@scale.test"}); err != nil {
		t.Fatalf("only admins change tasks: %v", err)
	}
	if code, _, body := preview("cora", mine); code != http.StatusForbidden {
		t.Errorf("cora previews her move where only admins change tasks: %d %s", code, body)
	}
}
