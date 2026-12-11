//go:build integration
// +build integration

// A read the web app makes ahead of an open (X-Read-Ahead: 1,
// helpers.IsReadAhead) marks nothing, against real Postgres and Dgraph.
//
// The web reads a conversation ahead of opening it (hovering it in the
// sidebar, or at idle the likeliest next ones; speed rows fluid-03 and
// fluid-04), so the open finds its answer waiting. Opening a DM's or a
// group's latest page (GET /dm/latestChat, /groupChat/latestChat) marked it
// read: a read made ahead would have moved its unread count, and shown the
// sender "Seen" (business/Chat/readReceipts.go reads the same marker), for a
// message nobody opened. Now every GET the web reads ahead answers the same
// with the header and leaves every last-seen, receipt and read-state row as
// it was; the open marks it seen itself (POST /dm/seen, /groupChat/seen,
// /ch/markSeen). The header grants nothing: a read someone may not make is
// refused with it as without it, and marks nothing either way.
//
// Run: go test -tags=integration ./tests/integration/ -run TestAReadAheadMarksNothing -v
package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	lastSeenActivityBusiness "github.com/akashc777/OneCamp/business/LastSeenActivity"
	lastseenChannelBusiness "github.com/akashc777/OneCamp/business/LastSeenChannel"
	lastseenBusiness "github.com/akashc777/OneCamp/business/LastSeenChat"
	channelController "github.com/akashc777/OneCamp/controllers/Channel"
	chatController "github.com/akashc777/OneCamp/controllers/Chat"
	postController "github.com/akashc777/OneCamp/controllers/Post"
	userController "github.com/akashc777/OneCamp/controllers/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// readStateTables is every table a read could mark: the last-seen markers
// (unread counts, and the read receipts a sender sees), a thread's readers and
// followers, the inbox's marks, and what someone follows.
var readStateTables = []string{"last_seen_chat", "last_seen_channel", "last_seen_activity", "thread_participants", "inbox_marks", "resource_follows"}

func TestAReadAheadMarksNothing(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	dg := integration.SetupDgraph(t)
	integration.StubMqttClient(t)
	t.Cleanup(func() { helpers.SettleBackground(10 * time.Second) })

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	people, uids := map[string]uuid.UUID{}, map[string]string{}
	for _, name := range []string{"ada", "bea", "cal", "out"} {
		id := uuid.New()
		people[name] = id
		exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2 || '@acme.test', $2, $2, NOW(), NOW())`, id, name)
		uids[name] = dg.Mutate(t, map[string]any{"uid": "_:u", "dgraph.type": "User", "user_uuid": id.String(), "user_name": name})["u"]
	}
	person := func(name string) map[string]any { return map[string]any{"uid": uids[name]} }
	t0 := time.Now().Add(-time.Hour).Truncate(time.Second)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

	// #general (ada and bea) with a post that has a thread; #secret, bea's
	// alone, with one.
	general, secret, thread, hidden := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'general', false), ($2, 'secret', true)`, general, secret)
	zero := "0001-01-01T00:00:00Z"
	post := func(id uuid.UUID, ch string) map[string]any {
		return map[string]any{"dgraph.type": "Post", "post_uuid": id.String(), "post_text": "<p>ship it</p>",
			"post_by": person("bea"), "post_channel": map[string]any{"uid": "_:" + ch},
			"post_created_at": at(1).Format(time.RFC3339Nano), "post_deleted_at": zero,
			"post_comments": []map[string]any{{"dgraph.type": "Comment", "comment_uuid": uuid.NewString(),
				"comment_text": "<p>on it</p>", "comment_deleted_at": zero, "comment_by": person("bea"),
				"comment_created_at": at(2).Format(time.RFC3339Nano)}}}
	}
	dg.Mutate(t, []map[string]any{
		{"uid": "_:general", "dgraph.type": "Channel", "ch_uuid": general.String(), "ch_name": "general", "ch_private": false,
			"ch_deleted_at": zero, "ch_members": []map[string]any{person("ada"), person("bea")},
			"ch_posts": []map[string]any{post(thread, "general")}},
		{"uid": "_:secret", "dgraph.type": "Channel", "ch_uuid": secret.String(), "ch_name": "secret", "ch_private": true,
			"ch_deleted_at": zero, "ch_members": []map[string]any{person("bea")},
			"ch_posts": []map[string]any{post(hidden, "secret")}},
	})

	// Ada's DM with bea and her group with bea and cal, two messages from bea
	// in each since ada last looked; the group's first has a thread.
	dm := helpers.GetGroupingId(people["ada"].String(), people["bea"].String())
	group := strings.ReplaceAll(uuid.NewString(), "-", "")
	live := time.Unix(0, 0).UTC().Format(time.RFC3339Nano)
	var groupThread string
	conversation := func(grouping string, members ...string) {
		var ps, chats []map[string]any
		for _, m := range members {
			ps = append(ps, person(m))
		}
		for i := 1; i <= 2; i++ {
			id := uuid.NewString()
			exec(`INSERT INTO chats (id, created_by, grp_id, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`, id, people["bea"], grouping, at(i))
			c := map[string]any{"dgraph.type": "Chat", "chat_uuid": id, "chat_body_text": "<p>hi</p>",
				"chat_created_at": at(i).Format(time.RFC3339Nano), "chat_deleted_at": live,
				"chat_from": person("bea"), "chat_dm": map[string]any{"uid": "_:dm"}}
			if grouping == group && i == 1 {
				groupThread = id
				c["chat_comments"] = []map[string]any{{"dgraph.type": "Comment", "comment_uuid": uuid.NewString(),
					"comment_text": "<p>ok</p>", "comment_by": person("cal"), "comment_created_at": at(3).Format(time.RFC3339Nano)}}
			}
			chats = append(chats, c)
		}
		dg.Mutate(t, map[string]any{"uid": "_:dm", "dgraph.type": "Dm", "dm_grouping_id": grouping,
			"dm_participants": ps, "dm_chats": chats})
	}
	conversation(dm, "ada", "bea")
	conversation(group, "ada", "bea", "cal")

	// Where ada last looked, everywhere a read could move it.
	for _, grp := range []string{dm, group} {
		if err := lastseenBusiness.CreateOrUpdateLastSeenChat(ctx, grp, people["ada"], t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := lastseenChannelBusiness.CreateOrUpdateLastSeenChannel(ctx, people["ada"], general); err != nil {
		t.Fatal(err)
	}
	if err := lastSeenActivityBusiness.CreateOrUpdateLastSeenActivity(ctx, people["ada"]); err != nil {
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
	// get is a GET as who, read ahead (the header the web sends, spelled as
	// it sends it) or opened.
	get := func(who string, ahead bool, handler http.HandlerFunc, param, value string) (int, any) {
		t.Helper()
		rc := chi.NewRouteContext()
		rc.URLParams.Add(param, value)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if ahead {
			req.Header.Set("X-Read-Ahead", "1")
		}
		rec := httptest.NewRecorder()
		handler(rec, req.WithContext(context.WithValue(as(who), chi.RouteCtxKey, rc)))
		var body any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("an answer that isn't JSON: %v: %.200s", err, rec.Body.String())
		}
		return rec.Code, body
	}
	// state is every read-state table's rows, as one sum each, once whatever
	// a read started in the background has settled.
	state := func() map[string]string {
		t.Helper()
		helpers.SettleBackground(10 * time.Second)
		sums := map[string]string{}
		for _, table := range readStateTables {
			var sum string
			if err := env.PG.QueryRow(`SELECT COALESCE(md5(string_agg(t::text, '|' ORDER BY t::text)), '') FROM ` + table + ` t`).Scan(&sum); err != nil {
				t.Fatalf("read %s: %v", table, err)
			}
			sums[table] = sum
		}
		return sums
	}
	changed := func(before, after map[string]string) (tables []string) {
		for _, table := range readStateTables {
			if before[table] != after[table] {
				tables = append(tables, table)
			}
		}
		return tables
	}

	// Every GET the web reads ahead. marks: opening it (no header) marks the
	// conversation read, which shows the check sees a mark; the others mark
	// nothing either way.
	reads := []struct {
		route        string
		handler      http.HandlerFunc
		param, value string
		marks        bool
	}{
		{"/ch/channelBasicInfo", channelController.GetChannelBasicInfoByUUID, "channel_uuid", general.String(), false},
		{"/po/latestPosts", postController.GetLatestPosts, "channel_uuid", general.String(), false},
		{"/po/allComments", postController.PostByUUIDWithAllComments, "post_uuid", thread.String(), false},
		{"/user/profile", userController.GetProfileByUserId, "user_id", people["bea"].String(), false},
		{"/dm/latestChat", chatController.GetLatestChats, "user_uuid", people["bea"].String(), true},
		{"/groupChat/getDmParticipants", chatController.GetGroupDMParticipants, "grp_id", group, false},
		{"/groupChat/latestChat", chatController.GetLatestGroupChats, "grp_id", group, true},
		{"/dm/chatWithAllComments", chatController.GetDgraphChatByUUIDWithAllComments, "chat_uuid", groupThread, false},
	}
	for _, read := range reads {
		before := state()
		code, ahead := get("ada", true, read.handler, read.param, read.value)
		if code != http.StatusOK {
			t.Fatalf("GET %s read ahead: %d %.300v", read.route, code, ahead)
		}
		if moved := changed(before, state()); moved != nil {
			t.Errorf("GET %s read ahead marked %v", read.route, moved)
		}
		code, opened := get("ada", false, read.handler, read.param, read.value)
		if code != http.StatusOK {
			t.Fatalf("GET %s opened: %d %.300v", read.route, code, opened)
		}
		if !reflect.DeepEqual(ahead, opened) {
			t.Errorf("GET %s answered\n%.600v\nread ahead, and\n%.600v\nopened", read.route, ahead, opened)
		}
		if moved := changed(before, state()); (moved != nil) != read.marks {
			t.Errorf("GET %s opened marked %v; want a mark: %v", read.route, moved, read.marks)
		}
	}

	// The header grants nothing: what someone may not read is refused with it
	// as it is without it (403 or 404), and marks nothing either way. A DM is
	// always its asker's own, so the one a DM refuses is a DM with no one (400,
	// as today: business/Chat ErrNoSuchPerson).
	access := []int{http.StatusForbidden, http.StatusNotFound}
	refused := []struct {
		who, route   string
		handler      http.HandlerFunc
		param, value string
		want         []int
	}{
		{"ada", "/ch/channelBasicInfo", channelController.GetChannelBasicInfoByUUID, "channel_uuid", secret.String(), access},
		{"ada", "/po/latestPosts", postController.GetLatestPosts, "channel_uuid", secret.String(), access},
		{"ada", "/po/allComments", postController.PostByUUIDWithAllComments, "post_uuid", hidden.String(), access},
		{"out", "/dm/latestChat", chatController.GetLatestChats, "user_uuid", uuid.NewString(), []int{http.StatusBadRequest}},
		{"out", "/groupChat/getDmParticipants", chatController.GetGroupDMParticipants, "grp_id", group, access},
		{"out", "/groupChat/latestChat", chatController.GetLatestGroupChats, "grp_id", group, access},
		{"out", "/dm/chatWithAllComments", chatController.GetDgraphChatByUUIDWithAllComments, "chat_uuid", groupThread, access},
	}
	for _, read := range refused {
		before := state()
		ahead, _ := get(read.who, true, read.handler, read.param, read.value)
		opened, _ := get(read.who, false, read.handler, read.param, read.value)
		if ahead != opened || !slices.Contains(read.want, ahead) {
			t.Errorf("GET %s as %s: %d read ahead, %d opened; want the same refusal, one of %v", read.route, read.who, ahead, opened, read.want)
		}
		if moved := changed(before, state()); moved != nil {
			t.Errorf("GET %s as %s, refused, marked %v", read.route, read.who, moved)
		}
	}
}
