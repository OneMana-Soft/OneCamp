//go:build integration

package business

// R1 for "Filter with AI" (jira-13, linear-31): the model's text names only
// what the asker may open. A fake model answers with a private channel and a
// project the asker is outside of; for the outsider the words come back
// (never the model's names), and searching them finds nothing, not even a
// count. For the member the same answer is used and finds the post, so the
// outsider's nothing is their reach, not the setup. Against a real Postgres,
// Dgraph and OpenSearch, through POST /query/search as each person.
//
// Run: go test -tags=integration ./business/AI/ -run TestFilterWithAINeverNamesWhatTheAskerCantSee -v

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	_ "github.com/akashc777/OneCamp/business/Conversation" // registers the channel rule, as the server links it
	_ "github.com/akashc777/OneCamp/business/GlobalSearch" // registers the task fields, as the server links it
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	queryController "github.com/akashc777/OneCamp/controllers/SearchQuery"
	channelDomain "github.com/akashc777/OneCamp/domain/Channel"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestFilterWithAINeverNamesWhatTheAskerCantSee(t *testing.T) {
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
	// member of the workspace in neither.
	sam, olu := uuid.New(), uuid.New()
	launch, project, team := uuid.New(), uuid.New(), uuid.New()
	for name, id := range map[string]uuid.UUID{"sam": sam, "olu": olu} {
		exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2 || '@acme.test', $2, $2, NOW(), NOW())`, id, name)
	}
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
	post := uuid.New()
	exec(`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, post, launch, sam)
	postDomain.CreatePostWithAttachmentsInOpenSearch(&openSearchStruct.OpenSearchPost{Uuid: post.String(), PostBody: "launch budget approved",
		PostByUserUuid: sam.String(), PostChannelUuid: launch.String()}, nil)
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
	askerOf := func(u userModels.UserInfo) searchQuery.Asker {
		return searchQuery.Asker{Subject: accessBusiness.SubjectOf(&u), Email: u.UserPostgresInfo.EmailID}
	}

	// The fake model always answers named: first the private channel, then
	// the project.
	named := `in:#launch budget`
	was := askFilterModel
	t.Cleanup(func() { askFilterModel = was })
	asks := 0
	askFilterModel = func(context.Context, string, string, string) (string, error) {
		asks++
		out, _ := json.Marshal(map[string]string{"text": named})
		return string(out), nil
	}

	searchAs := func(as userModels.UserInfo, q string) (rows, total, counts int) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"q": q})
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/query/search", strings.NewReader(string(raw)))
		queryController.SearchQuery(rec, r.WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, as)))
		if rec.Code != http.StatusOK {
			t.Fatalf("search %q: %d %s", q, rec.Code, rec.Body.String())
		}
		var got struct {
			Data struct {
				Page   []json.RawMessage `json:"page"`
				Total  int               `json:"total"`
				Totals map[string]int    `json:"totals"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v", rec.Body.String(), err)
		}
		for _, n := range got.Data.Totals {
			counts += n
		}
		return len(got.Data.Page), got.Data.Total, counts
	}

	// Olu: the model's names are not used (asked twice, then the words), and
	// the words find nothing of #launch, not even a count.
	words := "the launch budget"
	text, used, err := QueryFromWords(ctx, askerOf(asOlu), words)
	if err != nil || used || text != words || asks != 2 {
		t.Fatalf("Olu: %q used=%v err=%v after %d asks, want the words back after 2", text, used, err, asks)
	}
	if strings.Contains(text, "#launch") {
		t.Fatalf("Olu's text names what they can't open: %q", text)
	}
	if rows, total, counts := searchAs(asOlu, text); rows != 0 || total != 0 || counts != 0 {
		t.Fatalf("Olu searching %q: %d rows, total %d, counts %d; want nothing", text, rows, total, counts)
	}
	// The model's own text, typed by Olu, reads its names as nothing too.
	if rows, total, counts := searchAs(asOlu, named); rows != 0 || total != 0 || counts != 0 {
		t.Fatalf("Olu searching %q: %d rows, total %d, counts %d; want nothing", named, rows, total, counts)
	}

	// Sam: the same answer builds as Sam, is used, and finds the post.
	asks = 0
	text, used, err = QueryFromWords(ctx, askerOf(asSam), words)
	if err != nil || !used || text != named || asks != 1 {
		t.Fatalf("Sam: %q used=%v err=%v after %d asks, want the model's text after 1", text, used, err, asks)
	}
	if rows, total, _ := searchAs(asSam, text); rows != 1 || total != 1 {
		t.Fatalf("Sam searching %q: %d rows, total %d; want the post", text, rows, total)
	}

	// A project Olu is outside of: the words for Olu, the model's text for Sam.
	named = `project:"Q4 launch" is:open`
	asks = 0
	if text, used, err := QueryFromWords(ctx, askerOf(asOlu), "open launch tasks"); err != nil || used || text != "open launch tasks" || asks != 2 {
		t.Fatalf("Olu, a project: %q used=%v err=%v after %d asks, want the words back after 2", text, used, err, asks)
	}
	asks = 0
	if text, used, err := QueryFromWords(ctx, askerOf(asSam), "open launch tasks"); err != nil || !used || text != named || asks != 1 {
		t.Fatalf("Sam, a project: %q used=%v err=%v after %d asks, want the model's text after 1", text, used, err, asks)
	}
}
