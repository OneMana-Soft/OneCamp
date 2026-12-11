//go:build integration
// +build integration

package integration_test

// Quiet channels archive themselves (slack-02 B2), against real Postgres,
// Redis and Dgraph. A workspace admin sets the days (off until then); the
// daily pass archives, softly, each live channel nobody has written in since
// (a system line is no message; a thread reply is one), leaving #general and
// the channels new members join, the channels an admin kept, the ones in use
// and the ones made or restored since; each archived channel is told why in
// a line naming nobody; a second pass archives nothing; and only a
// workspace admin sets the rule or keeps a channel, one they can read, while
// a kept private channel they aren't in is counted, never named.
//
// Run: go test -tags=integration ./tests/integration/ -run TestQuietChannelsArchiveThemselves -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"

	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	_ "github.com/akashc777/OneCamp/business/Conversation"
	settingsBusiness "github.com/akashc777/OneCamp/business/Settings"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	channelController "github.com/akashc777/OneCamp/controllers/Channel"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestQuietChannelsArchiveThemselves(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	settingsBusiness.ForgetSettingsForTest()
	t.Cleanup(settingsBusiness.ForgetSettingsForTest)
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[],"updated":0,"failures":[]}`)
	}))
	defer search.Close()
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client
	// The line is written as the workspace's automation bot, a person node
	// like any other (seeded at boot).
	userBusiness.ForgetAutomationBotForTest()
	bot, err := userBusiness.EnsureAutomationBot(ctx)
	if err != nil || bot == nil {
		t.Fatalf("the automation bot: %v", err)
	}

	// Boss is a workspace admin; Mod moderates every channel but isn't one.
	people := map[string]uuid.UUID{}
	var nodes []map[string]any
	for _, name := range []string{"mod", "boss"} {
		id := uuid.New()
		people[name] = id
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2 || '@acme.test', $2, $2, NOW(), NOW())`, id, name); err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": name})
	}
	if _, err := env.PG.Exec(`INSERT INTO admin_users (email_id) VALUES ('boss@acme.test')`); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	ago := func(days int) string {
		return now.Add(-time.Duration(days) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	zero := "0001-01-01T00:00:00Z"
	// Each channel: made 200 days ago unless said, its last post's age and
	// kind ("" none), the age of a thread reply under that post (0 none),
	// who is in it, and whether it starts kept.
	type spec struct {
		name, kind      string
		made, lastPost  int
		reply           int
		private, exempt bool
		withBoss        bool
	}
	specs := []spec{
		{name: "quiet", made: 200, lastPost: 120, withBoss: true},
		{name: "busy", made: 200, lastPost: 1, withBoss: true},
		{name: "kept", made: 200, lastPost: 120, withBoss: true},
		{name: "general", made: 200, lastPost: 150, withBoss: true},
		{name: "fresh", made: 10, withBoss: true},
		{name: "lines-only", made: 200, lastPost: 1, kind: "system", withBoss: true},
		{name: "secret", made: 200, lastPost: 120, private: true},
		// Its post is old, but someone answered it in its thread yesterday.
		{name: "threaded", made: 200, lastPost: 120, reply: 1, withBoss: true},
		// Quiet, but new members join it (a default channel).
		{name: "lobby", made: 200, lastPost: 120, withBoss: true},
		{name: "secret-kept", made: 200, lastPost: 120, private: true, exempt: true},
	}
	ids := map[string]uuid.UUID{}
	for _, s := range specs {
		id := uuid.New()
		ids[s.name] = id
		if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, $2, $3)`, id, s.name, s.private); err != nil {
			t.Fatal(err)
		}
		members := []map[string]any{{"uid": "_:mod"}}
		if s.withBoss {
			members = append(members, map[string]any{"uid": "_:boss"})
		}
		ch := map[string]any{"uid": "_:" + s.name, "dgraph.type": "Channel", "ch_uuid": id.String(), "ch_name": s.name,
			"ch_private": s.private, "ch_deleted_at": zero, "ch_created_at": ago(s.made), "ch_updated_at": ago(s.made),
			"ch_members": members, "ch_moderators": []map[string]any{{"uid": "_:mod"}}}
		if s.exempt {
			ch["ch_idle_exempt"] = true
		}
		if s.lastPost > 0 {
			post := map[string]any{"dgraph.type": "Post", "post_uuid": uuid.NewString(), "post_text": "<p>hello</p>",
				"post_deleted_at": zero, "post_created_at": ago(s.lastPost),
				"post_by": map[string]any{"uid": "_:mod"}, "post_channel": map[string]any{"uid": "_:" + s.name}}
			if s.kind != "" {
				post["post_kind"] = s.kind
			}
			if s.reply > 0 {
				post["uid"] = "_:post-" + s.name
				post["post_comments"] = []map[string]any{{"dgraph.type": "Comment", "comment_uuid": uuid.NewString(), "comment_text": "<p>re</p>",
					"comment_by": map[string]any{"uid": "_:mod"}, "comment_created_at": ago(s.reply), "comment_updated_at": ago(s.reply), "comment_deleted_at": zero,
					"comment_post": map[string]any{"uid": "_:post-" + s.name}}}
			}
			ch["ch_posts"] = []map[string]any{post}
		}
		nodes = append(nodes, ch)
	}
	dg.Mutate(t, nodes)
	if err := settingsBusiness.PinGeneralChannel(ids["general"].String()); err != nil {
		t.Fatal(err)
	}
	if err := settingsBusiness.SetDefaultChannelIDs([]string{ids["lobby"].String()}); err != nil {
		t.Fatal(err)
	}

	as := func(name string) context.Context {
		t.Helper()
		pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, people[name])
		if err != nil || pg == nil {
			t.Fatalf("load %s: %v", name, err)
		}
		gr, err := userDomain.GetDgraphUserInfoByUUID(ctx, people[name].String())
		if err != nil || gr == nil {
			t.Fatalf("load %s's node: %v", name, err)
		}
		return context.WithValue(ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *gr})
	}
	call := func(name string, h http.HandlerFunc, body any, params ...string) (int, string) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(as(name))
		rctx := chi.NewRouteContext()
		for i := 0; i+1 < len(params); i += 2 {
			rctx.URLParams.Add(params[i], params[i+1])
		}
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code, rec.Body.String()
	}
	setDays := func(name string, days int) (int, string) {
		return call(name, channelController.SetIdleChannelRule, map[string]int{"days": days})
	}
	keep := func(name, channel string, exempt bool) (int, string) {
		return call(name, channelController.SetChannelIdleExempt, map[string]bool{"exempt": exempt}, "channelId", ids[channel].String())
	}
	preview := func(name, days string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		channelController.GetIdleChannelRule(rec, httptest.NewRequest(http.MethodGet, "/?preview_days="+days, nil).WithContext(as(name)))
		return rec.Code, rec.Body.String()
	}
	// archived is the channels archived in both stores, by name, sorted.
	archived := func() []string {
		t.Helper()
		var out []string
		for _, s := range specs {
			var pg bool
			if err := env.PG.QueryRow(`SELECT deleted_at IS NOT NULL FROM channels WHERE id = $1`, ids[s.name]).Scan(&pg); err != nil {
				t.Fatal(err)
			}
			var graph struct {
				Q []struct {
					DeletedAt time.Time `json:"ch_deleted_at"`
				} `json:"q"`
			}
			if err := json.Unmarshal(dg.Query(t, `{ q(func: eq(ch_uuid, "`+ids[s.name].String()+`")) { ch_deleted_at } }`), &graph); err != nil || len(graph.Q) != 1 {
				t.Fatalf("reading %s: %v", s.name, err)
			}
			inGraph := graph.Q[0].DeletedAt.After(time.Unix(0, 0))
			if pg != inGraph {
				t.Errorf("%s: archived in postgres %v, in the graph %v", s.name, pg, inGraph)
			}
			if inGraph {
				out = append(out, s.name)
			}
		}
		sort.Strings(out)
		return out
	}
	pass := func() []string {
		t.Helper()
		done, err := channelBusiness.ArchiveIdleChannels(ctx, time.Now())
		if err != nil {
			t.Fatalf("the pass: %v", err)
		}
		names := map[string]string{}
		for n, id := range ids {
			names[id.String()] = n
		}
		var out []string
		for _, id := range done {
			out = append(out, names[id])
		}
		sort.Strings(out)
		return out
	}

	t.Run("off until an admin sets it: the pass archives nothing", func(t *testing.T) {
		if got := pass(); len(got) != 0 {
			t.Errorf("archived with the rule off: %v", got)
		}
	})

	t.Run("only a workspace admin sets the rule, within its range", func(t *testing.T) {
		if code, body := setDays("mod", 90); code != http.StatusForbidden {
			t.Errorf("a moderator setting it: %d %s, want 403", code, body)
		}
		if code, body := setDays("boss", 10); code != http.StatusBadRequest {
			t.Errorf("ten days: %d %s, want 400", code, body)
		}
		if got := settingsBusiness.ChannelIdleArchiveDays(); got != 0 {
			t.Fatalf("a refused rule was saved: %d", got)
		}
		if code, body := setDays("boss", 90); code != http.StatusOK || !strings.Contains(body, `"days":90`) {
			t.Fatalf("the admin's rule: %d %s", code, body)
		}
	})

	t.Run("only a workspace admin keeps a channel, and only one they can read", func(t *testing.T) {
		if code, body := keep("mod", "kept", true); code != http.StatusForbidden {
			t.Errorf("a moderator keeping it: %d %s, want 403", code, body)
		}
		if code, body := keep("boss", "secret", true); code != http.StatusNotFound || strings.Contains(body, "secret") {
			t.Errorf("keeping a private channel the admin isn't in: %d %s, want 404 naming nothing", code, body)
		}
		if code, body := keep("boss", "kept", true); code != http.StatusOK {
			t.Fatalf("the admin keeping it: %d %s", code, body)
		}
	})

	t.Run("the admin's list names the kept channels they can read and counts the rest", func(t *testing.T) {
		rec := httptest.NewRecorder()
		channelController.GetIdleChannelRule(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(as("boss")))
		var got struct {
			Data channelBusiness.IdleRule `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("the rule: %d %s", rec.Code, rec.Body.String())
		}
		if len(got.Data.Exempt) != 1 || got.Data.Exempt[0].Name != "kept" || got.Data.Hidden != 1 || got.Data.Days != 90 {
			t.Errorf("the rule as the admin sees it: %+v", got.Data)
		}
		if strings.Contains(rec.Body.String(), "secret-kept") {
			t.Errorf("a private channel's name told to someone outside it: %s", rec.Body.String())
		}
	})

	t.Run("a preview counts what the next pass would archive at the days asked, naming no private channel", func(t *testing.T) {
		if code, body := preview("mod", "90"); code != http.StatusForbidden {
			t.Errorf("a moderator previewing: %d %s, want 403", code, body)
		}
		for _, days := range []string{"10", "abc", ""} {
			if code, body := preview("boss", days); code != http.StatusBadRequest {
				t.Errorf("previewing %q days: %d %s, want 400", days, code, body)
			}
		}
		read := func(days string) channelBusiness.IdlePreview {
			t.Helper()
			code, body := preview("boss", days)
			var got struct {
				Data channelBusiness.IdlePreview `json:"data"`
			}
			if err := json.Unmarshal([]byte(body), &got); err != nil || code != http.StatusOK {
				t.Fatalf("the preview at %s days: %d %s", days, code, body)
			}
			if strings.Contains(body, "secret") {
				t.Errorf("a private channel named in the preview: %s", body)
			}
			return got.Data
		}
		// The pass below archives these three: the preview is its read.
		if got := read("90"); got.Days != 90 || got.Count != 3 || got.More || strings.Join(got.Named, ",") != "lines-only,quiet" {
			t.Errorf("at 90 days: %+v, want 3 counted (lines-only, quiet and a private one), lines-only and quiet named", got)
		}
		if got := read("150"); got.Count != 1 || strings.Join(got.Named, ",") != "lines-only" {
			t.Errorf("at 150 days: %+v, want lines-only alone", got)
		}
		if got := archived(); len(got) != 0 {
			t.Errorf("a preview archived %v", got)
		}
	})

	t.Run("the pass archives the quiet channels nobody kept, and tells each why", func(t *testing.T) {
		want := []string{"lines-only", "quiet", "secret"}
		if got := pass(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("archived by the pass: %v, want %v", got, want)
		}
		if got := archived(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("archived in the stores: %v, want %v", got, want)
		}
		integration.Settle(t)
		var out struct {
			Q []struct {
				Posts []struct {
					Text   string `json:"post_text"`
					System string `json:"post_system"`
					By     struct {
						UUID string `json:"user_uuid"`
					} `json:"post_by"`
				} `json:"ch_posts"`
			} `json:"q"`
		}
		q := `{ q(func: eq(ch_uuid, "` + ids["quiet"].String() + `")) { ch_posts @filter(eq(post_kind, "system")) { post_text post_system post_by { user_uuid } } } }`
		if err := json.Unmarshal(dg.Query(t, q), &out); err != nil || len(out.Q) != 1 || len(out.Q[0].Posts) != 1 {
			t.Fatalf("the quiet channel's lines: %v %+v", err, out)
		}
		line := out.Q[0].Posts[0]
		if !strings.Contains(line.Text, "Archived automatically: no messages for 90 days") || !strings.Contains(line.System, `"channel.archived"`) || line.By.UUID != bot.UUID {
			t.Errorf("the line: %+v", line)
		}
	})

	t.Run("a second pass archives nothing", func(t *testing.T) {
		if got := pass(); len(got) != 0 {
			t.Errorf("archived again: %v", got)
		}
	})

	t.Run("an archived channel is restored before it is kept", func(t *testing.T) {
		if code, body := keep("boss", "quiet", true); code != http.StatusConflict || !strings.Contains(body, "Restore it first") {
			t.Errorf("keeping an archived channel: %d %s, want 409", code, body)
		}
		q := `{ q(func: eq(ch_uuid, "` + ids["quiet"].String() + `")) { ch_idle_exempt } }`
		if got := string(dg.Query(t, q)); strings.Contains(got, "true") {
			t.Errorf("a refused keep was written: %s", got)
		}
	})

	t.Run("a restored channel starts its clock again", func(t *testing.T) {
		if code, body := call("mod", channelController.RestoreChannel, map[string]string{"channel_uuid": ids["quiet"].String()}); code != http.StatusOK {
			t.Fatalf("restoring it: %d %s", code, body)
		}
		if got := pass(); len(got) != 0 {
			t.Errorf("archived the day it came back: %v", got)
		}
	})
}
