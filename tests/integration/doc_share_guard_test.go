//go:build integration
// +build integration

package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	docAdapter "github.com/akashc777/OneCamp/adapter/Doc"
	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	docController "github.com/akashc777/OneCamp/controllers/Doc"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// Doc share guard: through every way a doc is shared and every level, each
// case is refused in the same words as someone unknown, and the doc's sharing
// stays as it was; a member is still shared with, and anyone can be taken off.
func TestDocShareGuard(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the pool at the test database: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[],"updated":0,"failures":[],"result":"updated","_id":"x"}`)
	}))
	t.Cleanup(search.Close)
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	prev := opensearchInit.OpenSearchClient
	opensearchInit.OpenSearchClient = client
	t.Cleanup(func() { opensearchInit.OpenSearchClient = prev })

	// a is deactivated, b an external guest, c a bot (every real bot is
	// external), c2 a bot that is not external, so the bot rule is held alone.
	ids := map[string]uuid.UUID{}
	var nodes []map[string]any
	gone := time.Now().UTC()
	for _, p := range []struct {
		name               string
		gone, outside, bot bool
	}{{"owner", false, false, false}, {"member", false, false, false},
		{"a", true, false, false}, {"b", false, true, false}, {"c", false, true, true}, {"c2", false, false, true}} {
		id := uuid.New()
		ids[p.name] = id
		var deletedAt *time.Time
		if p.gone {
			deletedAt = &gone
		}
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, is_external, is_bot, deleted_at, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, NOW(), NOW())`, id, id.String()+"@example.test", "docguard-"+id.String(), p.name, p.outside, p.bot, deletedAt); err != nil {
			t.Fatalf("seed %s: %v", p.name, err)
		}
		node := map[string]any{"uid": "_:" + p.name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": p.name}
		if p.gone {
			node["user_deleted_at"] = gone.Format(time.RFC3339)
		}
		if p.outside {
			node["is_external"] = true
		}
		if p.bot {
			node["is_bot"] = true
		}
		nodes = append(nodes, node)
	}
	uids := dg.Mutate(t, nodes)

	lists := []string{"doc_full_access_users", "doc_editing_users", "doc_commenting_users", "doc_reading_users"}
	newDoc := func(t *testing.T, readers ...string) (id, uid string) {
		t.Helper()
		id = uuid.NewString()
		node := map[string]any{"uid": "_:d", "dgraph.type": "Doc", "doc_uuid": id, "doc_title": "Launch notes",
			"doc_private": true, "doc_deleted_at": "0001-01-01T00:00:00Z", "doc_created_by": map[string]any{"uid": uids["owner"]}}
		var on []map[string]any
		for _, r := range readers {
			on = append(on, map[string]any{"uid": uids[r]})
		}
		if len(on) > 0 {
			node["doc_reading_users"] = on
		}
		return id, dg.Mutate(t, node)["d"]
	}
	held := func(t *testing.T, uid string) int {
		t.Helper()
		n := 0
		for _, l := range lists {
			n += countOf(t, dg, uid, l)
		}
		return n
	}

	var owner userModels.UserInfo
	owner.UserPostgresInfo.Id = ids["owner"]
	owner.UserPostgresInfo.EmailID = ids["owner"].String() + "@example.test"
	owner.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uids["owner"], Uuid: ids["owner"].String(), UserName: "owner"}
	// post is one request as the doc's owner: whether it was taken, and its answer.
	post := func(handler http.HandlerFunc, target string, body map[string]any) (bool, string) {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(raw))
		req = req.WithContext(context.WithValue(ctx, helpers.UserInfoContextKey, owner))
		rec := httptest.NewRecorder()
		handler(rec, req)
		var answer struct {
			Msg string `json:"msg"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &answer)
		return rec.Code == http.StatusOK, fmt.Sprintf("%d %s", rec.Code, answer.Msg)
	}
	// A way shares a doc with one person or a list of them in one call.
	type way = func(doc string, who ...string) (bool, string)
	// people is an adds or removes list naming each person, at lvl when one is given.
	people := func(lvl string, who []string) []map[string]any {
		out := make([]map[string]any, 0, len(who))
		for _, id := range who {
			p := map[string]any{"kind": "user", "uuid": id}
			if lvl != "" {
				p["level"] = lvl
			}
			out = append(out, p)
		}
		return out
	}
	grant := func(lvl string) way {
		return func(doc string, who ...string) (bool, string) {
			return post(docController.UpdateDocAccess, "/doc/access/update", map[string]any{"doc_uuid": doc, "adds": people(lvl, who)})
		}
	}
	invite := func(lvl string) way {
		return func(doc string, who ...string) (bool, string) {
			return post(docController.InviteToDoc, "/doc/access/invite", map[string]any{"doc_uuid": doc, "adds": people(lvl, who)})
		}
	}
	sharing := func(field string) way {
		return func(doc string, who ...string) (bool, string) {
			return post(docController.UpdateDocSharing, "/doc/updateDocPermissions", map[string]any{"doc_uuid": doc, field: who})
		}
	}
	direct := func(set func(in *docAdapter.InputUpdateDocPermissions, ids []string)) way {
		return func(doc string, who ...string) (bool, string) {
			in := docAdapter.InputUpdateDocPermissions{DocId: doc}
			set(&in, who)
			err := docBusiness.UpdateDocPermissions(ctx, in, uids["owner"])
			return err == nil, fmt.Sprint(err)
		}
	}
	ways := []struct {
		name  string
		share way
	}{
		{"access full", grant("full")}, {"access edit", grant("edit")}, {"access comment", grant("comment")}, {"access view", grant("view")},
		{"invite edit", invite("edit")}, {"invite comment", invite("comment")}, {"invite view", invite("view")},
		{"sharing add_editors", sharing("add_editors")}, {"sharing add_commenters", sharing("add_commenters")}, {"sharing add_viewers", sharing("add_viewers")},
		{"business AddEditors", direct(func(in *docAdapter.InputUpdateDocPermissions, ids []string) { in.AddEditors = ids })},
		{"business AddCommenters", direct(func(in *docAdapter.InputUpdateDocPermissions, ids []string) { in.AddCommenters = ids })},
		{"business AddViewers", direct(func(in *docAdapter.InputUpdateDocPermissions, ids []string) { in.AddViewers = ids })},
	}

	// The cases, case d (someone unknown) first: every other case is answered in its words.
	cases := []struct{ name, id string }{{"d", uuid.NewString()}, {"a", ids["a"].String()}, {"b", ids["b"].String()},
		{"c", ids["c"].String()}, {"c2", ids["c2"].String()}}
	unknown := map[string]string{}
	for _, k := range cases {
		t.Run("case "+k.name, func(t *testing.T) {
			for _, w := range ways {
				doc, uid := newDoc(t)
				taken, answer := w.share(doc, k.id)
				if taken {
					t.Errorf("case %s %s: ACCEPTED, answered %q", k.name, w.name, answer)
				}
				if n := held(t, uid); n != 0 {
					t.Errorf("case %s %s: ACCEPTED, %d written", k.name, w.name, n)
				}
				if k.name == "d" {
					unknown[w.name] = answer
				} else if answer != unknown[w.name] {
					t.Errorf("case %s %s: answered %q, want the same words as case d (%q)", k.name, w.name, answer, unknown[w.name])
				}
			}
		})
	}

	t.Run("a member is still shared with", func(t *testing.T) {
		for _, w := range ways {
			doc, uid := newDoc(t)
			if taken, answer := w.share(doc, ids["member"].String()); !taken {
				t.Errorf("%s: answered %q, want it taken", w.name, answer)
			}
			if n := held(t, uid); n != 1 {
				t.Errorf("%s: the member holds %d roles, want 1", w.name, n)
			}
		}
	})

	// A list is taken whole or not at all: one outsider beside a member, in
	// either order, is refused in case d's words, and the member isn't
	// written either.
	t.Run("a list with one outsider is refused whole", func(t *testing.T) {
		for _, w := range ways {
			for _, list := range []struct {
				name string
				ids  []string
			}{{"member, a", []string{ids["member"].String(), ids["a"].String()}}, {"a, member", []string{ids["a"].String(), ids["member"].String()}}} {
				doc, uid := newDoc(t)
				taken, answer := w.share(doc, list.ids...)
				if taken {
					t.Errorf("[%s] %s: ACCEPTED, answered %q", list.name, w.name, answer)
				} else if answer != unknown[w.name] {
					t.Errorf("[%s] %s: answered %q, want the same words as case d (%q)", list.name, w.name, answer, unknown[w.name])
				}
				if n := held(t, uid); n != 0 {
					t.Errorf("[%s] %s: ACCEPTED, %d written", list.name, w.name, n)
				}
			}
		}
	})

	// Sharing a doc with its subpages too runs the same guard: the flag never
	// lets an outsider in, and a member is still shared with.
	t.Run("with its subpages too, an outsider is still refused", func(t *testing.T) {
		subtree := func(lvl string) way {
			return func(doc string, who ...string) (bool, string) {
				return post(docController.UpdateDocAccess, "/doc/access/update", map[string]any{"doc_uuid": doc,
					"adds": people(lvl, who), "apply_to_subpages": true})
			}
		}
		for _, lvl := range []string{"full", "view"} {
			share, words := subtree(lvl), ""
			for _, k := range cases {
				doc, uid := newDoc(t)
				taken, answer := share(doc, k.id)
				if taken {
					t.Errorf("case %s subpages %s: ACCEPTED, answered %q", k.name, lvl, answer)
				} else if k.name == "d" {
					words = answer
				} else if answer != words {
					t.Errorf("case %s subpages %s: answered %q, want the same words as case d (%q)", k.name, lvl, answer, words)
				}
				if n := held(t, uid); n != 0 {
					t.Errorf("case %s subpages %s: ACCEPTED, %d written", k.name, lvl, n)
				}
			}
			doc, uid := newDoc(t)
			if taken, answer := share(doc, ids["member"].String()); !taken {
				t.Errorf("member subpages %s: answered %q, want it taken", lvl, answer)
			}
			if n := held(t, uid); n != 1 {
				t.Errorf("member subpages %s: the member holds %d roles, want 1", lvl, n)
			}
		}
	})

	// A page moved under another takes its sharing whole (AdoptChange): it
	// names no one new, so a grant made before someone left is carried, and
	// the move isn't refused for it.
	t.Run("a page that takes its parent's sharing takes it whole", func(t *testing.T) {
		parent, _ := newDoc(t, "a", "member")
		child, uid := newDoc(t)
		change, err := accessBusiness.AdoptChange(ctx, accessBusiness.Resource{Kind: accessBusiness.KindDoc, UUID: child},
			accessBusiness.Resource{Kind: accessBusiness.KindDoc, UUID: parent})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := accessBusiness.Apply(ctx, accessBusiness.SubjectOf(&owner), change); err != nil {
			t.Fatalf("taking the parent's sharing: %v", err)
		}
		if n := countOf(t, dg, uid, "doc_reading_users"); n != 2 {
			t.Errorf("the page's viewers are %d, want the parent's 2", n)
		}
	})

	t.Run("anyone can be taken off", func(t *testing.T) {
		takeOff := []struct {
			name string
			take way
		}{
			{"access", func(doc string, who ...string) (bool, string) {
				return post(docController.UpdateDocAccess, "/doc/access/update", map[string]any{"doc_uuid": doc, "removes": people("", who)})
			}},
			{"sharing", sharing("remove_viewers")},
			{"business", direct(func(in *docAdapter.InputUpdateDocPermissions, ids []string) { in.RemoveViewers = ids })},
		}
		for _, who := range []string{"a", "b", "c", "c2", "member"} {
			for _, w := range takeOff {
				doc, uid := newDoc(t, who)
				if taken, answer := w.take(doc, ids[who].String()); !taken {
					t.Errorf("%s off by %s: answered %q, want it taken", who, w.name, answer)
				}
				if n := held(t, uid); n != 0 {
					t.Errorf("%s off by %s: still holds %d roles", who, w.name, n)
				}
			}
		}
	})
}
