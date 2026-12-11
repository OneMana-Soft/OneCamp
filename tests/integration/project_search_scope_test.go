//go:build integration
// +build integration

package integration_test

// Search finds a project's work only for the people in the project, through
// every search there is: the app's, the public API's and the assistant's
// (PROJ-BUG-3).
//
// Search used to open every project of every team the person is in. Tom and
// Maya are in the Design team; "Layoffs plan" is Maya's and Priya's, not
// Tom's. Tom couldn't open the plan, but searching "severance" showed him its
// task, the task's comment and the name of the file on it, and the project
// itself by name. Priya, taken off the plan, kept finding it the same way,
// and kept finding the task she had made in it by her name on it (PROJ-BUG-7:
// leaving a project leaves the tasks you made there).
//
// Run: go test -tags=integration ./tests/integration/ -run TestSearchFindsAProjectsWorkOnlyForItsPeople -v

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	chatAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	aiController "github.com/akashc777/OneCamp/controllers/AI"
	chatController "github.com/akashc777/OneCamp/controllers/Chat"
	globalSearchController "github.com/akashc777/OneCamp/controllers/GlobalSearch"
	v1Controller "github.com/akashc777/OneCamp/controllers/V1"
	commentDomain "github.com/akashc777/OneCamp/domain/Comment"
	projectDomain "github.com/akashc777/OneCamp/domain/Project"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestSearchFindsAProjectsWorkOnlyForItsPeople(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("create the indices: %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	people := map[string]uuid.UUID{"maya": uuid.New(), "tom": uuid.New(), "priya": uuid.New()}
	for name, id := range people {
		exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2 || '@acme.test', $2, $2, NOW(), NOW())`, id, name)
	}
	team, website, layoffs := uuid.New(), uuid.New(), uuid.New()
	plan, faq, comment, file, payroll := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO teams (id, team_name, created_by) VALUES ($1, 'Design', $2)`, team, people["maya"])
	exec(`INSERT INTO projects (id, project_name, team_id, created_by) VALUES ($1, 'Website', $3, $4), ($2, 'Layoffs plan', $3, $4)`, website, layoffs, team, people["maya"])
	exec(`INSERT INTO tasks (id, project_id, created_by) VALUES ($1, $2, $4), ($3, $5, $4), ($6, $2, $7)`, plan, layoffs, faq, people["maya"], website, payroll, people["priya"])
	exec(`INSERT INTO comments (id, created_by) VALUES ($1, $2)`, comment, people["maya"])

	live := "0001-01-01T00:00:00Z"
	user := func(name string, projects ...string) map[string]any {
		var in []map[string]any
		for _, p := range projects {
			in = append(in, map[string]any{"uid": "_:" + p})
		}
		return map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": people[name].String(), "user_name": name,
			"user_deleted_at": live, "user_teams": []map[string]any{{"uid": "_:team"}}, "user_projects": in}
	}
	uids := dg.Mutate(t, []map[string]any{
		user("maya", "website", "layoffs"), user("tom", "website"), user("priya", "website", "layoffs"),
		{"uid": "_:team", "dgraph.type": "Team", "team_uuid": team.String(), "team_name": "Design", "team_deleted_at": live,
			"team_members": []map[string]any{{"uid": "_:maya"}, {"uid": "_:tom"}, {"uid": "_:priya"}}, "team_admins": []map[string]any{{"uid": "_:maya"}},
			"team_projects": []map[string]any{{"uid": "_:website"}, {"uid": "_:layoffs"}}},
		{"uid": "_:website", "dgraph.type": "Project", "project_uuid": website.String(), "project_name": "Website", "project_deleted_at": live,
			"project_members": []map[string]any{{"uid": "_:maya"}, {"uid": "_:tom"}, {"uid": "_:priya"}}, "project_admins": []map[string]any{{"uid": "_:maya"}},
			"project_team": map[string]any{"uid": "_:team"}},
		{"uid": "_:layoffs", "dgraph.type": "Project", "project_uuid": layoffs.String(), "project_name": "Layoffs plan", "project_deleted_at": live,
			"project_members": []map[string]any{{"uid": "_:maya"}, {"uid": "_:priya"}}, "project_admins": []map[string]any{{"uid": "_:maya"}},
			"project_team": map[string]any{"uid": "_:team"}},
	})

	// Indexed as creating them indexes them.
	now := time.Now().Unix()
	planDesc, faqDesc := "Draft the severance terms for the second round", "Answer the severance questions on the careers page"
	taskDomain.CreateTaskWithAttachmentsInOpensearch(&openSearchStruct.OpenSearchTask{Uuid: plan.String(), TaskName: "Severance letters",
		TaskDescription: &planDesc, TaskProjectUuid: layoffs.String(), TaskProjectName: "Layoffs plan", TaskStatus: "todo",
		TaskCreatedAt: now, TaskCreatedByUserUuid: people["maya"].String()},
		[]*dgraphStruct.DgraphAttachment{{Uuid: file.String(), FileName: "severance-round-two.xlsx", ObjectKey: "files/severance-round-two.xlsx"}},
		&dgraphStruct.DgraphUser{Uuid: people["maya"].String()})
	taskDomain.CreateTaskWithAttachmentsInOpensearch(&openSearchStruct.OpenSearchTask{Uuid: faq.String(), TaskName: "Severance FAQ page",
		TaskDescription: &faqDesc, TaskProjectUuid: website.String(), TaskProjectName: "Website", TaskStatus: "todo",
		TaskCreatedAt: now, TaskCreatedByUserUuid: people["maya"].String()}, nil, &dgraphStruct.DgraphUser{Uuid: people["maya"].String()})
	payrollDesc := "Send the severance amounts to payroll"
	taskDomain.CreateTaskWithAttachmentsInOpensearch(&openSearchStruct.OpenSearchTask{Uuid: payroll.String(), TaskName: "Severance payroll export",
		TaskDescription: &payrollDesc, TaskProjectUuid: layoffs.String(), TaskProjectName: "Layoffs plan", TaskStatus: "todo",
		TaskCreatedAt: now, TaskCreatedByUserUuid: people["priya"].String()}, nil, &dgraphStruct.DgraphUser{Uuid: people["priya"].String()})
	commentDomain.CreateTaskCommentWithAttachmentsInOpenSearch(&openSearchStruct.OpenSearchComment{Uuid: comment.String(),
		CommentBody: "Legal signed off the severance amounts", CommentByUserUuid: people["maya"].String(), CommentByUserFullName: "maya",
		CommentProjectUuid: layoffs.String(), CommentProjectName: "Layoffs plan", CommentTaskUuid: plan.String(), CommentCreatedAt: now}, nil)
	projectDomain.CreateProjectInOpenSearch(&openSearchStruct.OpenSearchProject{Uuid: layoffs.String(), ProjectName: "Layoffs plan",
		ProjectTeamUuid: team.String(), ProjectTeamName: "Design", ProjectCreatedAt: now})

	// The plan's work as each search answers it: the task, its comment, its
	// file, the project, and the task Priya made in it.
	secrets := []string{plan.String(), comment.String(), "severance-round-two.xlsx", layoffs.String(), payroll.String()}
	as := func(name string) context.Context {
		t.Helper()
		pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, people[name])
		if err != nil || pg == nil {
			t.Fatalf("load %s: %v", name, err)
		}
		gr, err := userDomain.GetActiveDgraphUserInfoByUUID(ctx, people[name].String())
		if err != nil || gr == nil {
			t.Fatalf("load %s's profile: %v", name, err)
		}
		return context.WithValue(ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *gr})
	}
	searches := map[string]func(who, text string) string{
		"the app's search": func(who, text string) string {
			raw, _ := json.Marshal(map[string]string{"global_search_text": text})
			rec := httptest.NewRecorder()
			globalSearchController.GetUnifiedGlobalSearch(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(as(who)))
			return rec.Body.String()
		},
		"the public API's search": func(who, text string) string {
			rec := httptest.NewRecorder()
			v1Controller.SearchV1(rec, httptest.NewRequest(http.MethodGet, "/?q="+text, nil).WithContext(as(who)))
			return rec.Body.String()
		},
	}
	found := func(body string) []string {
		var got []string
		for _, s := range secrets {
			if strings.Contains(body, s) {
				got = append(got, s)
			}
		}
		return got
	}
	eventually := func(what string, cond func() bool) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
			if cond() {
				return
			}
		}
		t.Fatalf("timed out waiting until %s", what)
	}

	for name, run := range searches {
		eventually("Maya finds the plan's work through "+name, func() bool { return len(found(run("maya", "severance"))) == len(secrets) })
		if got := found(run("tom", "severance")); len(got) != 0 {
			t.Errorf("Tom, in the team but not the plan, finds %v through %s", got, name)
		}
		if body := run("tom", "severance"); !strings.Contains(body, faq.String()) {
			t.Errorf("Tom doesn't find his own project's task through %s: %s", name, body)
		}
		if got := found(run("tom", "layoffs")); len(got) != 0 {
			t.Errorf("Tom finds the plan by its name through %s: %v", name, got)
		}
	}

	t.Run("the assistant's search", func(t *testing.T) {
		ollama := httptest.NewServer(fakeOllama{})
		defer ollama.Close()
		t.Setenv("OLLAMA_HOST", ollama.URL)
		if _, err := env.PG.Exec(`UPDATE ai_settings SET embedding_dimension = $1, rate_limit_per_min = 1000`, fakeEmbeddingDim); err != nil {
			t.Fatal(err)
		}
		if err := ai.InitAIService(); err != nil || !ai.GetService().IsEnabled() {
			t.Fatalf("AI did not come up enabled: %v", err)
		}
		t.Cleanup(func() {
			_, _ = env.PG.Exec(`UPDATE ai_settings SET enabled = false`)
			_ = ai.ReloadAIService(context.Background())
		})
		if err := opensearchInit.RecreateAIEmbeddingsIndex(ctx, fakeEmbeddingDim); err != nil {
			t.Fatalf("create the embeddings index: %v", err)
		}
		aiBusiness.RegisterSearchExecutors()
		tool, ok := ai.GetExecutor("search_workspace")
		if !ok {
			t.Fatal("search_workspace isn't registered")
		}
		ask := func(who string) string {
			t.Helper()
			out, _, err := tool(ctx, ai.ProposedAction{ToolName: "search_workspace", Params: map[string]string{"query": "severance"}}, people[who].String())
			if err != nil {
				t.Fatalf("search_workspace as %s: %v", who, err)
			}
			return out
		}
		// What the tool itself finds in one of its sections: Workspace is
		// what it recalls by meaning from the embeddings index, Memory what
		// the assistant kept from conversations; the names the global search
		// matched are a section of their own and never count here.
		// toolFindsIn runs it in c, which may carry who else asked for the run.
		toolFindsIn := func(c context.Context, who, query, section string) string {
			t.Helper()
			out, _, err := tool(c, ai.ProposedAction{ToolName: "search_workspace", Params: map[string]string{"query": query}}, people[who].String())
			if err != nil {
				t.Fatalf("search_workspace as %s: %v", who, err)
			}
			return toolSection(out, section)
		}
		toolFinds := func(who, query, section string) string {
			t.Helper()
			return toolFindsIn(ctx, who, query, section)
		}
		// A question that names nothing in the plan, so only meaning finds its task.
		const byMeaning = "redundancy paperwork"
		// The assistant's search as the app asks it, with the reader's profile.
		unified := func(who, query string) string {
			t.Helper()
			raw, _ := json.Marshal(map[string]string{"query": query})
			rec := httptest.NewRecorder()
			aiController.UnifiedSearch(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(as(who)))
			return rec.Body.String()
		}
		// What its Workspace group finds: what was written, recalled from the
		// embeddings index by meaning. The plan's task is there as indexing it
		// puts it, under the plan.
		indexEmbedding(t, map[string]any{"content_type": "task", "content_uuid": plan.String(), "task_uuid": plan.String(), "project_uuid": layoffs.String(),
			"content_text": "Severance letters: " + planDesc, "author_name": "maya", "created_date": now})
		workspace := func(who string) string {
			t.Helper()
			var body struct {
				Data aiBusiness.UnifiedSearchResponse `json:"data"`
			}
			out := unified(who, "severance")
			if err := json.Unmarshal([]byte(out), &body); err != nil {
				t.Fatalf("the assistant's search as %s: %v\n%s", who, err, out)
			}
			for _, g := range body.Data.Groups {
				if g.Source == aiBusiness.UnifiedSourceWorkspace {
					hits, _ := json.Marshal(g.Hits)
					return string(hits)
				}
			}
			t.Fatalf("the assistant's search as %s has no Workspace group:\n%s", who, out)
			return ""
		}
		if got := workspace("maya"); !strings.Contains(got, plan.String()) {
			t.Fatalf("Maya's workspace search doesn't find the plan's task: %s", got)
		}
		if got := found(workspace("tom")); len(got) != 0 {
			t.Errorf("Tom's workspace search finds %v", got)
		}
		if out := ask("maya"); !strings.Contains(out, plan.String()) {
			t.Fatalf("Maya's assistant doesn't find the plan's task:\n%s", out)
		}
		if out := ask("tom"); strings.Contains(out, plan.String()) || strings.Contains(out, "Severance letters") {
			t.Errorf("Tom's assistant finds the plan's task:\n%s", out)
		}
		// By meaning, the tool answers as /ai/search does: Priya, in the plan
		// but not its task's author, finds the task; Tom, never in the plan,
		// never does.
		if got := toolFinds("priya", byMeaning, "Docs, tasks, projects and channels"); strings.Contains(got, plan.String()) {
			t.Fatalf("%q names the plan's task, so it can't test meaning:\n%s", byMeaning, got)
		}
		if got := toolFinds("priya", byMeaning, "Workspace"); !strings.Contains(got, plan.String()) {
			t.Errorf("Priya's assistant, in the plan, doesn't find its task by meaning:\n%s", got)
		}
		if got := toolFinds("tom", byMeaning, "Workspace"); strings.Contains(got, plan.String()) || strings.Contains(got, "Severance letters") {
			t.Errorf("Tom's assistant finds the plan's task by meaning:\n%s", got)
		}
		// Maya's agent, in the plan, asked for by someone else keeps only what
		// both can see: asked by Tom, never in the plan, it finds no plan task
		// by meaning; asked by Priya, in the plan, it does.
		askedBy := func(asker string) context.Context {
			return ai.WithRunRequester(ctx, people[asker].String(), people["maya"].String())
		}
		if got := toolFindsIn(askedBy("tom"), "maya", byMeaning, "Workspace"); strings.Contains(got, plan.String()) || strings.Contains(got, "Severance letters") {
			t.Errorf("Maya's agent, asked by Tom, finds the plan's task by meaning:\n%s", got)
		}
		if got := toolFindsIn(askedBy("priya"), "maya", byMeaning, "Workspace"); !strings.Contains(got, plan.String()) {
			t.Errorf("Maya's agent, asked by Priya in the plan, doesn't find its task by meaning:\n%s", got)
		}
		// Taken off the plan, Priya's next search through the assistant no
		// longer finds its task, by name or by what it says; put back, the
		// next subtest starts from her in it.
		if got := workspace("priya"); !strings.Contains(got, plan.String()) {
			t.Fatalf("Priya's workspace search, in the plan, doesn't find its task: %s", got)
		}
		if out := ask("priya"); !strings.Contains(out, plan.String()) {
			t.Fatalf("Priya's assistant, in the plan, doesn't find its task:\n%s", out)
		}
		if err := projectBusiness.RemoveMemberFromProject(ctx, uids["priya"], people["priya"].String(), uids["layoffs"], layoffs.String()); err != nil {
			t.Fatal(err)
		}
		if out := ask("priya"); strings.Contains(out, plan.String()) || strings.Contains(out, "Severance letters") {
			t.Errorf("Priya's assistant, taken off the plan, still finds its task:\n%s", out)
		}
		for _, who := range []string{"priya", "tom"} {
			if got := toolFinds(who, byMeaning, "Workspace"); strings.Contains(got, plan.String()) || strings.Contains(got, "Severance letters") {
				t.Errorf("%s's assistant, out of the plan, finds its task by meaning:\n%s", who, got)
			}
		}
		if got := found(workspace("priya")); len(got) != 0 {
			t.Errorf("Priya's workspace search, taken off the plan, still finds %v", got)
		}
		if got := found(workspace("tom")); len(got) != 0 {
			t.Errorf("Tom's workspace search finds %v after Priya's removal", got)
		}
		if err := projectBusiness.AddMemberToProject(ctx, layoffs, uids["priya"], people["priya"].String()); err != nil {
			t.Fatal(err)
		}

		// What was said in a group is for the group's people. Priya leaves a
		// group of four, and her next search through the assistant no longer
		// finds it. The search reads her profile as the auth middleware does,
		// cached (as() over Redis): the cached profile lists her groups, and
		// the assistant's memory of what was said in them is scoped by it.
		t.Run("someone who leaves a group stops finding what was said in it", func(t *testing.T) {
			integration.SetupRedis(t)
			sam := uuid.New()
			exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'sam@acme.test', 'sam', 'sam', NOW(), NOW())`, sam)
			samUID := dg.Mutate(t, map[string]any{"uid": "_:sam", "dgraph.type": "User", "user_uuid": sam.String(), "user_name": "sam", "user_deleted_at": live})["sam"]
			raw, _ := json.Marshal(chatAdapter.ChatInfo{Participants: []string{uids["maya"], uids["tom"], uids["priya"], samUID}, TextHtml: "<p>Kickoff</p>"})
			rec := httptest.NewRecorder()
			chatController.CreateGroupChat(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(as("maya")))
			if rec.Code != http.StatusOK {
				t.Fatalf("Maya starts the group: %d %s", rec.Code, rec.Body.String())
			}
			grp, err := helpers.GenerateGroupID([]string{people["maya"].String(), people["tom"].String(), people["priya"].String(), sam.String()})
			if err != nil {
				t.Fatal(err)
			}
			// As the assistant keeps it from a message there.
			said := "The offsite venue is booked for March"
			if _, err := memoryModels.Upsert(ctx, memoryModels.UpsertInput{Kind: memoryModels.KindDecision, Content: said, ChatGrpID: grp,
				SourceType: memoryModels.SourceChat, Confidence: 80, DedupHash: memoryModels.DedupHash(memoryModels.KindDecision, said, "", "", grp)}); err != nil {
				t.Fatal(err)
			}
			lookUp := func(who string) string { return unified(who, "offsite venue") }
			if out := lookUp("priya"); !strings.Contains(out, said) {
				t.Fatalf("Priya, in the group, doesn't find what was said there:\n%s", out)
			}
			// The assistant's own tool answers the same: a member finds what
			// was said there, someone never in the group never does.
			nia := uuid.New()
			exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'nia@acme.test', 'nia', 'nia', NOW(), NOW())`, nia)
			dg.Mutate(t, map[string]any{"uid": "_:nia", "dgraph.type": "User", "user_uuid": nia.String(), "user_name": "nia", "user_deleted_at": live})
			people["nia"] = nia
			if got := toolFinds("priya", "offsite venue", "Memory"); !strings.Contains(got, said) {
				t.Errorf("Priya's assistant, in the group, doesn't find what was said there:\n%s", got)
			}
			if got := toolFinds("nia", "offsite venue", "Memory"); strings.Contains(got, said) {
				t.Errorf("Nia's assistant, never in the group, finds what was said there:\n%s", got)
			}
			priya := as("priya").Value(helpers.UserInfoContextKey).(userModels.UserInfo)
			if err := conversationBusiness.Leave(as("priya"), &priya, conversationBusiness.Ref{Kind: conversationBusiness.KindGroup, ID: grp}); err != nil {
				t.Fatalf("Priya leaves the group: %v", err)
			}
			if out := lookUp("priya"); strings.Contains(out, said) {
				t.Errorf("Priya's assistant, out of the group, still finds what was said there:\n%s", out)
			}
			if out := lookUp("tom"); !strings.Contains(out, said) {
				t.Errorf("Tom, still in the group, no longer finds what was said there:\n%s", out)
			}
			if got := toolFinds("priya", "offsite venue", "Memory"); strings.Contains(got, said) {
				t.Errorf("Priya's assistant's tool, out of the group, still finds what was said there:\n%s", got)
			}
			if got := toolFinds("tom", "offsite venue", "Memory"); !strings.Contains(got, said) {
				t.Errorf("Tom's assistant's tool, still in the group, doesn't find what was said there:\n%s", got)
			}
			if got := toolFinds("nia", "offsite venue", "Memory"); strings.Contains(got, said) {
				t.Errorf("Nia's assistant, never in the group, finds what was said there:\n%s", got)
			}
		})
	})

	t.Run("someone taken off the project stops finding it", func(t *testing.T) {
		if got := found(searches["the app's search"]("priya", "severance")); len(got) != len(secrets) {
			t.Fatalf("Priya, in the plan, finds only %v", got)
		}
		if err := projectBusiness.RemoveMemberFromProject(ctx, uids["priya"], people["priya"].String(), uids["layoffs"], layoffs.String()); err != nil {
			t.Fatal(err)
		}
		for name, run := range searches {
			if got := found(run("priya", "severance")); len(got) != 0 {
				t.Errorf("Priya, taken off the plan, still finds %v through %s", got, name)
			}
		}
	})
}

// toolSection is one "## <label>" section of what search_workspace answers the
// model with: its lines up to the next section, or "" when it has none.
func toolSection(out, label string) string {
	head := "## " + label + "\n"
	var start int
	switch {
	case strings.HasPrefix(out, head):
		start = len(head)
	case strings.Contains(out, "\n"+head):
		start = strings.Index(out, "\n"+head) + 1 + len(head)
	default:
		return ""
	}
	rest := out[start:]
	if end := strings.Index(rest, "\n## "); end >= 0 {
		return rest[:end+1]
	}
	return rest
}
