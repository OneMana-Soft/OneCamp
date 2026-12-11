//go:build integration
// +build integration

package integration_test

// A chat thread's follow choice is the one follow choice (store audit F5):
// what a person chose for a thread, from the thread's own menu or from
// /follows, is one row in resource_follows, read the same way by /follows,
// the Threads view, the thread's standing and who a reply tells.
//
// Run: go test -tags=integration ./tests/integration/ -run TestThreadFollowIsTheOneChoice -v

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	threadIndexBusiness "github.com/akashc777/OneCamp/business/ThreadIndex"
	conversationController "github.com/akashc777/OneCamp/controllers/Conversation"
	followController "github.com/akashc777/OneCamp/controllers/Follow"
	postController "github.com/akashc777/OneCamp/controllers/Post"

	postAdapter "github.com/akashc777/OneCamp/adapter/Post"
)

func TestThreadFollowIsTheOneChoice(t *testing.T) {
	w := newB25World(t)
	people := []string{"maya", "jonas", "sam"}
	for _, name := range people {
		if _, ok := w.people[name]; !ok {
			t.Skipf("the world has no %s", name)
		}
	}
	room, plan, notes, brief, draft := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	w.channel(t, room, "launch", false, "", people, nil, map[string]string{plan: "maya", notes: "maya", brief: "maya", draft: "maya"})
	if _, err := w.env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'launch', false)`, room); err != nil {
		t.Fatal(err)
	}
	for _, name := range people {
		if _, err := w.env.PG.Exec(`INSERT INTO users_channel_notification (user_id, channel_id, notification_type) VALUES ($1, $2, 'all')`, w.people[name], room); err != nil {
			t.Fatal(err)
		}
	}

	// followsOf is GET /follows for the thread: what name hears, and whether they chose it.
	followsOf := func(name string) (mode string, chosen bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/follows?resource_kind=thread&resource_uuid="+plan, nil)
		followController.GetFollow(rec, req.WithContext(w.as(t, name)))
		var out struct {
			Data struct {
				Mode   string `json:"mode"`
				Chosen bool   `json:"chosen"`
			} `json:"data"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("GET /follows for %s's thread choice: %d %s", name, rec.Code, rec.Body.String())
		}
		return out.Data.Mode, out.Data.Chosen
	}
	putFollowsOn := func(name, root, mode string) {
		t.Helper()
		code, data, msg := w.call(t, name, followController.SetFollow, http.MethodPut,
			map[string]string{"resource_kind": "thread", "resource_uuid": root, "mode": mode})
		if code != http.StatusOK {
			t.Fatalf("PUT /follows %s for %s: %d %s %s", mode, name, code, data, msg)
		}
	}
	putFollows := func(name, mode string) { t.Helper(); putFollowsOn(name, plan, mode) }
	// mineHas is whether name's Threads view lists the thread, with its choice there.
	mineHasRoot := func(name, root string) (bool, string, bool) {
		t.Helper()
		code, data, msg := w.call(t, name, conversationController.GetMyThreads, http.MethodGet, nil)
		var page threadsPage
		if code != http.StatusOK || json.Unmarshal(data, &page) != nil {
			t.Fatalf("%s's threads: %d %s %s", name, code, data, msg)
		}
		for _, th := range page.Threads {
			if th.Root == root {
				return true, th.Follow, th.Unread
			}
		}
		return false, "", false
	}
	mineHas := func(name string) (bool, string, bool) { return mineHasRoot(name, plan) }
	standingOf := func(name, root string) (bool, string) {
		t.Helper()
		code, data, _ := w.call(t, name, conversationController.GetThreadFollow, http.MethodGet, nil, "root", root)
		var st struct {
			Following bool   `json:"following"`
			Follow    string `json:"follow"`
		}
		if code != http.StatusOK || json.Unmarshal(data, &st) != nil {
			t.Fatalf("%s's standing: %d %s", name, code, data)
		}
		return st.Following, st.Follow
	}
	standing := func(name string) (bool, string) { t.Helper(); return standingOf(name, plan) }
	tellsOf := func(root string) (on, off []string) {
		t.Helper()
		on, off, err := threadIndexBusiness.Following(context.Background(), root)
		if err != nil {
			t.Fatal(err)
		}
		return on, off
	}
	tells := func() (on, off []string) { t.Helper(); return tellsOf(plan) }
	id := func(name string) string { return w.people[name].String() }

	// Jonas replies (auto, as a replier); Sam turns it on and Maya, its author, off.
	code, data, msg := w.call(t, "jonas", postController.CreateCommentInPost, http.MethodPost,
		postAdapter.InputCreateOrUpdateCommentToPost{PostUuid: plan, HTMLText: "<p>On it</p>"})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("Jonas replying: %d %s %s", code, data, msg)
	}
	eventually(t, "Jonas's thread", func() bool { has, _, _ := mineHas("jonas"); return has })
	for name, choice := range map[string]string{"sam": "on", "maya": "off"} {
		code, _, msg := w.call(t, name, conversationController.PutThreadFollow, http.MethodPut, map[string]string{"follow": choice}, "root", plan)
		if code != http.StatusOK {
			t.Fatalf("%s choosing %s: %d %s", name, choice, code, msg)
		}
	}

	t.Run("GET /follows reads each one's real choice", func(t *testing.T) {
		for _, c := range []struct {
			name, mode string
			chosen     bool
		}{{"sam", "all", true}, {"maya", "none", true}, {"jonas", "all", false}} {
			if mode, chosen := followsOf(c.name); mode != c.mode || chosen != c.chosen {
				t.Errorf("%s's thread follow: mode %q chosen %v, want %q %v", c.name, mode, chosen, c.mode, c.chosen)
			}
		}
	})

	t.Run("the thread's followers and each one's Threads view agree with it", func(t *testing.T) {
		on, off := tells()
		if !slices.Contains(on, id("sam")) || !slices.Contains(on, id("jonas")) || slices.Contains(on, id("maya")) || !slices.Contains(off, id("maya")) {
			t.Fatalf("who the thread tells: on %v off %v (want Sam and Jonas on, Maya off)", on, off)
		}
		for _, c := range []struct {
			name, follow string
			has          bool
		}{{"sam", "on", true}, {"jonas", "auto", true}, {"maya", "", false}} {
			if has, follow, _ := mineHas(c.name); has != c.has || follow != c.follow {
				t.Errorf("%s's Threads view: has %v follow %q, want %v %q", c.name, has, follow, c.has, c.follow)
			}
		}
		if following, follow := standing("maya"); following || follow != "off" {
			t.Errorf("Maya's standing: %v %q, want off", following, follow)
		}
	})

	t.Run("PUT /follows changes who the thread tells", func(t *testing.T) {
		putFollows("jonas", "none")
		putFollows("maya", "all")
		on, off := tells()
		if slices.Contains(on, id("jonas")) || !slices.Contains(off, id("jonas")) || !slices.Contains(on, id("maya")) {
			t.Fatalf("after PUT /follows: on %v off %v (want Jonas off, Maya on)", on, off)
		}
		if has, _, _ := mineHas("jonas"); has {
			t.Error("Jonas chose none through /follows, and his Threads view lists the thread")
		}
		if following, follow := standing("jonas"); following || follow != "off" {
			t.Errorf("Jonas's standing after none: %v %q, want off", following, follow)
		}
		if has, follow, _ := mineHas("maya"); !has || follow != "on" {
			t.Errorf("Maya chose all through /follows: has %v follow %q, want on", has, follow)
		}
		// Sam, who never took part in the notes thread, follows it through
		// /follows: it is in his Threads view, and the reply before is not new.
		code, data, msg := w.call(t, "jonas", postController.CreateCommentInPost, http.MethodPost,
			postAdapter.InputCreateOrUpdateCommentToPost{PostUuid: notes, HTMLText: "<p>Noted</p>"})
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("Jonas replying to the notes: %d %s %s", code, data, msg)
		}
		eventually(t, "Jonas's notes thread", func() bool { has, _, _ := mineHasRoot("jonas", notes); return has })
		code, data, msg = w.call(t, "sam", followController.SetFollow, http.MethodPut,
			map[string]string{"resource_kind": "thread", "resource_uuid": notes, "mode": "all"})
		if code != http.StatusOK {
			t.Fatalf("PUT /follows all for Sam on the notes: %d %s %s", code, data, msg)
		}
		if has, follow, unread := mineHasRoot("sam", notes); !has || follow != "on" || unread {
			t.Errorf("Sam, new to the notes thread, chose all: has %v follow %q unread %v (the reply before is not new to him)", has, follow, unread)
		}
		// Clearing Sam's choice brings back his default: a reader who never took part.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodDelete, "/follows?resource_kind=thread&resource_uuid="+plan, nil)
		followController.ClearFollow(rec, req.WithContext(w.as(t, "sam")))
		if rec.Code != http.StatusOK {
			t.Fatalf("DELETE /follows for Sam: %d %s", rec.Code, rec.Body.String())
		}
		if following, follow := standing("sam"); following || follow != "auto" {
			t.Errorf("Sam cleared his choice: %v %q, want auto and not following", following, follow)
		}
	})

	// "mentions" means what business/Follow says it means everywhere: replies
	// and mentions on what one takes part in, which for a thread is its auto
	// rule. Maya replies to her brief mentioning Jonas; Sam is a bystander.
	t.Run(`"mentions" on a thread follows it while taking part, as auto does`, func(t *testing.T) {
		mention := fmt.Sprintf(`<span data-type="mention" data-id="%s@%s">@jonas</span>`, w.people["jonas"], w.uids["jonas"])
		code, data, msg := w.call(t, "maya", postController.CreateCommentInPost, http.MethodPost,
			postAdapter.InputCreateOrUpdateCommentToPost{PostUuid: brief, HTMLText: "<p>" + mention + " can you check the brief?</p>"})
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("Maya replying to her brief: %d %s %s", code, data, msg)
		}
		eventually(t, "Jonas, mentioned in the brief, has it", func() bool { has, _, _ := mineHasRoot("jonas", brief); return has })
		if on, _ := tellsOf(brief); !slices.Contains(on, id("jonas")) {
			t.Errorf("Jonas, mentioned in the brief and on auto: on %v, want him in it", on)
		}
		putFollowsOn("maya", brief, "mentions")
		putFollowsOn("sam", brief, "mentions")
		on, off := tellsOf(brief)
		if !slices.Contains(on, id("maya")) || slices.Contains(off, id("maya")) {
			t.Errorf("Maya wrote the brief and chose mentions: on %v off %v, want her on", on, off)
		}
		if slices.Contains(on, id("sam")) || slices.Contains(off, id("sam")) {
			t.Errorf("Sam took no part in the brief and chose mentions: on %v off %v, want him in neither", on, off)
		}
		if has, follow, _ := mineHasRoot("maya", brief); !has || follow != "auto" {
			t.Errorf("Maya chose mentions on her brief: her Threads view has it %v, follow %q, want it listed as auto", has, follow)
		}
		if following, follow := standingOf("maya", brief); !following || follow != "auto" {
			t.Errorf("Maya's standing on her brief after mentions: %v %q, want auto and following", following, follow)
		}
		if has, _, _ := mineHasRoot("sam", brief); has {
			t.Error("Sam took no part in the brief and chose mentions, and his Threads view lists it")
		}
	})

	// Only someone who may read a thread sets its follow: business/Follow runs
	// the thread's rule before its joiner, so an outsider's PUT writes nothing.
	t.Run("PUT /follows on a thread one can't read is a 404 and writes nothing", func(t *testing.T) {
		side, secret := uuid.NewString(), uuid.NewString()
		w.channel(t, side, "side", true, "", []string{"maya", "jonas"}, nil, map[string]string{secret: "maya"})
		if _, err := w.env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'side', true)`, side); err != nil {
			t.Fatal(err)
		}
		code, data, msg := w.call(t, "sam", followController.SetFollow, http.MethodPut,
			map[string]string{"resource_kind": "thread", "resource_uuid": secret, "mode": "all"})
		if code != http.StatusNotFound {
			t.Errorf("Sam, outside the private side channel, PUT /follows all on its thread: %d %s %s, want 404", code, data, msg)
		}
		var joined, chose int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM thread_participants WHERE thread_id = $1 AND user_uuid = $2`, secret, w.people["sam"]).Scan(&joined); err != nil {
			t.Fatal(err)
		}
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM resource_follows WHERE user_uuid = $1 AND resource_kind = 'thread' AND resource_uuid = $2`, w.people["sam"], secret).Scan(&chose); err != nil {
			t.Fatal(err)
		}
		if joined != 0 || chose != 0 {
			t.Errorf("Sam can't read the side channel's thread, and his PUT /follows left %d thread_participants and %d resource_follows rows, want none", joined, chose)
		}
	})

	// A person's /follows join is theirs alone: nobody else's unread count
	// moves, even when it makes the thread a row (the draft has no reply).
	t.Run("PUT /follows on a thread leaves everyone else's unread count", func(t *testing.T) {
		unreadOf := func(name string) int {
			t.Helper()
			code, data, msg := w.call(t, name, conversationController.GetThreadsUnread, http.MethodGet, nil)
			var count struct {
				Unread int `json:"unread"`
			}
			if code != http.StatusOK || json.Unmarshal(data, &count) != nil {
				t.Fatalf("%s's unread count: %d %s %s", name, code, data, msg)
			}
			return count.Unread
		}
		maya, jonas := unreadOf("maya"), unreadOf("jonas")
		putFollowsOn("sam", draft, "all")
		if m, j := unreadOf("maya"), unreadOf("jonas"); m != maya || j != jonas {
			t.Errorf("Sam followed the draft through /follows: Maya's unread %d -> %d, Jonas's %d -> %d, want both unchanged", maya, m, jonas, j)
		}
	})
}
