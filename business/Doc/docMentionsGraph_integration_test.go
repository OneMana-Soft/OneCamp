//go:build integration

package businness

// Who a doc's body @mentions is kept in the graph, on the doc's one Mention
// node (mention_doc), the store every other mention is in (store audit D1):
// against a real Postgres and a real Dgraph, a save keeps the node, tells only
// the people it newly mentions, and writes nothing to resource_mentions.

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	activityDomain "github.com/akashc777/OneCamp/domain/Activity"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestADocBodysMentionsAreKeptOnItsMentionNode(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	ev := withEmitted(t)

	doc := uuid.NewString()
	ids := map[string]string{}
	people := []map[string]any{}
	for _, name := range []string{"a", "b", "c", "editor"} {
		ids[name] = uuid.NewString()
		people = append(people, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": ids[name], "user_name": name})
	}
	made := time.Now().Add(time.Minute)
	uids := dg.Mutate(t, append(people, map[string]any{
		"uid": "_:doc", "dgraph.type": "Doc", "doc_uuid": doc, "doc_created_at": made,
		"doc_deleted_at": time.Unix(0, 0).UTC(),
	}))

	chip := func(name string) string {
		return `<span data-type="mention" data-id="` + ids[name] + `@` + uids[name] + `">@` + name + `</span>`
	}
	save := func(body string) {
		mentionsSaved(ctx, Change{DocUUID: doc, Body: body, Contributors: []string{ids["editor"]}, SavedAt: time.Now()})
	}
	told := func() []string {
		var out []string
		for _, e := range ev.events {
			if e.Kind == resourceEventBusiness.DocMentioned && e.ResourceUUID == doc {
				out = append(out, e.Subjects...)
			}
		}
		ev.events = nil
		return out
	}
	named := func() []string {
		var out struct {
			M []struct {
				Doc *struct {
					Uuid string `json:"doc_uuid"`
				} `json:"mention_doc"`
				Users []struct {
					UUID string `json:"user_uuid"`
				} `json:"mention_users"`
			} `json:"m"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ m(func: eq(mention_doc_uuid, "`+doc+`")) { mention_doc { doc_uuid } mention_users { user_uuid } } }`), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.M) != 1 {
			t.Fatalf("the doc has %d Mention nodes, want its one", len(out.M))
		}
		if out.M[0].Doc == nil || out.M[0].Doc.Uuid != doc {
			t.Fatalf("the doc's Mention node isn't tied to the doc by mention_doc: %+v", out.M[0].Doc)
		}
		var got []string
		for _, u := range out.M[0].Users {
			got = append(got, u.UUID)
		}
		slices.Sort(got)
		return got
	}
	sorted := func(s ...string) []string { slices.Sort(s); return s }
	rows := func() int {
		var n int
		if err := env.PG.QueryRow(`SELECT COUNT(*) FROM resource_mentions WHERE resource_uuid = $1`, doc).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The Inbox's mentions of a person from the graph that are about this doc:
	// the mentions tab and the unified feed. A doc-body mention reaches the
	// Inbox as its notice (the DocMentioned event), never a second time here.
	inGraphInbox := func(name string) int {
		n := 0
		page, _, err := activityDomain.GetLatestMentionByUserId(ctx, uids[name], 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		feed, _, _, err := activityDomain.GetUnifiedActivity(ctx, uids[name], time.Now().Add(time.Hour), 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range append(page, feed...) {
			if m != nil && (m.DocUuid == doc || (m.Doc != nil && m.Doc.Uuid == doc)) {
				n++
			}
		}
		return n
	}

	save("<p>" + chip("a") + " and " + chip("b") + "</p>")
	tellA := told()
	if got, want := named(), sorted(ids["a"], ids["b"]); !slices.Equal(got, want) {
		t.Fatalf("the doc's Mention node names %v, want A and B %v", got, want)
	}
	if n := slices.Index(tellA, ids["a"]); n < 0 || slices.Contains(tellA[n+1:], ids["a"]) {
		t.Fatalf("the first save told %v: A must be told exactly once", tellA)
	}
	if n := inGraphInbox("a"); n != 0 {
		t.Fatalf("A's Inbox lists the doc-body mention %d more times from the graph: it must be listed exactly once, as its notice", n)
	}
	if n := rows(); n != 0 {
		t.Fatalf("the save wrote %d resource_mentions rows: the graph is the one mention store", n)
	}

	save("<p>" + chip("a") + " and " + chip("c") + "</p>")
	if got, want := named(), sorted(ids["a"], ids["c"]); !slices.Equal(got, want) {
		t.Fatalf("after B was dropped and C added, the node names %v, want A and C %v", got, want)
	}
	if got := told(); !slices.Equal(got, []string{ids["c"]}) {
		t.Fatalf("the second save told %v, want only C", got)
	}
	if n := rows(); n != 0 {
		t.Fatalf("the second save wrote %d resource_mentions rows", n)
	}
}
