//go:build integration
// +build integration

package integration_test

// R1 for the search rows (asana-13, jira-13, linear-31, slack-16): every
// filter of the one grammar (status:, priority:, assignee:, project:, is:,
// from:, in:) and every saved search finds, for someone outside what they
// name, nothing at all: no row, no total, no count by kind. Against a real
// Postgres (task_views through migration 645), Dgraph and OpenSearch, through
// POST /query/search as each person, and saved searches through
// business/TaskView as each person.
//
// Run: go test -tags=integration ./tests/integration/ -run TestSearchFiltersAndSavedSearchesNeverReachPastTheReader -v

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	_ "github.com/akashc777/OneCamp/business/Conversation" // registers the channel rule, as the server links it
	taskViewBusiness "github.com/akashc777/OneCamp/business/TaskView"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	queryController "github.com/akashc777/OneCamp/controllers/SearchQuery"
	channelDomain "github.com/akashc777/OneCamp/domain/Channel"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestSearchFiltersAndSavedSearchesNeverReachPastTheReader(t *testing.T) {
	ctx := context.Background()
	t.Setenv("CONVERSATION_ACCESS_SOURCE", "graph")
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("connect: %v", err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// Sam is in the private #launch and the Q4 launch project; Olu is a
	// member of the workspace in neither. Gus is a guest and Bea a bot.
	sam, olu, gus, bea := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	launch, project, team := uuid.New(), uuid.New(), uuid.New()
	for name, id := range map[string]uuid.UUID{"sam": sam, "olu": olu} {
		exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2 || '@acme.test', $2, $2, NOW(), NOW())`, id, name)
	}
	exec(`INSERT INTO users (id, email_id, username, display_name, is_external, created_at, updated_at) VALUES ($1, 'gus@acme.test', 'gus', 'gus', true, NOW(), NOW())`, gus)
	exec(`INSERT INTO users (id, email_id, username, display_name, is_bot, created_at, updated_at) VALUES ($1, 'bea@acme.test', 'bea', 'bea', true, NOW(), NOW())`, bea)
	exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'launch', true)`, launch)
	exec(`INSERT INTO teams (id, team_name, created_by) VALUES ($1, 'Ops', $2)`, team, sam)
	exec(`INSERT INTO projects (id, project_name, team_id, created_by) VALUES ($1, 'Q4 launch', $2, $3)`, project, team, sam)
	live := "0001-01-01T00:00:00Z"
	dg.Mutate(t, []map[string]any{
		{"uid": "_:sam", "dgraph.type": "User", "user_uuid": sam.String(), "user_name": "sam",
			"user_projects": []map[string]any{{"uid": "_:project"}}, "user_channels": []map[string]any{{"uid": "_:launch"}}},
		{"uid": "_:olu", "dgraph.type": "User", "user_uuid": olu.String(), "user_name": "olu"},
		{"uid": "_:launch", "dgraph.type": "Channel", "ch_uuid": launch.String(), "ch_name": "launch",
			"ch_private": true, "ch_deleted_at": live, "ch_members": []map[string]any{{"uid": "_:sam"}}},
		{"uid": "_:project", "dgraph.type": "Project", "project_uuid": project.String(), "project_name": "Q4 launch",
			"project_deleted_at": live, "project_members": []map[string]any{{"uid": "_:sam"}}},
	})

	names := map[string]string{}
	task := func(name, title, status, priority string, assignee *string) {
		t.Helper()
		id := uuid.New()
		names[id.String()] = name
		exec(`INSERT INTO tasks (id, project_id, created_by) VALUES ($1, $2, $3)`, id, project, sam)
		taskDomain.CreateTaskWithAttachmentsInOpensearch(&openSearchStruct.OpenSearchTask{Uuid: id.String(), TaskName: title, TaskStatus: status,
			TaskPriority: priority, TaskAssigneeUuid: assignee, TaskProjectUuid: project.String(), TaskCreatedByUserUuid: sam.String()}, nil, nil)
	}
	samID := sam.String()
	task("shipped", "Launch checklist", "done", "high", &samID)
	task("rehearsal", "Launch rehearsal", "todo", "low", nil)
	post := uuid.New()
	names[post.String()] = "post"
	exec(`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, post, launch, sam)
	postDomain.CreatePostWithAttachmentsInOpenSearch(&openSearchStruct.OpenSearchPost{Uuid: post.String(), PostBody: "launch budget approved",
		PostByUserUuid: samID, PostChannelUuid: launch.String()}, nil)
	channelDomain.CreateChannelInOpenSearch(&openSearchStruct.OpenSearchChannel{Uuid: launch.String(), ChannelName: "launch"})
	if _, err := opensearchInit.OpenSearchClient.Indices.Refresh(ctx, &opensearchapi.IndicesRefreshReq{}); err != nil {
		t.Fatalf("refresh: %v", err)
	}

	// Each person as the server's session check loads them (requireAuth).
	infoOf := func(id uuid.UUID) userModels.UserInfo {
		t.Helper()
		_, pg, gr, err := userDomain.MemberSession(ctx, id)
		if err != nil || pg == nil || gr == nil {
			t.Fatalf("load %s: %v", id, err)
		}
		gr.IsAdmin = pg.IsAdmin
		return userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *gr}
	}
	asSam, asOlu := infoOf(sam), infoOf(olu)
	if len(asSam.UserDgraphInfo.Projects) == 0 || len(asSam.UserDgraphInfo.Channels) == 0 {
		t.Fatalf("Sam's node holds no project or channel: %+v", asSam.UserDgraphInfo)
	}

	type answer struct {
		code   int
		found  string
		total  int
		counts int
		text   string
	}
	ask := func(as userModels.UserInfo, body map[string]string) answer {
		t.Helper()
		raw, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/query/search", strings.NewReader(string(raw)))
		queryController.SearchQuery(rec, r.WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, as)))
		out := answer{code: rec.Code}
		if rec.Code != http.StatusOK {
			return out
		}
		var got struct {
			Data struct {
				Page []struct {
					Task *struct {
						Uuid string `json:"task_id"`
					} `json:"task"`
					Post *struct {
						Uuid string `json:"post_id"`
					} `json:"post"`
					Type string `json:"type"`
				} `json:"page"`
				Total  int            `json:"total"`
				Totals map[string]int `json:"totals"`
				Query  struct {
					Text string `json:"text"`
				} `json:"query"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v", rec.Body.String(), err)
		}
		var found []string
		for _, h := range got.Data.Page {
			switch {
			case h.Task != nil:
				found = append(found, names[h.Task.Uuid])
			case h.Post != nil:
				found = append(found, names[h.Post.Uuid])
			default:
				found = append(found, "?"+h.Type)
			}
		}
		sort.Strings(found)
		out.found, out.total, out.text = strings.Join(found, " "), got.Data.Total, got.Data.Query.Text
		for _, n := range got.Data.Totals {
			out.counts += n
		}
		return out
	}

	// Each filter finds what it names for Sam, and for Olu nothing, not even
	// a count.
	for q, want := range map[string]string{
		"status:done":                   "shipped",
		"status:todo launch":            "rehearsal",
		"priority >= high":              "shipped",
		"priority < medium":             "rehearsal",
		"assignee:@sam":                 "shipped",
		"is:open":                       "rehearsal",
		"is:unassigned":                 "rehearsal",
		"is:done OR is:unassigned":      "rehearsal shipped",
		`project:"Q4 launch" -is:done`:  "rehearsal",
		"from:@sam budget":              "post",
		"in:#launch budget":             "post",
		"launch -status:done type:task": "rehearsal",
	} {
		if got := ask(asSam, map[string]string{"q": q}); got.code != http.StatusOK || got.found != want {
			t.Errorf("Sam, %q: %d [%s], want [%s]", q, got.code, got.found, want)
		}
		if got := ask(asOlu, map[string]string{"q": q}); got.code != http.StatusOK || got.found != "" || got.total != 0 || got.counts != 0 {
			t.Errorf("Olu, %q: %d [%s], total %d, counts %d; want nothing at all", q, got.code, got.found, got.total, got.counts)
		}
	}

	// Saved searches: Sam keeps one to himself and shares one; Olu lists only
	// the shared one, without what it keeps, and running it finds him nothing
	// and names nothing he may not open; Sam's own is the same 404 to him as
	// one that isn't there.
	samSubject := accessBusiness.SubjectOf(&asSam)
	oluSubject := accessBusiness.SubjectOf(&asOlu)
	mine, err := taskViewBusiness.Save(ctx, samSubject, workAccess.ViewScopeSearch, "My launch", json.RawMessage(`{"q":"in:#launch budget"}`), "")
	if err != nil {
		t.Fatalf("Sam saves a search: %v", err)
	}
	shared, err := taskViewBusiness.Save(ctx, samSubject, workAccess.ViewScopeSearch, "Launch work",
		json.RawMessage(`{"q":"in:#launch OR project:\"Q4 launch\" OR assignee:@sam"}`), taskViewModel.Workspace)
	if err != nil {
		t.Fatalf("Sam shares a search: %v", err)
	}
	if string(mine.State) != "{}" || string(shared.State) != "{}" {
		t.Errorf("a saved search came back with its state: %s, %s", mine.State, shared.State)
	}
	list, err := taskViewBusiness.ListFor(ctx, oluSubject, workAccess.ViewScopeSearch)
	if err != nil {
		t.Fatalf("Olu's saved searches: %v", err)
	}
	if len(list.Views) != 1 || list.Views[0].Id != shared.Id || string(list.Views[0].State) != "{}" || list.Views[0].Rights.Change {
		t.Errorf("Olu lists %+v; want only the shared one, without its state, his to read only", list.Views)
	}
	if got := ask(asSam, map[string]string{"view": shared.Id.String()}); got.code != http.StatusOK || got.found != "post rehearsal shipped" || !strings.Contains(got.text, "#launch") {
		t.Errorf("Sam runs the shared one: %d [%s] %q", got.code, got.found, got.text)
	}
	got := ask(asOlu, map[string]string{"view": shared.Id.String(), "q": "launch"})
	if got.code != http.StatusOK || got.found != "" || got.total != 0 || got.counts != 0 {
		t.Errorf("Olu runs the shared one: %d [%s], total %d, counts %d; want nothing", got.code, got.found, got.total, got.counts)
	}
	if strings.Contains(got.text, "launch") || !strings.Contains(got.text, "(hidden)") {
		t.Errorf("Olu reads the shared one as %q; want what he may not open hidden", got.text)
	}
	// Nor does anything in the answer he is sent (the query's tree included)
	// carry a label or an id of what Sam's search names that Olu may not
	// open: the private channel, the private project and, when Olu is the
	// public demo's visitor (who sees only the demo's own people), Sam.
	raw := func(as userModels.UserInfo, view string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/query/search", strings.NewReader(`{"view":"`+view+`"}`))
		queryController.SearchQuery(rec, r.WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, as)))
		if rec.Code != http.StatusOK {
			t.Errorf("Olu runs the shared one: %d", rec.Code)
		}
		return rec.Body.String()
	}
	leaks := func(who, body string, names ...string) {
		t.Helper()
		for _, leak := range names {
			if i := strings.Index(strings.ToLower(body), strings.ToLower(leak)); i >= 0 {
				t.Errorf("%s is sent %q: ...%s...", who, leak, body[max(0, i-100):min(len(body), i+40)])
			}
		}
	}
	body := raw(asOlu, shared.Id.String())
	leaks("Olu", body, "launch", launch.String(), project.String())
	if !strings.Contains(body, "@sam") {
		t.Errorf("Olu, who may see Sam, isn't sent Sam as he reads him: %s", body)
	}
	t.Setenv("DEMO_MODE", "true")
	t.Setenv("DEMO_USER_EMAIL", "olu@acme.test")
	leaks("Olu as the demo's visitor", raw(asOlu, shared.Id.String()), "launch", launch.String(), project.String(), "@sam", sam.String())
	t.Setenv("DEMO_MODE", "false")
	for name, id := range map[string]string{"Sam's own": mine.Id.String(), "one that isn't there": uuid.NewString()} {
		if got := ask(asOlu, map[string]string{"view": id}); got.code != http.StatusNotFound {
			t.Errorf("Olu runs %s: %d, want 404", name, got.code)
		}
	}
	if _, err := taskViewBusiness.Update(ctx, oluSubject, shared.Id, taskViewBusiness.Change{State: json.RawMessage(`{"q":"launch"}`)}); !errors.Is(err, taskViewBusiness.ErrForbidden) {
		t.Errorf("Olu changes Sam's shared search: %v, want ErrForbidden", err)
	}
	if err := taskViewBusiness.Delete(ctx, oluSubject, mine.Id); !errors.Is(err, taskViewBusiness.ErrNotFound) {
		t.Errorf("Olu deletes Sam's own search: %v, want ErrNotFound", err)
	}

	// A guest and a bot: Sam's shared search is to them the same 404 as one
	// that isn't there; each may keep a search to themselves, and is refused
	// sharing it, which leaves it their own.
	for name, id := range map[string]uuid.UUID{"Gus (a guest)": gus, "Bea (a bot)": bea} {
		var as userModels.UserInfo
		as.UserPostgresInfo.Id, as.UserDgraphInfo.Uuid = id, id.String()
		for view, of := range map[string]string{shared.Id.String(): "Sam's shared search", uuid.NewString(): "one that isn't there"} {
			if got := ask(as, map[string]string{"view": view}); got.code != http.StatusNotFound {
				t.Errorf("%s runs %s: %d, want 404", name, of, got.code)
			}
		}
		who := accessBusiness.Subject{UserUUID: id.String()}
		own, err := taskViewBusiness.Save(ctx, who, workAccess.ViewScopeSearch, "Budget", json.RawMessage(`{"q":"budget"}`), "")
		if err != nil {
			t.Fatalf("%s keeps a search: %v", name, err)
		}
		ws := taskViewModel.Workspace
		if _, err := taskViewBusiness.Update(ctx, who, own.Id, taskViewBusiness.Change{Visibility: &ws}); !errors.Is(err, taskViewBusiness.ErrVisibility) {
			t.Errorf("%s shares their search: %v, want ErrVisibility", name, err)
		}
		if _, err := taskViewBusiness.Save(ctx, who, workAccess.ViewScopeSearch, "Budget", json.RawMessage(`{"q":"budget"}`), ws); !errors.Is(err, taskViewBusiness.ErrVisibility) {
			t.Errorf("%s saves it shared: %v, want ErrVisibility", name, err)
		}
		owners, err := taskViewModel.OwnersOf(ctx, []uuid.UUID{own.Id})
		if err != nil || owners[own.Id].Visibility != taskViewModel.Personal {
			t.Errorf("%s's search after: %+v %v, want it still their own", name, owners[own.Id], err)
		}
	}
}
