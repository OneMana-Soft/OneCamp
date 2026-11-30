//go:build integration
// +build integration

package integration_test

// A search hands out a labelled doc's words only as the doc's label says
// (business/Label MayLeave), when the search itself leaves the workspace:
// the public API's search through an API token (TokenRead). A hit the label
// keeps is still listed by its title, as every doc the asker may open is; its
// snippet and highlights are not. The app's own search is unchanged.
//
// Without AI there is no MCP and no agent: the AI edition also checks MCP's
// search_workspace through a token and search_workspace in the run of an
// agent whose brain is outside the workspace (ExternalShare).
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestContentLeavesThroughSearchAsTheLabelSays' -v

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	globalSearchController "github.com/akashc777/OneCamp/controllers/GlobalSearch"
	v1Controller "github.com/akashc777/OneCamp/controllers/V1"
	docDomain "github.com/akashc777/OneCamp/domain/Doc"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestContentLeavesThroughSearchAsTheLabelSays(t *testing.T) {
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

	sponsor := seedPerson(t, env.PG, "Sana")
	// Each doc's body holds the word it is searched by and another word: a
	// search that hands out the doc's words shows the other one.
	type searched struct{ key, id, title, by, other string }
	kept := searched{"kept", uuid.NewString(), "Board notes", "Kestrelwood", "Thornbury"}
	guests := searched{"guests", uuid.NewString(), "Partner notes", "Marrowfen", "Quillhaven"}
	open := searched{"open", uuid.NewString(), "Team notes", "Brackenwold", "Larkspire"}
	body := func(d searched) string { return d.by + " closes in May with " + d.other + "." }
	graph := []map[string]any{{"uid": "_:sponsor", "dgraph.type": "User", "user_uuid": sponsor, "user_name": "sana", "user_full_name": "Sana"}}
	for _, d := range []searched{kept, guests, open} {
		graph = append(graph, map[string]any{"uid": "_:" + d.key, "dgraph.type": "Doc", "doc_uuid": d.id, "doc_private": true,
			"doc_title": d.title, "doc_body": "<p>" + body(d) + "</p>", "doc_deleted_at": "0001-01-01T00:00:00Z",
			"doc_created_by": map[string]any{"uid": "_:sponsor"}, "doc_owner": map[string]any{"uid": "_:sponsor"}})
	}
	uids := dg.Mutate(t, graph)
	for _, d := range []searched{kept, guests, open} {
		if err := docDomain.WriteDocSearchNow(ctx, d.id, false); err != nil {
			t.Fatalf("index %s: %v", d.title, err)
		}
	}

	owner := uuid.MustParse(sponsor)
	who := labelBusiness.Who{UserUID: uids["sponsor"], UserUUID: sponsor, UserID: owner}
	labelled := func(item, name string, rules ...string) {
		t.Helper()
		l, err := labelBusiness.Define(ctx, labelBusiness.Who{Admin: true, UserID: owner}, labelBusiness.Input{Name: &name, Rules: &rules})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := labelBusiness.Put(ctx, who, "doc", item, &l.ID); err != nil {
			t.Fatal(err)
		}
	}
	labelled(kept.id, "Confidential", labelBusiness.RuleNoExport)
	labelled(guests.id, "Internal", labelBusiness.RuleNoGuestLinks)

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

	t.Run("the public API's search lists a doc no_export keeps by its title, with none of its words", func(t *testing.T) {
		got := apiSearch(kept.by)
		if !strings.Contains(got, kept.title) {
			t.Fatalf("a token's search lost the labelled doc's hit: %s", got)
		}
		if strings.Contains(got, kept.other) {
			t.Errorf("a token's search handed out the words of a doc labelled Confidential: %s", got)
		}
		for _, d := range []searched{open, guests} {
			if got := apiSearch(d.by); !strings.Contains(got, d.other) {
				t.Errorf("a token's search lost the words of %s, which its label lets a token read: %s", d.title, got)
			}
		}
	})

	t.Run("the app's own search shows a labelled doc's words as before", func(t *testing.T) {
		if got := appSearch(kept.by); !strings.Contains(got, kept.other) {
			t.Errorf("the app's search lost the labelled doc's words: %s", got)
		}
	})

}
