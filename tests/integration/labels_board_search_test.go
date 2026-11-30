//go:build integration
// +build integration

package integration_test

// A search hands out a labelled board's words only as the board's label says,
// as it does a doc's (labels_search_test.go). The board's words reach search
// the way a save puts them there: a collab save, then the board's text on its
// search entry (board_text, which the public API's search highlights) and on
// its AI entry (which MCP's search_workspace shows as a hit's snippet). Through
// an API token, a board no_export keeps is listed by its title with none of its
// words, and search_workspace shows none of them; the app's own search finds
// the board with its words, as before.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestContentLeavesThroughSearchOfABoardAsTheLabelSays' -v

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	boardAdapter "github.com/akashc777/OneCamp/adapter/Board"
	boardBusiness "github.com/akashc777/OneCamp/business/Board"
	"github.com/akashc777/OneCamp/business/Board/scene"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	globalSearchController "github.com/akashc777/OneCamp/controllers/GlobalSearch"
	v1Controller "github.com/akashc777/OneCamp/controllers/V1"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestContentLeavesThroughSearchOfABoardAsTheLabelSays(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("create the indices: %v", err)
	}
	// Boards keep their state in object storage, as installs do.
	integration.SetupMinio(t, "labels-board-search")

	ollama := httptest.NewServer(fakeOllama{})
	defer ollama.Close()
	t.Setenv("OLLAMA_HOST", ollama.URL)
	if _, err := env.PG.Exec(`UPDATE ai_settings SET embedding_dimension = $1, rate_limit_per_min = 1000`, fakeEmbeddingDim); err != nil {
		t.Fatal(err)
	}
	if err := ai.InitAIService(); err != nil || !ai.GetService().IsEnabled() {
		t.Fatalf("the AI did not come up: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.PG.Exec(`UPDATE ai_settings SET enabled = false`)
		_ = ai.ReloadAIService(context.Background())
	})
	if err := opensearchInit.RecreateAIEmbeddingsIndex(ctx, fakeEmbeddingDim); err != nil {
		t.Fatalf("create the embeddings index: %v", err)
	}

	sponsor := seedPerson(t, env.PG, "Sana")
	uids := dg.Mutate(t, []map[string]any{{"uid": "_:sponsor", "dgraph.type": "User", "user_uuid": sponsor,
		"user_name": "sana", "user_full_name": "Sana"}})
	sana := &dgraphStruct.DgraphUser{Uid: uids["sponsor"], Uuid: sponsor, UserName: "sana"}

	// Each board's note holds the word it is searched by and another word: a
	// search that hands out the board's words shows the other one.
	type searched struct{ id, title, by, other string }
	kept := searched{title: "Pricing board", by: "Kestrelwood", other: "Thornbury"}
	open := searched{title: "Team board", by: "Brackenwold", other: "Larkspire"}
	for _, b := range []*searched{&kept, &open} {
		board, err := boardBusiness.CreateBoard(ctx, sana, &boardAdapter.InputCreateBoard{BoardTitle: b.title, BoardPrivate: true})
		if err != nil {
			t.Fatalf("create %s: %v", b.title, err)
		}
		b.id = board.Uuid
		frame := scene.Frame("f1", "Plans", 0, 0, 400, 400, 1)
		note := scene.Text("t1", 10, 10, 300, b.by+" closes in May with "+b.other+".", scene.TextStyle{}, 1)
		note["frameId"] = "f1"
		state, _, err := scene.State(11, []scene.Element{frame, note}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := boardBusiness.UpdateBoardFromCollab(ctx, &boardAdapter.InputBoardCollabUpdate{BoardUuid: b.id, State: state,
			Snippet: "2 elements"}); err != nil {
			t.Fatalf("save %s: %v", b.title, err)
		}
	}

	owner := uuid.MustParse(sponsor)
	name, rules := "Confidential", []string{labelBusiness.RuleNoExport}
	l, err := labelBusiness.Define(ctx, labelBusiness.Who{Admin: true, UserID: owner}, labelBusiness.Input{Name: &name, Rules: &rules})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := labelBusiness.Put(ctx, labelBusiness.Who{UserUID: uids["sponsor"], UserUUID: sponsor, UserID: owner}, "board", kept.id, &l.ID); err != nil {
		t.Fatalf("label %s: %v", kept.title, err)
	}

	info := userModels.UserInfo{}
	info.UserPostgresInfo.Id = owner
	info.UserPostgresInfo.EmailID = sponsor[:8] + "@example.test"
	info.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uids["sponsor"], Uuid: sponsor}
	inApp := context.WithValue(ctx, helpers.UserInfoContextKey, info)
	viaToken := context.WithValue(inApp, helpers.ApiTokenIDContextKey, uuid.NewString())
	apiSearch := func(text string) string {
		rec := httptest.NewRecorder()
		v1Controller.SearchV1(rec, httptest.NewRequest(http.MethodGet, "/?q="+text, nil).WithContext(viaToken))
		return rec.Body.String()
	}
	appSearch := func(text string) string {
		raw, _ := json.Marshal(map[string]string{"global_search_text": text})
		rec := httptest.NewRecorder()
		globalSearchController.GetUnifiedGlobalSearch(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw))).WithContext(inApp))
		return rec.Body.String()
	}

	// The board's text is written a few seconds after its save, on both entries.
	for _, b := range []searched{kept, open} {
		eventually(t, b.title+"'s words in search", func() bool { return strings.Contains(appSearch(b.by), b.other) })
		eventually(t, b.title+"'s words on its AI entry", func() bool {
			hits, err := ai.SearchSimilar(ctx, b.by, sponsor, nil, nil, nil, 20)
			if err != nil {
				return false
			}
			for _, h := range hits {
				if h.ContentType == ai.BoardContentType && h.ContentUUID == b.id && strings.Contains(h.ContentText, b.other) {
					return true
				}
			}
			return false
		})
	}

	t.Run("the public API's search lists a board no_export keeps by its title, with none of its words", func(t *testing.T) {
		got := apiSearch(kept.by)
		if !strings.Contains(got, kept.title) {
			t.Fatalf("a token's search lost the labelled board's hit: %s", got)
		}
		if strings.Contains(got, kept.other) {
			t.Errorf("a token's search handed out the words of a board labelled Confidential: %s", got)
		}
		if got := apiSearch(open.by); !strings.Contains(got, open.other) {
			t.Errorf("a token's search lost an unlabelled board's words: %s", got)
		}
	})

	t.Run("MCP's search_workspace through a token hands out no words of a board no_export keeps", func(t *testing.T) {
		exec, ok := ai.GetExecutor("search_workspace")
		if !ok {
			t.Fatal("search_workspace isn't registered")
		}
		// A query that names neither board: search_workspace lists a board its
		// title or text matches by name only, so the boards here come from
		// their AI entries, with their words as the snippet.
		got, _, err := exec(viaToken, ai.ProposedAction{ToolName: "search_workspace", Params: map[string]string{"query": "forecast"}}, sponsor)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, kept.other) {
			t.Errorf("a token's search_workspace handed out the words of a board labelled Confidential: %q", got)
		}
		if !strings.Contains(got, open.other) {
			t.Errorf("a token's search_workspace lost an unlabelled board's words: %q", got)
		}
	})

	t.Run("the app's own search finds a labelled board with its words, as before", func(t *testing.T) {
		if got := appSearch(kept.by); !strings.Contains(got, kept.title) || !strings.Contains(got, kept.other) {
			t.Errorf("the app's search lost the labelled board or its words: %s", got)
		}
	})
}
