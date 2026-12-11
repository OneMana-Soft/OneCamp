//go:build integration

package businness

// An old doc saved before the move has run (store audit D1): its mentions are
// still only in the rows Postgres kept (resource_mentions, and the
// resource_mention_syncs marker that they were kept), and it has no Mention
// node yet. Its first keeping reads that doc's old rows as what it mentioned
// before, so the save tells only whom it adds: nobody is told twice, and a
// person newly mentioned isn't missed. The move, after, finds the node and
// adds no second one, and tells nobody.

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	domain "github.com/akashc777/OneCamp/domain/Doc"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestAnOldDocsFirstSaveBeforeTheMoveTellsOnlyWhomItAdds(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	ev := withEmitted(t)
	// The old rows are read on a doc's first keeping only: one read per doc.
	reads := map[string]int{}
	oldRead := readOldMentions
	t.Cleanup(func() { readOldMentions = oldRead })
	readOldMentions = func(ctx context.Context, doc string) (domain.OldMentions, error) {
		reads[doc]++
		return oldRead(ctx, doc)
	}

	// Doc x mentioned a; doc z's mentions were kept and mention nobody. Both
	// made a month ago, before docs' mentions began to be kept, and before
	// this process started.
	ids := map[string]string{}
	var graph []map[string]any
	for _, name := range []string{"a", "b", "editor"} {
		ids[name] = uuid.NewString()
		graph = append(graph, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": ids[name]})
	}
	month := time.Now().Add(-30 * 24 * time.Hour)
	for _, name := range []string{"x", "z"} {
		ids[name] = uuid.NewString()
		graph = append(graph, map[string]any{"uid": "_:" + name, "dgraph.type": "Doc", "doc_uuid": ids[name],
			"doc_created_at": month, "doc_deleted_at": time.Unix(0, 0).UTC()})
	}
	uids := dg.Mutate(t, graph)
	if _, err := env.PG.Exec(`INSERT INTO resource_mentions (resource_kind, resource_uuid, user_uuid) VALUES ('doc', $1, $2)`, ids["x"], ids["a"]); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"x", "z"} {
		if _, err := env.PG.Exec(`INSERT INTO resource_mention_syncs (resource_kind, resource_uuid) VALUES ('doc', $1)`, ids[d]); err != nil {
			t.Fatal(err)
		}
	}

	nodes := func() map[string][]string {
		var out struct {
			M []struct {
				Doc   string `json:"mention_doc_uuid"`
				Users []struct {
					UUID string `json:"user_uuid"`
				} `json:"mention_users"`
			} `json:"m"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ m(func: has(mention_doc_uuid)) { mention_doc_uuid mention_users { user_uuid } } }`), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string][]string{}
		for _, m := range out.M {
			if _, twice := got[m.Doc]; twice {
				t.Fatalf("doc %s has two Mention nodes", m.Doc)
			}
			got[m.Doc] = []string{}
			for _, u := range m.Users {
				got[m.Doc] = append(got[m.Doc], u.UUID)
			}
			slices.Sort(got[m.Doc])
		}
		return got
	}
	if got := nodes(); len(got) != 0 {
		t.Fatalf("before any save the docs have nodes %v, want none: the move hasn't run", got)
	}
	chip := func(name string) string {
		return `<span data-type="mention" data-id="` + ids[name] + `@` + uids[name] + `">@` + name + `</span>`
	}
	told := func(doc, body string) []string {
		ev.events = nil
		mentionsSaved(ctx, Change{DocUUID: ids[doc], Body: body, Contributors: []string{ids["editor"]}, SavedAt: time.Now()})
		var out []string
		for _, e := range ev.events {
			if e.Kind == resourceEventBusiness.DocMentioned {
				out = append(out, e.Subjects...)
			}
		}
		return out
	}

	// x's first keeping, with a and b mentioned: b is told, a isn't again.
	if got := told("x", "<p>"+chip("a")+chip("b")+"</p>"); !slices.Equal(got, []string{ids["b"]}) {
		t.Errorf("an old doc's first save before the move told %v, want only b (a was mentioned before, in its old rows)", got)
	}
	// z's mentions were kept and mention nobody: its first keeping here tells a.
	if got := told("z", "<p>"+chip("a")+"</p>"); !slices.Equal(got, []string{ids["a"]}) {
		t.Errorf("an old doc kept as mentioning nobody told %v on its first save before the move, want a, whom it adds", got)
	}
	sorted := func(s ...string) []string { slices.Sort(s); return s }
	want := map[string][]string{ids["x"]: sorted(ids["a"], ids["b"]), ids["z"]: {ids["a"]}}
	if got := nodes(); !mapsEqual(got, want) {
		t.Errorf("after the saves the docs' nodes name %v, want %v", got, want)
	}

	// Then the move runs: each doc has its node, so it makes none and tells
	// nobody.
	ev.events = nil
	rep, err := moveBodyMentions(ctx)
	if err != nil || rep.Docs != 2 || rep.Made != 0 {
		t.Errorf("the move after the saves: %+v err=%v, want 2 docs read and no node made", rep, err)
	}
	if got := nodes(); !mapsEqual(got, want) {
		t.Errorf("the move after the saves changed the nodes to %v, want %v", got, want)
	}
	if len(ev.events) != 0 {
		t.Errorf("the move told %d events, want none", len(ev.events))
	}
	// And later saves (the mentions moved around, so each reaches the store)
	// tell nobody more, and read no old rows.
	if got := told("x", "<p>"+chip("b")+" and "+chip("a")+"</p>"); len(got) != 0 {
		t.Errorf("a save after the move told %v, want nobody: a and b were told already", got)
	}
	if got := told("x", "<p>"+chip("a")+" then "+chip("b")+"</p>"); len(got) != 0 {
		t.Errorf("a second save after the move told %v, want nobody: a and b were told already", got)
	}
	if reads[ids["x"]] != 1 || reads[ids["z"]] != 1 {
		t.Errorf("the old rows were read %d times for x (3 saves) and %d for z (1 save), want once each: on a first keeping only", reads[ids["x"]], reads[ids["z"]])
	}
}
