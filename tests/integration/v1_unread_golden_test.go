//go:build integration
// +build integration

package integration_test

// What GET /v1/unread answers, held to a golden body (testdata/v1-unread.golden.json),
// against a real Postgres, Dgraph and Redis, through the router and an API
// token as a desktop bar asks.
//
// The summary used to read the whole sidebar (mentions, notification levels,
// call dots and every read mark several times) to answer four numbers and a
// top list; it now reads the counts alone. The body must not move: the golden
// was written from the code before that change, ids normalised, and the
// body's counts are the sidebar's own on the same data.
//
// Write the golden again (only when the body is meant to change):
//   V1_UNREAD_GOLDEN_WRITE=1 go test -tags=integration ./tests/integration/ -run TestV1UnreadBodyIsUnchanged
//
// Run: go test -tags=integration ./tests/integration/ -run TestV1UnreadBodyIsUnchanged -v

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	apiTokenBusiness "github.com/akashc777/OneCamp/business/ApiToken"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
)

const v1UnreadGolden = "testdata/v1-unread.golden.json"

func TestV1UnreadBodyIsUnchanged(t *testing.T) {
	t.Setenv("JWT_SECRET", "v1-unread-golden-integration-secret")
	t.Setenv("ALLOWED_USERS", "")
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[],"timed_out":false,"hits":{"total":{"value":0,"relation":"eq"},"hits":[]},"responses":[]}`)
	}))
	t.Cleanup(search.Close)
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)

	me, maya, noor := uuid.New(), uuid.New(), uuid.New()
	for id, name := range map[uuid.UUID]string{me: "me", maya: "maya", noor: "noor"} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return base.Add(time.Duration(h) * time.Hour) }
	when := func(h int) string { return at(h).Format(time.RFC3339Nano) }
	const live = "0001-01-01T00:00:00Z"

	// Channels: #launch 3 unread (my own and a deleted one aside), #general 1,
	// #quiet read. Each place's count differs, so the top list's order is the
	// counts' alone.
	launch, general, quiet := uuid.New(), uuid.New(), uuid.New()
	for ch, name := range map[uuid.UUID]string{launch: "launch", general: "general", quiet: "quiet"} {
		if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, $2, false)`, ch, name); err != nil {
			t.Fatal(err)
		}
		if _, err := env.PG.Exec(`INSERT INTO last_seen_channel (user_id, channel_id, user_last_seen) VALUES ($1, $2, $3)`, me, ch, at(0)); err != nil {
			t.Fatal(err)
		}
	}
	mentioned := uuid.New()
	posts := []struct {
		id      uuid.UUID
		ch, by  uuid.UUID
		h       int
		deleted bool
	}{
		{uuid.New(), launch, maya, 1, false}, {mentioned, launch, maya, 2, false}, {uuid.New(), launch, noor, 3, false},
		{uuid.New(), launch, me, 4, false}, {uuid.New(), launch, maya, 5, true},
		{uuid.New(), general, noor, 1, false},
		{uuid.New(), quiet, maya, -1, false},
	}
	for _, p := range posts {
		var deletedAt any
		if p.deleted {
			deletedAt = at(p.h + 1)
		}
		if _, err := env.PG.Exec(`INSERT INTO posts (id, post_channel, created_by, created_at, updated_at, deleted_at) VALUES ($1, $2, $3, $4, $4, $5)`,
			p.id, p.ch, p.by, at(p.h), deletedAt); err != nil {
			t.Fatal(err)
		}
	}

	// Conversations: the DM with Maya 2 unread, the group 4, and the DM with
	// Noor 5 that I hid after its newest message, so it is in no list.
	dm := helpers.GetGroupingId(me.String(), maya.String())
	hiddenDM := helpers.GetGroupingId(me.String(), noor.String())
	group := strings.ReplaceAll(uuid.NewString(), "-", "")
	chats := map[string][]struct {
		by uuid.UUID
		h  int
	}{
		dm:       {{maya, 1}, {maya, 2}, {me, 3}},
		group:    {{maya, 1}, {noor, 2}, {maya, 3}, {noor, 4}},
		hiddenDM: {{noor, 1}, {noor, 2}, {noor, 3}, {noor, 4}, {noor, 5}},
	}
	for grp, list := range chats {
		if _, err := env.PG.Exec(`INSERT INTO last_seen_chat (user_id, grp_id, user_last_seen) VALUES ($1, $2, $3)`, me, grp, at(0)); err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			if _, err := env.PG.Exec(`INSERT INTO chats (id, created_by, grp_id, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`, uuid.New(), c.by, grp, at(c.h)); err != nil {
				t.Fatal(err)
			}
		}
	}
	conv := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO conversations (id, kind, ref) VALUES ($1, 'dm', $2)`, conv, hiddenDM); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PG.Exec(`INSERT INTO conversation_members (conversation_id, user_id, hidden_at) VALUES ($1, $2, $3)`, conv, me, at(6)); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PG.Exec(`INSERT INTO last_seen_activity (user_id, user_last_seen) VALUES ($1, $2)`, me, at(0)); err != nil {
		t.Fatal(err)
	}

	one := func(key string) map[string]any { return map[string]any{"uid": "_:" + key} }
	channel := func(key string, id uuid.UUID) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Channel", "ch_uuid": id.String(), "ch_name": key, "ch_private": false,
			"ch_deleted_at": live, "ch_members": []map[string]any{one("me"), one("maya"), one("noor")}}
	}
	conversation := func(key, grp string, newest int, people ...string) map[string]any {
		var ps []map[string]any
		for _, p := range people {
			ps = append(ps, one(p))
		}
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Dm", "dm_grouping_id": grp, "dm_participants": ps,
			"dm_chats": []map[string]any{{"uid": "_:" + key + "-newest", "dgraph.type": "Chat", "chat_uuid": uuid.NewString(), "chat_body_text": "hi",
				"chat_created_at": when(newest), "chat_deleted_at": live, "chat_dm": one(key)}}}
	}
	dg.Mutate(t, []map[string]any{
		{"uid": "_:me", "dgraph.type": "User", "user_uuid": me.String(), "user_name": "me",
			"user_channels": []map[string]any{one("launch"), one("general"), one("quiet")},
			"user_dms":      []map[string]any{one("dm"), one("group"), one("hidden")}},
		{"uid": "_:maya", "dgraph.type": "User", "user_uuid": maya.String(), "user_name": "maya", "user_full_name": "Maya Rao"},
		{"uid": "_:noor", "dgraph.type": "User", "user_uuid": noor.String(), "user_name": "noor", "user_full_name": "Noor Ali"},
		channel("launch", launch), channel("general", general), channel("quiet", quiet),
		conversation("dm", dm, 3, "me", "maya"),
		conversation("group", group, 4, "me", "maya", "noor"),
		conversation("hidden", hiddenDM, 5, "me", "noor"),
		// An inbox item: Maya's second post in #launch names me.
		{"uid": "_:p-mentioned", "dgraph.type": "Post", "post_uuid": mentioned.String(), "post_text": "<p>@me look</p>",
			"post_by": one("maya"), "post_channel": one("launch"), "post_created_at": when(2), "post_deleted_at": live,
			"post_mentions": map[string]any{"uid": "_:m-mentioned", "dgraph.type": "Mention", "mention_users": []map[string]any{one("me")},
				"mention_post": one("p-mentioned"), "mention_post_uuid": mentioned.String(), "mention_created_at": when(2)}},
	})

	token, err := apiTokenBusiness.CreateToken(ctx, "v1 unread golden", apiTokenBusiness.AllScopes, 30, me, nil, false)
	if err != nil {
		t.Fatalf("my API token: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/unread", nil)
	req.Header.Set("Authorization", "Bearer "+token.Plaintext)
	rec := httptest.NewRecorder()
	router.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/unread: %d %s", rec.Code, rec.Body.String())
	}

	// Ids are new each run: each becomes its name. A group's name lists its
	// other people in the graph's order, which is the uids'; sorted here.
	body := rec.Body.String()
	for id, name := range map[string]string{me.String(): "<me>", maya.String(): "<maya>", noor.String(): "<noor>",
		launch.String(): "<launch>", general.String(): "<general>", quiet.String(): "<quiet>", group: "<group>"} {
		body = strings.ReplaceAll(body, id, name)
	}
	var answer struct {
		Data struct {
			Total    uint64           `json:"total"`
			Channels uint64           `json:"channels"`
			DMs      uint64           `json:"dms"`
			Activity uint64           `json:"activity"`
			Top      []map[string]any `json:"top"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("the body %s: %v", body, err)
	}
	var whole map[string]any
	if err := json.Unmarshal([]byte(body), &whole); err != nil {
		t.Fatal(err)
	}
	if data, ok := whole["data"].(map[string]any); ok {
		if top, ok := data["top"].([]any); ok {
			for _, p := range top {
				if place, ok := p.(map[string]any); ok && place["kind"] == "group" {
					if name, ok := place["name"].(string); ok {
						names := strings.Split(name, ", ")
						sort.Strings(names)
						place["name"] = strings.Join(names, ", ")
					}
				}
			}
		}
	}
	got, err := json.MarshalIndent(whole, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')

	if os.Getenv("V1_UNREAD_GOLDEN_WRITE") == "1" {
		if err := os.WriteFile(v1UnreadGolden, got, 0o644); err != nil {
			t.Fatalf("writing the golden: %v", err)
		}
		t.Logf("wrote %s:\n%s", v1UnreadGolden, got)
	}
	want, err := os.ReadFile(v1UnreadGolden)
	if err != nil {
		t.Fatalf("the golden %s (V1_UNREAD_GOLDEN_WRITE=1 writes it): %v", v1UnreadGolden, err)
	}
	if string(got) != string(want) {
		t.Errorf("GET /v1/unread moved:\n got %s\nwant %s", got, want)
	}

	// The body's counts are the sidebar's own on the same data.
	u, err := userBusiness.GetDgraphUserInfoByUUIDForSidebarNav(ctx, me)
	if err != nil || u == nil {
		t.Fatalf("the sidebar: %v", err)
	}
	var channels, dms uint64
	for _, c := range u.Channels {
		if c != nil {
			channels += c.UnreadPostCount
		}
	}
	for _, d := range u.DMs {
		if d != nil {
			dms += d.UnreadMessageCount
		}
	}
	s := answer.Data
	if s.Channels != channels || s.DMs != dms || s.Activity != u.TotalUnreadActivityCount || s.Total != s.Channels+s.DMs+s.Activity {
		t.Errorf("body counts channels %d dms %d activity %d total %d; the sidebar's %d %d %d", s.Channels, s.DMs, s.Activity, s.Total, channels, dms, u.TotalUnreadActivityCount)
	}
	if s.Channels != 4 || s.DMs != 6 {
		t.Errorf("channels %d dms %d, want 4 (#launch 3, #general 1) and 6 (the DM 2, the group 4; the hidden DM none)", s.Channels, s.DMs)
	}
	for _, p := range s.Top {
		if path, _ := p["path"].(string); strings.Contains(path, "<quiet>") || (p["kind"] == "dm" && strings.Contains(path, "<noor>")) {
			t.Errorf("the read #quiet or the hidden DM with Noor is in the top list: %v", p)
		}
	}
}
