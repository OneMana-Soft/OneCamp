//go:build integration

package business

// Slack's channel commands, typed in the composer: /join /leave /invite /topic
// /rename /archive /mute. Each one does what its button does, through the
// same business path, so it is allowed to exactly the people the button is:
// a person without the button's permission gets the refusal and nothing
// changes, and a command missing what it needs says how it's used.
// Run: go test -tags=integration ./business/Command/ -run TestChannelCommandsDoWhatTheirButtonsDo -v

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/dgraph-io/dgo/v230"
	"github.com/dgraph-io/dgo/v230/protos/api"
	"github.com/google/uuid"
	"github.com/opensearch-project/opensearch-go/v4"
	"github.com/opensearch-project/opensearch-go/v4/opensearchapi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestChannelCommandsDoWhatTheirButtonsDo(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	search := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"took":1,"errors":false,"items":[]}`)
	}))
	defer search.Close()
	client, err := opensearchapi.NewClient(opensearchapi.Config{Client: opensearch.Config{Addresses: []string{search.URL}}})
	if err != nil {
		t.Fatal(err)
	}
	opensearchInit.OpenSearchClient = client

	// ada manages every channel; sam is in them but manages none; bob is in
	// none; cy is the person invited; dee is deactivated before anyone
	// invites them; gus is a guest from outside the workspace.
	people := map[string]uuid.UUID{"ada": uuid.New(), "sam": uuid.New(), "bob": uuid.New(), "cy": uuid.New(), "dee": uuid.New(), "gus": uuid.New()}
	for name, id := range people {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, id.String()+"@example.test", name, strings.ToUpper(name[:1])+name[1:]); err != nil {
			t.Fatal(err)
		}
	}
	// old.notes came in with an import, under a name from before the one name
	// rule (helpers.IsValidName).
	general, secret, plans, legacy := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for name, ch := range map[string]uuid.UUID{"general": general, "secret": secret, "plans": plans, "old.notes": legacy} {
		if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, $2, $3)`, ch, name, name == "secret"); err != nil {
			t.Fatal(err)
		}
	}
	live := "0001-01-01T00:00:00Z"
	inIt := []map[string]any{{"uid": "_:ada"}, {"uid": "_:sam"}}
	manager := []map[string]any{{"uid": "_:ada"}}
	node := func(key, name string, ch uuid.UUID, private bool) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Channel", "ch_uuid": ch.String(), "ch_name": name,
			"ch_about": "", "ch_private": private, "ch_deleted_at": live, "ch_members": inIt, "ch_moderators": manager,
			"ch_created_by": map[string]any{"uid": "_:ada"}}
	}
	set := []map[string]any{node("general", "general", general, false), node("secret", "secret", secret, true), node("plans", "plans", plans, false), node("legacy", "old.notes", legacy, false)}
	for name, id := range people {
		set = append(set, map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": id.String(), "user_name": name, "is_external": name == "gus"})
	}
	uids := dg.Mutate(t, set)
	// Joining gives a member their level in the channel (AddChannelMemberEdge).
	for _, ch := range []uuid.UUID{general, secret, plans} {
		for _, name := range []string{"ada", "sam"} {
			if _, err := env.PG.Exec(`INSERT INTO users_channel_notification (user_id, channel_id, notification_type, updated_at)
				VALUES ($1, $2, 'all', NOW())`, people[name].String(), ch.String()); err != nil {
				t.Fatal(err)
			}
		}
	}

	who := map[string]userModels.UserInfo{}
	for name, id := range people {
		pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		gr, err := userDomain.GetDgraphUserInfoByUUID(ctx, id.String())
		if err != nil {
			t.Fatal(err)
		}
		who[name] = userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *gr}
	}
	// dee leaves, as an admin deactivates anyone.
	if err := userBusiness.DeactivateUser(ctx, people["dee"]); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PG.Exec(`UPDATE users SET is_external = true WHERE id = $1`, people["gus"]); err != nil {
		t.Fatal(err)
	}

	read := func(ch uuid.UUID, person string) (name, about string, member, archived bool) {
		t.Helper()
		info, err := channelBusiness.GetBasicDgraphChannelInfoByUUID(ctx, ch, uids[person])
		if err != nil || info == nil {
			t.Fatalf("reading the channel: %v", err)
		}
		return info.Name, info.About, info.IsMember == 1, helpers.IsSoftDeleted(info.DeletedAt)
	}
	isIn := func(ch uuid.UUID, person string) bool { _, _, m, _ := read(ch, person); return m }
	level := func(ch uuid.UUID, person string) (l string) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT COALESCE((SELECT notification_type::text FROM users_channel_notification
			WHERE user_id = $1 AND channel_id = $2), '')`, people[person].String(), ch.String()).Scan(&l); err != nil {
			t.Fatalf("reading the level: %v", err)
		}
		return l
	}

	// What a join writes goes out as one "joined" event (EmitMembership): the
	// line in the channel's history, the audit row and the webhooks.
	var joinsMu sync.Mutex
	joins := map[string]int{}
	resourceEventBusiness.Sinks.Register(resourceEventBusiness.Sink{Name: "test." + t.Name(),
		Wants: func(e resourceEventBusiness.Event) bool {
			return e.Kind == resourceEventBusiness.MemberAdded && e.ResourceKind == "channel"
		},
		Run: func(_ context.Context, e resourceEventBusiness.Event) {
			joinsMu.Lock()
			defer joinsMu.Unlock()
			for _, s := range e.Subjects {
				joins[e.ResourceUUID+" "+s]++
			}
		}})
	joined := func(ch uuid.UUID, person string) int {
		resourceEventBusiness.Sinks.Settle(10 * time.Second)
		joinsMu.Lock()
		defer joinsMu.Unlock()
		return joins[ch.String()+" "+people[person].String()]
	}
	named := func(ch uuid.UUID, want string) func() bool {
		return func() bool { name, _, _, _ := read(ch, "ada"); return name == want }
	}
	about := func(ch uuid.UUID, want string) func() bool {
		return func() bool { _, got, _, _ := read(ch, "ada"); return got == want }
	}
	long := strings.Repeat("é", 250) // the button's cap, in characters (twice as many bytes)

	rows := []struct {
		name     string
		person   string
		command  string
		channel  *uuid.UUID // nil: typed in a DM
		text     string
		mentions map[string]string
		reply    string // in the reply, case-insensitive; "" = any
		check    func() bool
	}{
		{"join: someone already in it is told, and nothing is written twice", "sam", "join", &general, "", nil, "already in", func() bool {
			return isIn(general, "sam") && joined(general, "sam") == 0
		}},
		{"join: a public channel one is viewing", "bob", "join", &general, "", nil, "", func() bool { return isIn(general, "bob") }},
		{"join: a private channel takes being added", "bob", "join", &secret, "", nil, "private", func() bool { return !isIn(secret, "bob") }},
		{"join: #name joins a public channel", "bob", "join", &general, "#plans", nil, "", func() bool { return isIn(plans, "bob") }},
		{"join: #name never finds a private channel one isn't in", "cy", "join", &general, "#secret", nil, "no channel", func() bool { return !isIn(secret, "cy") }},

		{"invite: a private channel's member who isn't a manager can't add", "sam", "invite", &secret, "@Cy", map[string]string{"cy": people["cy"].String()}, "managers", func() bool { return !isIn(secret, "cy") }},
		{"invite: no one picked is a usage line", "ada", "invite", &secret, "", nil, "/invite @", func() bool { return !isIn(secret, "cy") }},
		{"invite: a typed name nobody picked is not looked up", "ada", "invite", &secret, "@cy", nil, "/invite @", func() bool { return !isIn(secret, "cy") }},
		{"invite: two people is one person at a time, and nobody is added", "ada", "invite", &secret, "@Cy @Bob", map[string]string{"cy": people["cy"].String(), "bob": people["bob"].String()}, "one person at a time", func() bool { return !isIn(secret, "cy") && !isIn(secret, "bob") }},
		{"invite: a manager adds to a private channel", "ada", "invite", &secret, "@Cy", map[string]string{"cy": people["cy"].String()}, "", func() bool { return isIn(secret, "cy") }},
		{"invite: a member adds to a public channel", "sam", "invite", &general, "@Cy", map[string]string{"cy": people["cy"].String()}, "", func() bool { return isIn(general, "cy") }},
		// The add button's one member check (MayAdd) refuses someone
		// deactivated; /invite answers it in its own words.
		{"invite: someone deactivated can't be added", "ada", "invite", &general, "@Dee", map[string]string{"dee": people["dee"].String()}, "@dee can't be added.", func() bool {
			return !isIn(general, "dee") && joined(general, "dee") == 0
		}},
		{"invite: a guest from outside the workspace can't be added", "ada", "invite", &general, "@Gus", map[string]string{"gus": people["gus"].String()}, "@gus is a guest from outside the workspace and can't be added.", func() bool {
			return !isIn(general, "gus") && joined(general, "gus") == 0
		}},
		// Someone who isn't anyone: the person read's own not-found is the
		// one answer that says they can't be added.
		{"invite: someone who isn't anyone can't be added", "ada", "invite", &general, "@Zed", map[string]string{"zed": uuid.New().String()}, "@zed can't be added.", nil},

		{"topic: a member who isn't a manager can't", "sam", "topic", &general, "Ship it", nil, "managers", func() bool { _, about, _, _ := read(general, "ada"); return about == "" }},
		{"topic: nothing after it is a usage line", "ada", "topic", &general, "  ", nil, "/topic <", func() bool { _, about, _, _ := read(general, "ada"); return about == "" }},
		{"topic: one over the button's 250 characters is refused", "ada", "topic", &general, long + "é", nil, "250", about(general, "")},
		{"topic: 250 characters (not bytes) is set", "ada", "topic", &general, long, nil, "", about(general, long)},
		{"topic: a channel named before the name rule still takes one", "ada", "topic", &legacy, "Kept as imported", nil, "", func() bool {
			return named(legacy, "old.notes")() && about(legacy, "Kept as imported")()
		}},
		{"topic: a manager sets it, the rest kept", "ada", "topic", &general, "Ship it Friday", nil, "", func() bool {
			name, about, _, archived := read(general, "ada")
			return about == "Ship it Friday" && name == "general" && !archived
		}},

		{"rename: a member who isn't a manager can't", "sam", "rename", &plans, "roadmap", nil, "managers", func() bool { name, _, _, _ := read(plans, "ada"); return name == "plans" }},
		{"rename: nothing after it is a usage line", "ada", "rename", &plans, "", nil, "/rename <", func() bool { name, _, _, _ := read(plans, "ada"); return name == "plans" }},
		{"rename: one letter is refused, as the button refuses it", "ada", "rename", &plans, "x", nil, "2 to 40", named(plans, "plans")},
		{"rename: a dot is refused, as the button refuses it", "ada", "rename", &plans, "hello.world", nil, "2 to 40", named(plans, "plans")},
		{"rename: a manager renames it", "ada", "rename", &plans, "#roadmap", nil, "", func() bool { name, _, _, _ := read(plans, "ada"); return name == "roadmap" }},

		{"archive: a member who isn't a manager can't", "sam", "archive", &plans, "", nil, "managers", func() bool { _, _, _, archived := read(plans, "ada"); return !archived }},

		{"mute: only someone in the channel", "bob", "mute", &secret, "", nil, "not in", func() bool { return level(secret, "bob") == "" }},
		{"mute: a member mutes", "sam", "mute", &general, "", nil, "muted", func() bool { return level(general, "sam") == postgressStruct.NOTIFICATION_TYPE_BLOCK }},
		{"mute: again goes back to the default level", "sam", "mute", &general, "", nil, "unmuted", func() bool {
			return level(general, "sam") == postgressStruct.NOTIFICATION_TYPE_ALL // what joining gives
		}},

		{"leave: someone not in it is told", "cy", "leave", &plans, "", nil, "not in", func() bool { return !isIn(plans, "cy") }},
		{"leave: a member leaves", "sam", "leave", &general, "", nil, "", func() bool { return !isIn(general, "sam") }},

		{"archive: a manager archives it (soft)", "ada", "archive", &plans, "", nil, "", func() bool { _, _, _, archived := read(plans, "ada"); return archived }},
		{"a channel command in a DM says where it works", "ada", "topic", nil, "Hello", nil, "in a channel", nil},
	}
	dm := "dm-1"
	for _, row := range rows {
		h, ok := commandRegistry[row.command]
		if !ok {
			t.Fatalf("%s: no /%s builtin in the command registry", row.name, row.command)
		}
		cc := CommandContext{User: who[row.person], Command: row.command, Text: row.text, ChannelID: row.channel, Mentions: row.mentions, Timezone: "UTC"}
		if row.channel == nil {
			cc.DmGroupID = &dm
		}
		resp, err := h(ctx, cc)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		got := ""
		if resp != nil {
			got = resp.Text
			if !resp.Ephemeral {
				t.Errorf("%s: the reply is for the person who typed it alone; got %+v", row.name, resp)
			}
		}
		if !strings.Contains(strings.ToLower(got), strings.ToLower(row.reply)) {
			t.Errorf("%s: reply %q, want it to say %q", row.name, got, row.reply)
		}
		if row.check != nil && !row.check() {
			t.Errorf("%s: the channel isn't as the command should leave it (reply %q)", row.name, got)
		}
	}

	// A store that fails under the member check is a failure, not a refusal:
	// /invite says it couldn't (couldnt, which logs it), as the add button's
	// route answers 503. The users table is held, so the check's one read
	// (MayAdd's OnlyMembers) waits out the command's deadline; the channel
	// and the person are read from the graph first.
	held, err := env.PG.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(`LOCK TABLE users IN ACCESS EXCLUSIVE MODE`); err != nil {
		_ = held.Rollback()
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	resp, err := commandRegistry["invite"](short, CommandContext{User: who["ada"], Command: "invite", Text: "@Bob", ChannelID: &secret,
		Mentions: map[string]string{"bob": people["bob"].String()}, Timezone: "UTC"})
	cancel()
	if err := held.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err != nil || resp == nil || !strings.Contains(strings.ToLower(resp.Text), "couldn't add @bob") {
		t.Errorf("invite while the store fails: reply %+v (%v), want it to say it couldn't add @bob", resp, err)
	}
	if isIn(secret, "bob") {
		t.Errorf("invite while the store fails: bob is in the channel")
	}

	// A graph that fails the person's read is a failure too, not someone who
	// isn't anyone: /invite says it couldn't, and couldnt logs it, with no
	// raw id in the line. Only bob's read fails; the channel's still answers.
	lines := &logLines{}
	prevLogger, prevMessages := helpers.Logger, helpers.MessageLogs
	helpers.Logger = slog.New(slog.NewTextHandler(lines, nil))
	lg := log.New(lines, "", 0)
	helpers.MessageLogs = &helpers.Message{InfoLog: lg, ErrorLog: lg}
	t.Cleanup(func() { helpers.Logger, helpers.MessageLogs = prevLogger, prevMessages })
	conn, err := grpc.NewClient(dg.Endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	liveGraph := dgraphInit.DgraphClient
	dgraphInit.DgraphClient = dgo.NewDgraphClient(&failingPersonGraph{DgraphClient: api.NewDgraphClient(conn), person: people["bob"].String()})
	t.Cleanup(func() { dgraphInit.DgraphClient = liveGraph })
	short, cancel = context.WithTimeout(ctx, 5*time.Second)
	resp, err = commandRegistry["invite"](short, CommandContext{User: who["ada"], Command: "invite", Text: "@Bob", ChannelID: &secret,
		Mentions: map[string]string{"bob": people["bob"].String()}, Timezone: "UTC"})
	cancel()
	dgraphInit.DgraphClient = liveGraph
	helpers.Logger, helpers.MessageLogs = prevLogger, prevMessages
	if err != nil || resp == nil || !strings.Contains(strings.ToLower(resp.Text), "couldn't add @bob") {
		t.Errorf("invite while the person read fails: reply %+v (%v), want it to say it couldn't add @bob", resp, err)
	}
	if got := lines.String(); !strings.Contains(got, "business/Command/channelCommands:invite") {
		t.Errorf("invite while the person read fails: no failure line logged; the logs said %q", got)
	} else if strings.Contains(got, people["bob"].String()) {
		t.Errorf("invite while the person read fails: the logs hold bob's raw id: %q", got)
	}
	if isIn(secret, "bob") {
		t.Errorf("invite while the person read fails: bob is in the channel")
	}
}

// failingPersonGraph is the live graph, except that a query for one person
// (its $id) fails, as a graph that went away mid-read does.
type failingPersonGraph struct {
	api.DgraphClient
	person string
}

func (g *failingPersonGraph) Query(ctx context.Context, req *api.Request, opts ...grpc.CallOption) (*api.Response, error) {
	if req.GetVars()["$id"] == g.person {
		return nil, fmt.Errorf("the graph went away")
	}
	return g.DgraphClient.Query(ctx, req, opts...)
}

// logLines is what the logs said while a test held them.
type logLines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
