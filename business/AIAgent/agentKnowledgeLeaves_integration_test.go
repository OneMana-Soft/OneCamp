//go:build integration

package business

import (
	"context"
	"strings"
	"testing"

	labelBusiness "github.com/akashc777/OneCamp/business/Label"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/AIAgent"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// An agent's knowledge built for a remote brain (an endpoint outside the
// workspace) leaves out each doc whose label keeps it in (no_export, and
// no_guest_links, each on its own), and names it; the workspace's own
// provider is grounded on every doc as before.
func TestContentLeavesAgentKnowledgeForARemoteBrain(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	integration.SetupRedis(t)

	owner := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2, 'sana', 'Sana', NOW(), NOW())`,
		owner, owner.String()[:8]+"@example.test"); err != nil {
		t.Fatal(err)
	}
	const word, guestWord = "Kestrelwood", "Marrowfen"
	board, partner, open := uuid.NewString(), uuid.NewString(), uuid.NewString()
	doc := func(key, id, title, body string) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Doc", "doc_uuid": id, "doc_private": true, "doc_title": title,
			"doc_body": body, "doc_deleted_at": "0001-01-01T00:00:00Z",
			"doc_created_by": map[string]any{"uid": "_:owner"}, "doc_owner": map[string]any{"uid": "_:owner"}}
	}
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:owner", "dgraph.type": "User", "user_uuid": owner.String(), "user_name": "sana", "user_full_name": "Sana"},
		doc("board", board, "Board notes", "<p>Acquisition of "+word+" closes in May.</p>"),
		doc("partner", partner, "Partner notes", "<p>"+guestWord+" signs the pilot.</p>"),
		doc("open", open, "Team notes", "<p>Standup moves to ten.</p>"),
	})
	who := labelBusiness.Who{UserUID: uids["owner"], UserUUID: owner.String(), UserID: owner}
	// labelled puts on item a new label with rules: one label for each rule a
	// remote brain's knowledge answers to.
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
	labelled(board, "Confidential", labelBusiness.RuleNoExport)
	labelled(partner, "Internal", labelBusiness.RuleNoGuestLinks)

	agent := &model.AiAgent{CreatedBy: owner, Knowledge: `[{"type":"doc","id":"` + board + `","label":"Board notes"},` +
		`{"type":"doc","id":"` + partner + `","label":"Partner notes"},{"type":"doc","id":"` + open + `","label":"Team notes"}]`}
	if kc, left := buildKnowledgeContext(ctx, agent); !strings.Contains(kc, word) || !strings.Contains(kc, guestWord) ||
		!strings.Contains(kc, "Standup") || len(left) != 0 {
		t.Fatalf("the workspace's own provider is grounded on every doc as before: %q, left out %+v", kc, left)
	}
	agent.AGUIEndpoint = "https://brain.example.test/agui"
	kc, left := buildKnowledgeContext(ctx, agent)
	for _, want := range []struct{ id, title, label string }{{board, "Board notes", "Confidential"}, {partner, "Partner notes", "Internal"}} {
		named := false
		for _, s := range left {
			if s.Params["doc_uuid"] == want.id {
				named = s.Params["source"] == want.title && strings.Contains(s.Skipped, "labelled "+want.label+":") && s.Governance == govBlocked
			}
		}
		if !named {
			t.Errorf("a remote brain's run names %s, labelled %s, which it wasn't sent: %+v", want.title, want.label, left)
		}
	}
	if len(left) != 2 {
		t.Errorf("a remote brain's run left out %d docs, want the 2 labelled ones: %+v", len(left), left)
	}
	for _, w := range []string{word, guestWord} {
		if strings.Contains(kc, w) {
			t.Errorf("a remote brain's knowledge carried a labelled doc's words (%s): %q", w, kc)
		}
	}
	if !strings.Contains(kc, "Standup") {
		t.Fatalf("a remote brain's knowledge lost the unlabelled doc: %q", kc)
	}
}
