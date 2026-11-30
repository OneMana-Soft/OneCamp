//go:build integration
// +build integration

package integration_test

// A remote brain (an agent's AG-UI or A2A endpoint, outside the workspace) is
// handed a doc's words by the tools its run calls only as the doc's label
// says (business/Label MayLeave, ExternalShare): the tool's result for a doc
// whose label has no_export, or no_guest_links, is the label's refusal, and an
// unlabelled doc is read as before.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestContentLeavesThroughARemoteBrainsTools' -v

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	agentBusiness "github.com/akashc777/OneCamp/business/AIAgent"
	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	agentModel "github.com/akashc777/OneCamp/models/postgres/AIAgent"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// The read_doc calls the remote brain asks for, by call id.
const (
	callReadKept   = "c-read-kept"
	callReadGuests = "c-read-guests"
	callReadOpen   = "c-read-open"
)

func TestContentLeavesThroughARemoteBrainsTools(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	integration.SetupOpenSearch(t)

	ollama := httptest.NewServer(fakeOllama{})
	defer ollama.Close()
	t.Setenv("OLLAMA_HOST", ollama.URL)
	if _, err := env.PG.Exec(`UPDATE ai_settings SET embedding_dimension = $1, rate_limit_per_min = 1000`, fakeEmbeddingDim); err != nil {
		t.Fatal(err)
	}
	if err := ai.InitAIService(); err != nil {
		t.Fatalf("init AI: %v", err)
	}
	t.Cleanup(func() {
		_, _ = env.PG.Exec(`UPDATE ai_settings SET enabled = false`)
		_ = ai.ReloadAIService(context.Background())
	})

	sponsor := seedPerson(t, env.PG, "Sana")
	const keptWord, guestsWord, openWord = "Kestrelwood", "Marrowfen", "Standup"
	kept, guests, open := uuid.NewString(), uuid.NewString(), uuid.NewString()
	doc := func(key, id, title, body string) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Doc", "doc_uuid": id, "doc_private": true, "doc_title": title,
			"doc_body": body, "doc_deleted_at": "0001-01-01T00:00:00Z",
			"doc_created_by": map[string]any{"uid": "_:sponsor"}, "doc_owner": map[string]any{"uid": "_:sponsor"}}
	}
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:sponsor", "dgraph.type": "User", "user_uuid": sponsor, "user_name": "sana", "user_full_name": "Sana"},
		doc("kept", kept, "Board notes", "<p>Acquisition of "+keptWord+" closes in May.</p>"),
		doc("guests", guests, "Partner notes", "<p>"+guestsWord+" signs the pilot.</p>"),
		doc("open", open, "Team notes", "<p>"+openWord+" moves to ten.</p>"),
	})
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
	labelled(kept, "Confidential", labelBusiness.RuleNoExport)
	labelled(guests, "Internal", labelBusiness.RuleNoGuestLinks)

	brain := newScriptedBrain(t, map[string]map[string]any{
		callReadKept:   {"tool": "read_doc", "args": map[string]any{"doc_uuid": kept}},
		callReadGuests: {"tool": "read_doc", "args": map[string]any{"doc_uuid": guests}},
		callReadOpen:   {"tool": "read_doc", "args": map[string]any{"doc_uuid": open}},
	})
	// The scripted brain listens on loopback; where a remote may be is not
	// what is under test.
	t.Cleanup(agentBusiness.LetRemotesReachThisNetworkForTest())
	agentID := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO ai_agents (id, name, created_by, trigger_type, max_steps, enabled_tools, agui_endpoint)
		VALUES ($1, 'Reader', $2, 'mention', 4, '["read_doc"]', $3)`, agentID, sponsor, brain.URL); err != nil {
		t.Fatalf("seed agent: %v", err)
	}
	agent, err := agentModel.GetAgentByID(ctx, agentID)
	if err != nil || agent == nil {
		t.Fatalf("load agent: %v", err)
	}

	// readsOf checks what a remote brain's read_doc calls were handed (obs, by call).
	readsOf := func(t *testing.T, obs map[string]string) {
		t.Helper()
		for _, c := range []struct{ call, word, label string }{
			{callReadKept, keptWord, "Confidential"},
			{callReadGuests, guestsWord, "Internal"},
		} {
			got := obs[c.call]
			if strings.Contains(got, c.word) {
				t.Errorf("a remote brain's read_doc was handed the words of a doc labelled %s: %q", c.label, got)
			}
			if !strings.Contains(got, "labelled "+c.label+":") {
				t.Errorf("a remote brain's read_doc of a doc labelled %s isn't the label's refusal: %q", c.label, got)
			}
		}
		if got := obs[callReadOpen]; !strings.Contains(got, openWord) {
			t.Errorf("a remote brain's read_doc of an unlabelled doc lost its words: %q", got)
		}
	}
	// A run a token asked for reads through the API, and its words go to the
	// brain all the same.
	for _, run := range []struct {
		name string
		ctx  context.Context
	}{
		{"a run no token asked for", ctx},
		{"a run a token asked for", helpers.WithActsThroughToken(ctx)},
	} {
		t.Run(run.name, func(t *testing.T) {
			readsOf(t, brain.run(t, func() {
				agentBusiness.RunAgent(run.ctx, agent, agentModel.TriggerSchedule, "", false)
			}))
		})
	}
}
