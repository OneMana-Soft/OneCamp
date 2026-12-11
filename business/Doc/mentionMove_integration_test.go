//go:build integration

package businness

// The move of docs' body mentions from Postgres into the graph
// (mentionMove.go), against a real Postgres with every migration and a real
// Dgraph: on a blank install it moves nothing and records that it ran; on one
// with rows, each doc gets one Mention node naming the people its rows did
// (nobody, for a doc whose mentions were kept and mention nobody), a second
// run changes nothing, and a moved doc's next save tells only whom it adds.

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	configModel "github.com/akashc777/OneCamp/models/postgres/Config"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestTheMentionMoveCopiesEachDocsPeopleOnce(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	ev := withEmitted(t)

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

	// A blank install: nothing to move, and the move is recorded as run.
	rep, ran, err := MentionMove.Run(ctx)
	if err != nil || !ran || rep.Docs != 0 || rep.Made != 0 {
		t.Fatalf("the move on a blank install: %+v ran=%v err=%v, want nothing moved", rep, ran, err)
	}
	if got := nodes(); len(got) != 0 {
		t.Fatalf("the move on a blank install made %v", got)
	}
	if done, err := configModel.IsDone(MentionMove.Key); err != nil || !done {
		t.Fatalf("the move ran to the end but isn't recorded as done (err %v)", err)
	}

	// An install upgraded with rows: doc x mentions a and b, doc y's mentions
	// were kept and mention nobody. Both made a month ago, before docs'
	// mentions began to be kept.
	ids := map[string]string{}
	var graph []map[string]any
	for _, name := range []string{"a", "b", "c", "editor"} {
		ids[name] = uuid.NewString()
		graph = append(graph, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": ids[name]})
	}
	month := time.Now().Add(-30 * 24 * time.Hour)
	for _, name := range []string{"x", "y"} {
		ids[name] = uuid.NewString()
		graph = append(graph, map[string]any{"uid": "_:" + name, "dgraph.type": "Doc", "doc_uuid": ids[name],
			"doc_created_at": month, "doc_deleted_at": time.Unix(0, 0).UTC()})
	}
	uids := dg.Mutate(t, graph)
	for _, row := range [][2]string{{"x", "a"}, {"x", "b"}} {
		if _, err := env.PG.Exec(`INSERT INTO resource_mentions (resource_kind, resource_uuid, user_uuid) VALUES ('doc', $1, $2)`, ids[row[0]], ids[row[1]]); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"x", "y"} {
		if _, err := env.PG.Exec(`INSERT INTO resource_mention_syncs (resource_kind, resource_uuid) VALUES ('doc', $1)`, ids[d]); err != nil {
			t.Fatal(err)
		}
	}
	sorted := func(s ...string) []string { slices.Sort(s); return s }
	want := map[string][]string{ids["x"]: sorted(ids["a"], ids["b"]), ids["y"]: {}}

	rep, err = moveBodyMentions(ctx)
	if err != nil || rep.Docs != 2 || rep.Made != 2 {
		t.Errorf("the move with rows: %+v err=%v, want 2 docs read and 2 nodes made", rep, err)
	}
	if got := nodes(); !mapsEqual(got, want) {
		t.Errorf("after the move the docs' nodes name %v, want the rows' people %v", got, want)
	}
	rep, err = moveBodyMentions(ctx)
	if err != nil || rep.Docs != 2 || rep.Made != 0 {
		t.Errorf("a second run: %+v err=%v, want 2 docs read and nothing made", rep, err)
	}
	if got := nodes(); !mapsEqual(got, want) {
		t.Errorf("a second run changed the nodes to %v, want %v", got, want)
	}

	// A moved doc is not a first keeping: its next save tells whom it adds,
	// even for y, which mentioned nobody, and the move left the rows as they
	// were.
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
	if got := told("y", "<p>"+chip("c")+"</p>"); !slices.Equal(got, []string{ids["c"]}) {
		t.Fatalf("a moved doc that mentioned nobody told %v on its next save, want only c: a moved doc is not a first keeping", got)
	}
	if got := told("x", "<p>"+chip("a")+chip("b")+chip("c")+"</p>"); !slices.Equal(got, []string{ids["c"]}) {
		t.Fatalf("a moved doc's next save told %v, want only c, whom it adds", got)
	}
	var rows int
	if err := env.PG.QueryRow(`SELECT (SELECT COUNT(*) FROM resource_mentions) + (SELECT COUNT(*) FROM resource_mention_syncs)`).Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("the move and the saves left %d rows (err %v), want the 4 seeded, untouched until a later migration drops them", rows, err)
	}
}

func mapsEqual(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok || !slices.Equal(v, w) {
			return false
		}
	}
	return true
}
