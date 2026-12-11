//go:build integration

package integration_test

// A forward tried again is the same forward (CODE-REVIEWER-886 N4). The app
// gives a forward an id when Forward is pressed (client_msg_id) and sends it
// again with the same id after a failure; when the first one went and only its
// answer was lost, the server, which has it, answers it again and writes
// nothing more: one message in each place it went. It is kept as a message's
// send is (business/Send Once): by the person, the message forwarded and the
// id. Another id is another forward, and so is the same id from someone else,
// or on another message, a second direct message included (CODE-REVIEWER-897).
//
// Run: PKGS=./tests/integration/ with -run TestAForwardSentTwice

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	chatAdapter "github.com/akashc777/OneCamp/adapter/Chat"
	chatController "github.com/akashc777/OneCamp/controllers/Chat"
	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/helpers"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/akashc777/OneCamp/models/redis/registry"
)

func TestAForwardSentTwiceIsWrittenOnce(t *testing.T) {
	w := newB25World(t)
	general, source, another := uuid.NewString(), uuid.NewString(), uuid.NewString()
	name := "fwd-once-" + general[:8]
	w.channel(t, general, name, false, "", []string{"maya", "jonas"}, nil, map[string]string{source: "jonas", another: "jonas"})
	if _, err := w.env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private, created_by) VALUES ($1, $2, false, $3)`, general, name, w.people["jonas"]); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{source, another} {
		if _, err := w.env.PG.Exec(`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, p, general, w.people["jonas"]); err != nil {
			t.Fatal(err)
		}
	}
	// Two direct messages from Jonas to Maya, the other messages forwarded.
	dm := func(words string) string {
		t.Helper()
		_, data, _ := w.call(t, "jonas", chatController.CreateChat, http.MethodPost, chatAdapter.ChatInfo{ToUuid: w.people["maya"].String(), TextHtml: words})
		var chat struct {
			UUID string `json:"uuid"`
		}
		if json.Unmarshal(data, &chat) != nil || chat.UUID == "" {
			t.Fatalf("the DM: %s", data)
		}
		return chat.UUID
	}
	lunch, friday := dm("<p>Lunch?</p>"), dm("<p>Friday's plan</p>")
	// The message forwarded, as the request names it.
	postOf := func(uuid string) map[string]any {
		return map[string]any{"fwd_channel_uuid": general, "fwd_post_uuid": uuid}
	}
	post := postOf(source)
	chat := func(uuid string) map[string]any { return map[string]any{"fwd_chat_uuid": uuid} }

	// forward sends who's forward of a message to Sam, with the id their app
	// gave it ("" for none), and answers its status.
	forward := func(who, id string, of map[string]any) (int, string) {
		t.Helper()
		body := map[string]any{"fwd_text": "<p>see this</p>", "fwd_list": []map[string]any{{"user_uuid": w.people["sam"].String()}}}
		for k, v := range of {
			body[k] = v
		}
		if id != "" {
			body["client_msg_id"] = id
		}
		code, _, msg := w.call(t, who, userController.FwdUserMessage, http.MethodPost, body)
		return code, msg
	}
	sent := func(who, id string, of map[string]any) {
		t.Helper()
		if code, msg := forward(who, id, of); code != http.StatusOK {
			t.Fatalf("%s's forward (id %q): HTTP %d %s", who, id, code, msg)
		}
	}
	// toSam is how many messages who has written to Sam.
	toSam := func(who string) (n int) {
		t.Helper()
		pair := helpers.GetGroupingId(w.people[who].String(), w.people["sam"].String())
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM chats WHERE created_by = $1 AND grp_id = $2`, w.people[who], pair).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(when, who string, want int) {
		t.Helper()
		if got := toSam(who); got != want {
			t.Errorf("%s: %d messages from %s to Sam, want %d", when, got, who, want)
		}
	}

	sent("maya", "tab-1-fwd-1", post)
	sent("maya", "tab-1-fwd-1", post)
	check("one forward sent twice with its id", "maya", 1)
	sent("maya", "tab-1-fwd-2", post)
	check("another id", "maya", 2)
	sent("jonas", "tab-1-fwd-1", post)
	check("the same id from someone else", "jonas", 1)
	sent("maya", "tab-1-fwd-1", chat(lunch))
	sent("maya", "tab-1-fwd-1", chat(lunch))
	check("the same id on another message, sent twice", "maya", 3)
	// Every message is its own forward: one keyed without its message
	// answered a second one's forward from the first's.
	sent("maya", "tab-1-fwd-1", chat(friday))
	check("the same id on a second direct message", "maya", 4)
	sent("maya", "tab-1-fwd-1", postOf(another))
	check("the same id on a second post", "maya", 5)
	// A post's id with no channel is never read, so it is not what the
	// forward is kept by: the message checked and forwarded is.
	stray := func(uuid string) map[string]any {
		return map[string]any{"fwd_chat_uuid": uuid, "fwd_post_uuid": source}
	}
	sent("maya", "tab-1-fwd-3", stray(lunch))
	sent("maya", "tab-1-fwd-3", stray(friday))
	check("the same id on two direct messages, each with a post's id and no channel", "maya", 7)
	sent("maya", "", post)
	sent("maya", "", post)
	check("two forwards with no id", "maya", 9)

	// One sent again while its first try is still going is told so (409), as a
	// message's send is, and writes nothing.
	ctx := context.Background()
	key := registry.SendOnce.Build(w.people["maya"].String(), "fwd:"+source, "tab-1-going-1")
	if err := redisInit.RedisClient.SetNX(ctx, key, "going", time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { redisInit.RedisClient.Del(ctx, key) })
	if code, msg := forward("maya", "tab-1-going-1", post); code != http.StatusConflict {
		t.Errorf("a forward whose first try is still going: HTTP %d %s, want 409", code, msg)
	}
	check("a forward whose first try is still going", "maya", 9)
}
