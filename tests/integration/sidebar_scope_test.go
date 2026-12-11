//go:build integration
// +build integration

package integration_test

// What the sidebar and the unread summary count, and for which channels,
// against a real Postgres and Dgraph. The read marks are read once a request
// now, every kind in one statement, and the channel counts only for the
// channels asked:
//
//   - A channel the reader left, or a private one they are not in, is in no
//     list or count: not the sidebar's channels, unread or mention counts, nor
//     the unread summary's top list or totals, though a mark of theirs may
//     still be on it and its posts name them.
//   - One unread mention is counted, and none once the channel is read.
//   - The channel count runs on the request's context and counts only the
//     channels asked; none asked is nothing read.
//   - The sidebar's read-state statement counts only the channels and chats
//     asked, not a channel left or a chat unasked that still has a mark, and
//     skips a channel key that is not a uuid.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestALeftOrUnseenChannelIsInNoListOrCount|TestOneUnreadMentionIsCountedAndNoneWhenRead|TestTheChannelCountStopsWithItsRequest|TestTheSidebarStatementCountsOnlyThePlacesAsked' -v

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	readStateBusiness "github.com/akashc777/OneCamp/business/ReadState"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	readStateDomain "github.com/akashc777/OneCamp/domain/ReadState"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

// sidebarScope is a reader and Maya, the channels named (each with a row and
// the reader's mark at base), and the posts made: Postgres rows for the
// counts, graph posts (each naming the reader) for the mentions.
type sidebarScope struct {
	env  *integration.Env
	dg   *integration.DgraphEnv
	me   uuid.UUID
	maya uuid.UUID
	base time.Time
}

func newSidebarScope(t *testing.T) *sidebarScope {
	t.Helper()
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	s := &sidebarScope{env: env, dg: integration.SetupDgraph(t), me: uuid.New(), maya: uuid.New(),
		base: time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)}
	for id, name := range map[uuid.UUID]string{s.me: "me", s.maya: "maya"} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// channel makes a channel's row and, when marked, the reader's mark on it at base.
func (s *sidebarScope) channel(t *testing.T, id uuid.UUID, name string, private, marked bool) {
	t.Helper()
	if _, err := s.env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, $2, $3)`, id, name, private); err != nil {
		t.Fatal(err)
	}
	if marked {
		if _, err := s.env.PG.Exec(`INSERT INTO last_seen_channel (user_id, channel_id, user_last_seen) VALUES ($1, $2, $3)`, s.me, id, s.base); err != nil {
			t.Fatal(err)
		}
	}
}

// post is Maya's post in channel at, as its Postgres row; mentioning, it is
// in the graph too, naming the reader, under the channel's graph node key.
func (s *sidebarScope) post(t *testing.T, channel uuid.UUID, key string, at time.Time, mentioning bool) map[string]any {
	t.Helper()
	id := uuid.New()
	if _, err := s.env.PG.Exec(`INSERT INTO posts (id, post_channel, created_by, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`, id, channel, s.maya, at); err != nil {
		t.Fatal(err)
	}
	if !mentioning {
		return nil
	}
	when := at.Format(time.RFC3339Nano)
	return map[string]any{"uid": "_:p-" + id.String(), "dgraph.type": "Post", "post_uuid": id.String(), "post_text": "<p>@me</p>",
		"post_by": map[string]any{"uid": "_:maya"}, "post_channel": map[string]any{"uid": "_:" + key},
		"post_created_at": when, "post_deleted_at": "0001-01-01T00:00:00Z",
		"post_mentions": map[string]any{"uid": "_:m-" + id.String(), "dgraph.type": "Mention", "mention_users": []map[string]any{{"uid": "_:me"}},
			"mention_post": map[string]any{"uid": "_:p-" + id.String()}, "mention_post_uuid": id.String(), "mention_created_at": when}}
}

func (s *sidebarScope) sidebar(t *testing.T) *dgraphStruct.DgraphUser {
	t.Helper()
	u, err := userBusiness.GetDgraphUserInfoByUUIDForSidebarNav(context.Background(), s.me)
	if err != nil || u == nil {
		t.Fatalf("the sidebar: %v", err)
	}
	return u
}

func TestALeftOrUnseenChannelIsInNoListOrCount(t *testing.T) {
	ctx := context.Background()
	s := newSidebarScope(t)
	kept, left, secret := uuid.New(), uuid.New(), uuid.New()
	s.channel(t, kept, "kept", false, true)
	// I left #left a second ago: my mark stays behind, and it has unread
	// posts and one naming me. #secret is private and I was never in it; a
	// mark of mine is on it all the same, and its posts name me.
	s.channel(t, left, "left", false, true)
	s.channel(t, secret, "secret", true, true)
	now := time.Now().UTC()
	nodes := []map[string]any{}
	add := func(n map[string]any) {
		if n != nil {
			nodes = append(nodes, n)
		}
	}
	add(s.post(t, kept, "kept", s.base.Add(time.Hour), true))
	add(s.post(t, left, "left", s.base.Add(time.Hour), false))
	add(s.post(t, left, "left", now.Add(-time.Second), true))
	add(s.post(t, secret, "secret", s.base.Add(time.Hour), false))
	add(s.post(t, secret, "secret", now.Add(-time.Second), true))
	const live = "0001-01-01T00:00:00Z"
	nodes = append(nodes,
		map[string]any{"uid": "_:me", "dgraph.type": "User", "user_uuid": s.me.String(), "user_name": "me",
			"user_channels": []map[string]any{{"uid": "_:kept"}}},
		map[string]any{"uid": "_:maya", "dgraph.type": "User", "user_uuid": s.maya.String(), "user_name": "maya",
			"user_channels": []map[string]any{{"uid": "_:kept"}, {"uid": "_:left"}, {"uid": "_:secret"}}},
		map[string]any{"uid": "_:kept", "dgraph.type": "Channel", "ch_uuid": kept.String(), "ch_name": "kept", "ch_private": false, "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:me"}, {"uid": "_:maya"}}},
		map[string]any{"uid": "_:left", "dgraph.type": "Channel", "ch_uuid": left.String(), "ch_name": "left", "ch_private": false, "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:maya"}}},
		map[string]any{"uid": "_:secret", "dgraph.type": "Channel", "ch_uuid": secret.String(), "ch_name": "secret", "ch_private": true, "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:maya"}}},
	)
	s.dg.Mutate(t, nodes)

	u := s.sidebar(t)
	var unread, mentions uint64
	for _, c := range u.Channels {
		if c == nil {
			continue
		}
		if c.Uuid != kept.String() {
			t.Errorf("the sidebar lists #%s (%s): only #kept is mine", c.Name, c.Uuid)
		}
		unread += c.UnreadPostCount
		mentions += c.UnreadMentionCount
	}
	if len(u.Channels) != 1 || unread != 1 || mentions != 1 {
		t.Errorf("the sidebar: %d channels, %d unread, %d mentions; want #kept alone with 1 and 1", len(u.Channels), unread, mentions)
	}

	sum, err := userBusiness.GetUnreadSummary(ctx, s.me)
	if err != nil {
		t.Fatalf("the unread summary: %v", err)
	}
	if sum.Channels != 1 || sum.Total != sum.Channels+sum.DMs+sum.Activity {
		t.Errorf("the summary counts %d channel posts (total %d = %d + %d + %d); want #kept's 1", sum.Channels, sum.Total, sum.Channels, sum.DMs, sum.Activity)
	}
	for _, p := range sum.Top {
		if strings.Contains(p.Path, left.String()) || strings.Contains(p.Path, secret.String()) {
			t.Errorf("the summary's top list has %s %q (%s)", p.Kind, p.Name, p.Path)
		}
	}
	if len(sum.Top) != 1 || !strings.Contains(sum.Top[0].Path, kept.String()) {
		t.Errorf("the summary's top list: %+v; want #kept alone", sum.Top)
	}
}

func TestOneUnreadMentionIsCountedAndNoneWhenRead(t *testing.T) {
	ctx := context.Background()
	s := newSidebarScope(t)
	launch := uuid.New()
	s.channel(t, launch, "launch", false, true)
	const live = "0001-01-01T00:00:00Z"
	nodes := []map[string]any{
		s.post(t, launch, "launch", s.base.Add(time.Hour), true),
		{"uid": "_:me", "dgraph.type": "User", "user_uuid": s.me.String(), "user_name": "me", "user_channels": []map[string]any{{"uid": "_:launch"}}},
		{"uid": "_:maya", "dgraph.type": "User", "user_uuid": s.maya.String(), "user_name": "maya", "user_channels": []map[string]any{{"uid": "_:launch"}}},
		{"uid": "_:launch", "dgraph.type": "Channel", "ch_uuid": launch.String(), "ch_name": "launch", "ch_private": false, "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:me"}, {"uid": "_:maya"}}},
	}
	uids := s.dg.Mutate(t, nodes)

	counts := func(t *testing.T) (unread, mentions uint64) {
		t.Helper()
		u := s.sidebar(t)
		if len(u.Channels) != 1 || u.Channels[0] == nil || u.Channels[0].Uuid != launch.String() {
			t.Fatalf("the sidebar's channels: %+v; want #launch", u.Channels)
		}
		return u.Channels[0].UnreadPostCount, u.Channels[0].UnreadMentionCount
	}
	if unread, mentions := counts(t); unread != 1 || mentions != 1 {
		t.Errorf("before reading: %d unread, %d mentions; want 1 and 1", unread, mentions)
	}

	who := &userModels.UserInfo{}
	who.UserPostgresInfo.Id = s.me
	who.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: uids["me"], Uuid: s.me.String(), UserName: "me"}
	if err := readStateBusiness.States.MarkRead(ctx, who, conversationBusiness.Ref{Kind: conversationBusiness.KindChannel, ID: launch.String()}); err != nil {
		t.Fatalf("reading #launch: %v", err)
	}
	if unread, mentions := counts(t); unread != 0 || mentions != 0 {
		t.Errorf("after reading: %d unread, %d mentions; want none", unread, mentions)
	}
	if sum, err := userBusiness.GetUnreadSummary(ctx, s.me); err != nil || sum.Channels != 0 || len(sum.Top) != 0 {
		t.Errorf("the summary after reading: %+v %v; want no channel posts", sum, err)
	}
}

func TestTheChannelCountStopsWithItsRequest(t *testing.T) {
	ctx := context.Background()
	s := newSidebarScope(t)
	asked, other := uuid.New(), uuid.New()
	s.channel(t, asked, "asked", false, true)
	s.channel(t, other, "other", false, true)
	s.post(t, asked, "asked", s.base.Add(time.Hour), false)
	s.post(t, asked, "asked", s.base.Add(2*time.Hour), false)
	s.post(t, other, "other", s.base.Add(time.Hour), false)

	err, counts := postDomain.GetLatestPostInChannelCountByUserID(ctx, s.me, []string{asked.String()})
	if err != nil {
		t.Fatalf("counting #asked: %v", err)
	}
	if len(counts) != 1 || counts[asked.String()] == nil || counts[asked.String()].PostCount != 2 {
		t.Errorf("counting #asked alone: %d channels back (#asked %+v, #other %+v); want #asked's 2 alone", len(counts), counts[asked.String()], counts[other.String()])
	}

	if err, counts := postDomain.GetLatestPostInChannelCountByUserID(ctx, s.me, nil); err != nil || len(counts) != 0 {
		t.Errorf("counting no channels: %d back, %v; want none and nothing read", len(counts), err)
	}

	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err, counts := postDomain.GetLatestPostInChannelCountByUserID(gone, s.me, []string{asked.String(), other.String()}); err == nil {
		t.Errorf("a request that stopped still counted %d channels: the count runs on its own context", len(counts))
	}
}

// TestTheSidebarStatementCountsOnlyThePlacesAsked is the read-state
// statement's key bind. I have a mark on four conversations, each with rows
// by Maya since, and the sidebar asks for two of them. A channel I left and a
// chat it did not ask for keep their marks but count nothing: the statement
// reads none of their rows. A channel key that is not a uuid is skipped, not
// a failed statement.
func TestTheSidebarStatementCountsOnlyThePlacesAsked(t *testing.T) {
	ctx := context.Background()
	s := newSidebarScope(t)
	listed, left := uuid.New(), uuid.New()
	s.channel(t, listed, "listed", false, true)
	// I left #left: my mark stays behind, and Maya posted twice since.
	s.channel(t, left, "left", false, true)
	s.post(t, listed, "listed", s.base.Add(-time.Hour), false)
	s.post(t, listed, "listed", s.base.Add(time.Hour), false)
	s.post(t, listed, "listed", s.base.Add(2*time.Hour), false)
	s.post(t, left, "left", s.base.Add(time.Hour), false)
	s.post(t, left, "left", s.base.Add(2*time.Hour), false)

	// My DM with Maya is listed; another chat with her is not asked. I have
	// a mark on each at base; she wrote in each since, and once in the DM
	// before it.
	dm, unasked := helpers.GetGroupingId(s.me.String(), s.maya.String()), uuid.New().String()
	chats := []struct {
		grp   string
		hours int
	}{{dm, -1}, {dm, 1}, {dm, 2}, {dm, 3}, {unasked, 1}, {unasked, 2}}
	for _, c := range chats {
		if _, err := s.env.PG.Exec(`INSERT INTO chats (id, grp_id, created_by, created_at, updated_at) VALUES ($1, $2, $3, $4, $4)`,
			uuid.New(), c.grp, s.maya, s.base.Add(time.Duration(c.hours)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	for _, grp := range []string{dm, unasked} {
		if _, err := s.env.PG.Exec(`INSERT INTO last_seen_chat (user_id, grp_id, user_last_seen) VALUES ($1, $2, $3)`, s.me, grp, s.base); err != nil {
			t.Fatal(err)
		}
	}

	state, err := readStateDomain.Sidebar(ctx, s.me, []string{listed.String(), "not-a-uuid"}, []string{dm})
	if err != nil {
		t.Fatalf("the sidebar's read state, asked a channel key that is not a uuid: %v; want that key skipped", err)
	}
	if got := state.Channels[listed.String()].Unread; got != 2 {
		t.Errorf("#listed counts %d unread; want its 2", got)
	}
	if got := state.Chats[dm].Unread; got != 3 {
		t.Errorf("the listed DM counts %d unread; want its 3", got)
	}
	if got := state.Channels[left.String()].Unread; got != 0 {
		t.Errorf("#left, a channel I left, counts %d unread; want 0: the statement read the rows of a channel not asked", got)
	}
	if got := state.Chats[unasked].Unread; got != 0 {
		t.Errorf("a chat not asked counts %d unread; want 0: the statement read the rows of a chat not asked", got)
	}
}
