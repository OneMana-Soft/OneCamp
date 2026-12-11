//go:build integration

package integration_test

// An edit keeps the link cards its message had taken off (business/LinkPreview
// KeepOff, chat P4), on the test Dgraph, through each kind's own save: a
// channel's post (business/Post UpdatePost), a DM's and a group's message
// (business/Chat UpdateChat), a channel reply, whose copy in the channel
// follows it (UpdatePostComment), and a DM's and a group's reply
// (UpdateChatComment). The edit's HTML comes without the mark, as an editor
// sends it: the link that was off is off again, matched by its page, a link
// that wasn't stays unmarked, and a link new in the edit gets no mark. Then a
// bot's reply whose card a channel admin took off (Hide), edited as SlackBridge
// and the AI agent edit one (business/BotPost EditCommentToPostAsBot), and a
// bot's streamed post and streamed reply whose card was taken off while they
// streamed, then written whole (Finalize); their cards are the AI edition's.
//
// Run: PKGS=./tests/integration/ integ_rel.sh <wt> <log> '^TestAnEditKeepsTheCardsTakenOffOnTheGraph$'

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	chatAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	postAdapter "github.com/akashc777/OneCamp/adapter/Post"
	botpost "github.com/akashc777/OneCamp/business/BotPost"
	chatBusiness "github.com/akashc777/OneCamp/business/Chat"
	linkPreviewBusiness "github.com/akashc777/OneCamp/business/LinkPreview"
	postBusiness "github.com/akashc777/OneCamp/business/Post"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	messageDomain "github.com/akashc777/OneCamp/domain/Message"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestAnEditKeepsTheCardsTakenOffOnTheGraph(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.StubMqttClient(t)
	integration.AcceptingOpenSearch(t)
	dg := integration.SetupDgraph(t)
	const (
		zero = "0001-01-01T00:00:00Z"
		// As stored: the launch link's card taken off, the other link's not.
		stored = `<p>See <a data-preview="off" href="https://example.com/launch">launch</a> and <a href="https://other.example/">other</a></p>`
		// As it was sent, before anyone took a card off.
		plain = `<p>See <a href="https://example.com/launch">launch</a> and <a href="https://other.example/">other</a></p>`
		// As an editor sends the edit: no mark, new words, a new link.
		edit = `<p>Now <a href="https://example.com/launch" target="_blank">the launch</a>, <a href="https://other.example/">other</a> and <a href="https://new.example/">new</a></p>`
		want = `<p>Now <a data-preview="off" href="https://example.com/launch" target="_blank">the launch</a>, <a href="https://other.example/">other</a> and <a href="https://new.example/">new</a></p>`
	)
	ana, ben, cat, botID := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for i, u := range []uuid.UUID{ana, ben, cat, botID} {
		name := []string{"ana", "ben", "cat", "bridge"}[i]
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2, $3, $4, NOW(), NOW())`,
			u, u.String()+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
	}
	id := map[string]string{"ch": uuid.NewString()}
	for _, k := range []string{"post", "root", "reply", "copy", "dm", "dmRoot", "dmReply", "group", "groupRoot", "groupReply", "botReply", "streamRoot"} {
		id[k] = uuid.NewString()
	}
	dmGrp, groupGrp := helpers.GetGroupingId(ben.String(), ana.String()), "grp-"+uuid.NewString()
	ref := func(name string) map[string]any { return map[string]any{"uid": "_:" + name} }
	person := func(name string, u uuid.UUID) map[string]any {
		return map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": u.String(), "user_name": name, "user_deleted_at": zero}
	}
	post := func(key, text string, by string) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Post", "post_uuid": id[key], "post_text": text, "post_deleted_at": zero, "post_by": ref(by), "post_channel": ref("ch")}
	}
	chat := func(key, text, from, to, dm string) map[string]any {
		n := map[string]any{"uid": "_:" + key, "dgraph.type": "Chat", "chat_uuid": id[key], "chat_body_text": text, "chat_deleted_at": zero, "chat_from": ref(from), "chat_dm": ref(dm)}
		if to != "" {
			n["chat_to"] = ref(to)
		}
		return n
	}
	reply := func(key, on, onPred string) map[string]any {
		return map[string]any{"uid": "_:" + key, "dgraph.type": "Comment", "comment_uuid": id[key], "comment_text": stored, "comment_deleted_at": zero, "comment_by": ref("ana"), onPred: ref(on)}
	}
	copyNode := post("copy", stored, "ana")
	copyNode["post_broadcast_of"] = ref("reply")
	// A bot's reply in the thread, its card not yet taken off.
	botReply := reply("botReply", "root", "comment_post")
	botReply["comment_text"], botReply["comment_by"] = plain, ref("bot")
	uids := dg.Mutate(t, []map[string]any{
		person("ana", ana), person("ben", ben), person("cat", cat), person("bot", botID),
		{"uid": "_:ch", "dgraph.type": "Channel", "ch_uuid": id["ch"], "ch_deleted_at": zero, "ch_members": []map[string]any{ref("ana"), ref("ben")}, "ch_moderators": []map[string]any{ref("ben")}},
		{"uid": "_:dmNode", "dgraph.type": "Dm", "dm_grouping_id": dmGrp, "dm_participants": []map[string]any{ref("ana"), ref("ben")}},
		{"uid": "_:groupNode", "dgraph.type": "Dm", "dm_grouping_id": groupGrp, "dm_participants": []map[string]any{ref("ana"), ref("cat")}},
		post("post", stored, "ana"), post("root", "<p>root</p>", "ben"), reply("reply", "root", "comment_post"), copyNode,
		chat("dm", stored, "ana", "ben", "dmNode"), chat("dmRoot", "<p>root</p>", "ben", "ana", "dmNode"), reply("dmReply", "dmRoot", "comment_chat"),
		chat("group", stored, "ana", "", "groupNode"), chat("groupRoot", "<p>root</p>", "cat", "", "groupNode"), reply("groupReply", "groupRoot", "comment_chat"),
		botReply, post("streamRoot", "<p>numbers?</p>", "ben"),
	})
	// The streams write the bot's post and reply rows too.
	if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'launch', false)`, id["ch"]); err != nil {
		t.Fatal(err)
	}
	var u userModels.UserInfo
	u.UserPostgresInfo.Id = ana
	u.UserDgraphInfo = dgraphStruct.DgraphUser{Uuid: ana.String(), UserName: "ana"}
	// As an import's edit runs: nobody is sent it live (no broker here).
	as := context.WithValue(context.WithValue(ctx, helpers.UserInfoContextKey, u), helpers.BulkImportContextKey, true)
	text := func(t *testing.T, of messageDomain.TextOf, key string) string {
		t.Helper()
		var res struct {
			Q []map[string]any `json:"q"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ q(func: eq(`+of.ID+`, "`+id[key]+`")) { `+of.Text+` } }`), &res); err != nil || len(res.Q) != 1 {
			t.Fatalf("%s: %d nodes, %v", key, len(res.Q), err)
		}
		s, _ := res.Q[0][of.Text].(string)
		return s
	}
	anaBy := &dgraphStruct.DgraphUser{Uuid: ana.String()}

	for _, c := range []struct {
		name string
		key  string
		of   messageDomain.TextOf
		save func() error
	}{
		{"a channel post", "post", messageDomain.PostText, func() error {
			return postBusiness.UpdatePost(as, &postAdapter.InputCreateOrUpdatePostInfo{Uuid: id["post"], HTMLText: edit, ChannelUuid: id["ch"]}, nil, uuid.MustParse(id["post"]), id["ch"], ana.String())
		}},
		{"a DM message", "dm", messageDomain.ChatText, func() error {
			return chatBusiness.UpdateChat(as, &chatAdapter.ChatInfo{Uuid: id["dm"], TextHtml: edit}, uuid.MustParse(id["dm"]), dmGrp, ana.String(), nil)
		}},
		{"a group message", "group", messageDomain.ChatText, func() error {
			return chatBusiness.UpdateChat(as, &chatAdapter.ChatInfo{Uuid: id["group"], TextHtml: edit}, uuid.MustParse(id["group"]), groupGrp, ana.String(), nil)
		}},
		{"a channel reply", "reply", messageDomain.CommentText, func() error {
			raw := &dgraphStruct.DgraphComment{Uuid: id["reply"], CommentBy: anaBy, Post: &dgraphStruct.DgraphPost{Uuid: id["root"], Channel: &dgraphStruct.DgraphChannel{Uuid: id["ch"]}}}
			return postBusiness.UpdatePostComment(as, uuid.MustParse(id["reply"]), &postAdapter.InputCreateOrUpdateCommentToPost{Uuid: id["reply"], PostUuid: id["root"], HTMLText: edit}, nil, raw)
		}},
		{"a DM reply", "dmReply", messageDomain.CommentText, func() error {
			return chatBusiness.UpdateChatComment(as, uuid.MustParse(id["dmReply"]), &chatAdapter.InputCreateOrUpdateCommentToChat{Uuid: id["dmReply"], ChatUuid: id["dmRoot"], HTMLText: edit}, nil,
				&dgraphStruct.DgraphChat{Uuid: id["dmRoot"], DM: &dgraphStruct.DgraphDm{GroupingId: dmGrp}}, &dgraphStruct.DgraphComment{Uuid: id["dmReply"], CommentBy: anaBy})
		}},
		{"a group reply", "groupReply", messageDomain.CommentText, func() error {
			return chatBusiness.UpdateChatComment(as, uuid.MustParse(id["groupReply"]), &chatAdapter.InputCreateOrUpdateCommentToChat{Uuid: id["groupReply"], ChatUuid: id["groupRoot"], HTMLText: edit}, nil,
				&dgraphStruct.DgraphChat{Uuid: id["groupRoot"], DM: &dgraphStruct.DgraphDm{GroupingId: groupGrp}}, &dgraphStruct.DgraphComment{Uuid: id["groupReply"], CommentBy: anaBy})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := c.save(); err != nil {
				t.Fatalf("the edit: %v", err)
			}
			if got := text(t, c.of, c.key); got != want {
				t.Errorf("saved:\n%s\nwant the launch link still off, the others unmarked:\n%s", got, want)
			}
			if c.key == "reply" {
				if got := text(t, messageDomain.PostText, "copy"); got != want {
					t.Errorf("the reply's copy in the channel:\n%s\nwant\n%s", got, want)
				}
			}
		})
	}
	// A bot's reply: ben, the channel's admin, takes the launch link's card
	// off; the bot then edits the reply (business/BotPost editCommentAsBot,
	// which SlackBridge's inbound edits and the AI agent's status edits run).
	// Its HTML is the bot's own (sanitized), so the check is by link: the
	// launch link off, every other link unmarked, the edit's words saved.
	bot := &userBusiness.BotIdentity{UserID: botID, DgraphUID: uids["bot"], UUID: botID.String(), Name: "bridge"}
	hide := func(t *testing.T, kind, msg string) {
		t.Helper()
		benV := linkPreviewBusiness.Viewer{UID: uids["ben"], UUID: ben.String()}
		if changed, err := linkPreviewBusiness.Hide(ctx, benV, kind, msg, "https://example.com/launch"); err != nil || !changed {
			t.Fatalf("the admin's hide: changed %v, %v", changed, err)
		}
	}
	t.Run("a bot's reply, after a channel admin took its card off", func(t *testing.T) {
		hide(t, linkPreviewBusiness.KindComment, id["botReply"])
		if _, err := botpost.EditCommentToPostAsBot(ctx, uuid.MustParse(id["root"]), uuid.MustParse(id["botReply"]), edit, bot); err != nil {
			t.Fatalf("the bot's edit: %v", err)
		}
		keptOff(t, text(t, messageDomain.CommentText, "botReply"))
	})

	// A bot's streamed answer: its first words are written (Push) with the
	// launch link, ben takes that card off while it streams, and the whole
	// answer is written over it (Finalize). The card legs need the AI edition:
	// there an answer's markdown becomes its links (business/BotPost
	// markdown.go), so it has a card to take off. Without AI nothing but this
	// test streams a bot's answer and its [launch](url) stays words: the stream
	// is written and ended, and its words are saved.
	ai := helpers.FeatureRegistered(helpers.FeatureNameAI)
	streamEnded := func(t *testing.T, got string) {
		t.Helper()
		if ai {
			keptOff(t, got)
		} else if !strings.Contains(got, "the launch") {
			t.Errorf("the stream's end didn't save its words:\n%s", got)
		}
	}
	const streamed, answer = "See [launch](https://example.com/launch) and [other](https://other.example/)",
		"Now [the launch](https://example.com/launch), [other](https://other.example/) and [new](https://new.example/)"
	t.Run("a bot's streamed post, its card taken off while it streamed", func(t *testing.T) {
		s, err := botpost.BeginChannelStream(ctx, uuid.MustParse(id["ch"]), bot, "")
		if err != nil {
			t.Fatal(err)
		}
		s.Push(ctx, streamed)
		var res struct {
			Q []map[string]any `json:"q"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ q(func: type(Post)) @filter(uid_in(post_by, `+uids["bot"]+`)) { post_uuid } }`), &res); err != nil || len(res.Q) != 1 {
			t.Fatalf("the streamed post: %+v, %v", res, err)
		}
		id["streamPost"], _ = res.Q[0]["post_uuid"].(string)
		if ai {
			hide(t, linkPreviewBusiness.KindPost, id["streamPost"])
		}
		if _, err := s.Finalize(ctx, answer); err != nil {
			t.Fatalf("the stream's end: %v", err)
		}
		streamEnded(t, text(t, messageDomain.PostText, "streamPost"))
	})
	t.Run("a bot's streamed reply, its card taken off while it streamed", func(t *testing.T) {
		s, err := botpost.BeginPostCommentStream(ctx, uuid.MustParse(id["streamRoot"]), bot, "")
		if err != nil {
			t.Fatal(err)
		}
		s.Push(ctx, streamed)
		var res struct {
			Q []struct {
				Replies []map[string]any `json:"post_comments"`
			} `json:"q"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ q(func: eq(post_uuid, "`+id["streamRoot"]+`")) { post_comments { comment_uuid } } }`), &res); err != nil || len(res.Q) != 1 || len(res.Q[0].Replies) != 1 {
			t.Fatalf("the streamed reply: %+v, %v", res, err)
		}
		id["streamReply"], _ = res.Q[0].Replies[0]["comment_uuid"].(string)
		if ai {
			hide(t, linkPreviewBusiness.KindComment, id["streamReply"])
		}
		if _, err := s.Finalize(ctx, answer); err != nil {
			t.Fatalf("the stream's end: %v", err)
		}
		streamEnded(t, text(t, messageDomain.CommentText, "streamReply"))
	})
}

// keptOff checks an edit's saved HTML whose attributes aren't the editor's own
// (a bot's, sanitized): its words saved, the launch link off, every other
// link unmarked.
func keptOff(t *testing.T, got string) {
	t.Helper()
	if !strings.Contains(got, "the launch") {
		t.Errorf("the edit's words weren't saved:\n%s", got)
	}
	launch := 0
	for _, a := range regexp.MustCompile(`<a\s[^>]*>`).FindAllString(got, -1) {
		isLaunch := strings.Contains(a, `href="https://example.com/launch"`)
		if off := strings.Contains(a, `data-preview="off"`); off != isLaunch {
			t.Errorf("%s: off %v; want only the launch link off, in\n%s", a, off, got)
		}
		if isLaunch {
			launch++
		}
	}
	if launch != 1 {
		t.Errorf("%d launch links; want 1, in\n%s", launch, got)
	}
}
