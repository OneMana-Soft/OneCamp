//go:build integration
// +build integration

package integration_test

// Conversation tabs (chat B16), against real Postgres 12, Redis and Dgraph,
// through the handlers the app calls.
//
// Whoever may pin a message in a channel pins a doc, whiteboard, table or
// link beside its messages, once, and only something they can open; every
// reader sees it, and a reader who can't open the item gets a locked tab
// that names neither the item nor the tab's own name. The adder and the
// channel's managers rename and remove a tab, others are refused in words;
// whoever may add reorders. Adding and removing leave a line naming no
// item. A non-member is refused; a channel holds 20 tabs, also against two
// adds at once.
//
// Run: go test -tags=integration ./tests/integration/ -run TestConversationTabs -v

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	conversationController "github.com/akashc777/OneCamp/controllers/Conversation"
	conversationDomain "github.com/akashc777/OneCamp/domain/Conversation"
	// The table's entity reader registers from business/DataTable's init.
	_ "github.com/akashc777/OneCamp/business/DataTable"
)

type tabSeen struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Item      string `json:"item_id"`
	Title     string `json:"title"`
	Label     string `json:"label"`
	URL       string `json:"url"`
	Locked    bool   `json:"locked"`
	CanChange bool   `json:"can_change"`
}

type tabsSeen struct {
	Tabs   []tabSeen `json:"tabs"`
	CanAdd bool      `json:"can_add"`
	Max    int       `json:"max"`
}

func TestConversationTabs(t *testing.T) {
	w := newB25World(t)
	launch, ops, news := uuid.NewString(), uuid.NewString(), uuid.NewString()
	w.channel(t, launch, "launch", true, "", []string{"maya", "jonas"}, nil, nil)
	w.channel(t, ops, "ops", true, "", []string{"maya", "jonas"}, []string{"jonas"}, nil)
	w.channel(t, news, "news", false, "admins_only", []string{"maya", "jonas"}, []string{"maya"}, nil)

	salaries, handbook, retro, budget := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	user := func(n string) map[string]any { return map[string]any{"uid": w.uids[n]} }
	w.dg.Mutate(t, []map[string]any{
		{"dgraph.type": "Doc", "doc_uuid": salaries, "doc_title": "Salaries", "doc_private": true, "doc_deleted_at": liveAt, "doc_created_by": user("maya")},
		{"dgraph.type": "Doc", "doc_uuid": handbook, "doc_title": "Handbook", "doc_private": false, "doc_deleted_at": liveAt, "doc_created_by": user("maya")},
		{"dgraph.type": "Board", "board_uuid": retro, "board_title": "Retro", "board_private": false, "board_deleted_at": liveAt, "board_created_by": user("jonas")},
	})
	if _, err := w.env.PG.Exec(`INSERT INTO data_tables (id, name, visibility, created_by) VALUES ($1, 'Launch budget', 'private', $2)`, budget, w.people["maya"]); err != nil {
		t.Fatal(err)
	}

	at := func(id string, tab ...string) []string {
		p := []string{"kind", "channel", "id", id}
		if len(tab) > 0 {
			p = append(p, "tab", tab[0])
		}
		return p
	}
	read := func(t *testing.T, code int, data json.RawMessage, msg string) tabsSeen {
		t.Helper()
		var out tabsSeen
		if code != http.StatusOK || json.Unmarshal(data, &out) != nil {
			t.Fatalf("answered %d %s %s", code, data, msg)
		}
		return out
	}
	list := func(t *testing.T, name, id string) (tabsSeen, string) {
		t.Helper()
		code, data, msg := w.call(t, name, conversationController.GetTabs, http.MethodGet, nil, at(id)...)
		return read(t, code, data, msg), string(data)
	}
	add := func(name, id string, body map[string]string) (int, json.RawMessage, string) {
		return w.call(t, name, conversationController.AddTab, http.MethodPost, body, at(id)...)
	}
	addOK := func(t *testing.T, name, id string, body map[string]string) tabsSeen {
		t.Helper()
		code, data, msg := add(name, id, body)
		return read(t, code, data, msg)
	}
	callOK := func(t *testing.T, name string, h http.HandlerFunc, method string, body any, params []string) tabsSeen {
		t.Helper()
		code, data, msg := w.call(t, name, h, method, body, params...)
		return read(t, code, data, msg)
	}
	find := func(seen tabsSeen, item string) tabSeen {
		for _, tab := range seen.Tabs {
			if tab.Item == item || (item != "" && tab.URL == item) {
				return tab
			}
		}
		return tabSeen{}
	}
	lines := func(t *testing.T, id string) []string {
		t.Helper()
		var got struct {
			C []struct {
				P []struct {
					Text   string `json:"post_text"`
					System string `json:"post_system"`
				} `json:"p"`
			} `json:"c"`
		}
		q := `{ c(func: eq(ch_uuid, "` + id + `")) { p: ch_posts @filter(eq(post_kind, "system")) { post_text post_system } } }`
		if err := json.Unmarshal(w.dg.Query(t, q), &got); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range got.C {
			for _, p := range c.P {
				out = append(out, p.Text+" "+p.System)
			}
		}
		return out
	}

	t.Run("a member pins what they can open, and every reader sees it", func(t *testing.T) {
		seen := addOK(t, "maya", launch, map[string]string{"kind": "doc", "item_id": handbook})
		tab := find(seen, handbook)
		if tab.Title != "Handbook" || !tab.CanChange || !seen.CanAdd || seen.Max != 20 {
			t.Fatalf("maya sees %+v (%+v)", tab, seen)
		}
		again := addOK(t, "maya", launch, map[string]string{"kind": "doc", "item_id": strings.ToUpper(handbook)})
		if len(again.Tabs) != 1 {
			t.Fatalf("the same doc again is still one tab: %+v", again.Tabs)
		}
		jonas, _ := list(t, "jonas", launch)
		if got := find(jonas, handbook); got.Title != "Handbook" || got.Locked || got.CanChange {
			t.Fatalf("jonas sees %+v: the title, and not his to change", got)
		}
		ls := lines(t, launch)
		if len(ls) != 1 || !strings.Contains(ls[0], "added a doc as a tab.") || !strings.Contains(ls[0], `"tab.added"`) || strings.Contains(ls[0], "Handbook") {
			t.Fatalf("lines %v: one, naming no item", ls)
		}
	})

	t.Run("a member who can't open the item gets a locked tab with no title", func(t *testing.T) {
		seen := addOK(t, "maya", launch, map[string]string{"kind": "doc", "item_id": salaries, "label": "Pay bands 2027"})
		addOK(t, "maya", launch, map[string]string{"kind": "table", "item_id": budget})
		if got := find(seen, salaries); got.Title != "Pay bands 2027" {
			t.Fatalf("maya sees her own name for it: %+v", got)
		}
		mine, _ := list(t, "maya", launch)
		if got := find(mine, budget); got.Title != "Launch budget" || got.Kind != "table" {
			t.Fatalf("maya sees her table: %+v", got)
		}
		jonas, raw := list(t, "jonas", launch)
		for _, item := range []string{salaries, budget} {
			got := find(jonas, item)
			if !got.Locked || got.Title != "" || got.Label != "" {
				t.Fatalf("jonas sees %+v: locked, with neither title nor name", got)
			}
		}
		for _, secret := range []string{"Salaries", "Pay bands", "Launch budget"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("the server sent jonas %q: %s", secret, raw)
			}
		}
	})

	t.Run("nobody pins what they can't open, or where they can't pin", func(t *testing.T) {
		if code, _, msg := add("jonas", launch, map[string]string{"kind": "doc", "item_id": salaries}); code != http.StatusNotFound || msg == "" {
			t.Fatalf("jonas pinning a doc he can't open: %d %q", code, msg)
		}
		if code, _, msg := add("jonas", news, map[string]string{"kind": "link", "url": "https://example.com"}); code != http.StatusForbidden || !strings.Contains(msg, "channel managers") {
			t.Fatalf("an announcement channel's member: %d %q", code, msg)
		}
		if code, _, _ := add("sam", launch, map[string]string{"kind": "link", "url": "https://example.com"}); code != http.StatusNotFound {
			t.Fatalf("a non-member adding: %d", code)
		}
		if code, _, _ := w.call(t, "sam", conversationController.GetTabs, http.MethodGet, nil, at(launch)...); code != http.StatusNotFound {
			t.Fatalf("a non-member reading a private channel's tabs: %d", code)
		}
	})

	t.Run("the adder and the managers rename and remove; whoever may add reorders", func(t *testing.T) {
		mine, _ := list(t, "maya", launch)
		hb := find(mine, handbook)
		if code, _, msg := w.call(t, "jonas", conversationController.RenameTab, http.MethodPatch, map[string]string{"label": "Mine now"}, at(launch, hb.ID)...); code != http.StatusForbidden || msg == "" {
			t.Fatalf("jonas renaming maya's tab: %d %q", code, msg)
		}
		if code, _, _ := w.call(t, "jonas", conversationController.RemoveTab, http.MethodDelete, nil, at(launch, hb.ID)...); code != http.StatusForbidden {
			t.Fatalf("jonas removing maya's tab: %d", code)
		}
		seen := addOK(t, "jonas", launch, map[string]string{"kind": "board", "item_id": retro})
		rt := find(seen, retro)
		seen = callOK(t, "jonas", conversationController.RenameTab, http.MethodPatch, map[string]string{"label": "Retro, Dec"}, at(launch, rt.ID))
		if got := find(seen, retro); got.Title != "Retro, Dec" || !got.CanChange {
			t.Fatalf("jonas renames his own: %+v", got)
		}
		seen = callOK(t, "jonas", conversationController.OrderTabs, http.MethodPost, map[string][]string{"ids": {rt.ID, hb.ID}}, at(launch))
		if len(seen.Tabs) != 4 || seen.Tabs[0].ID != rt.ID || seen.Tabs[1].ID != hb.ID {
			t.Fatalf("reordered: %+v", seen.Tabs)
		}
		if code, _, _ := w.call(t, "maya", conversationController.RenameTab, http.MethodPatch, map[string]string{"label": "x"}, at(ops, rt.ID)...); code != http.StatusNotFound {
			t.Fatalf("a tab named through another channel: %d", code)
		}

		opsTabs := addOK(t, "maya", ops, map[string]string{"kind": "doc", "item_id": handbook})
		mayas := find(opsTabs, handbook)
		left := callOK(t, "jonas", conversationController.RemoveTab, http.MethodDelete, nil, at(ops, mayas.ID))
		if len(left.Tabs) != 0 {
			t.Fatalf("a manager removes anyone's tab: %+v", left.Tabs)
		}
		ls := lines(t, ops)
		if len(ls) != 2 || !strings.Contains(strings.Join(ls, "|"), "removed a doc from the tabs.") {
			t.Fatalf("ops lines %v", ls)
		}
		seen = callOK(t, "maya", conversationController.RemoveTab, http.MethodDelete, nil, at(launch, hb.ID))
		if find(seen, handbook).ID != "" || len(seen.Tabs) != 3 {
			t.Fatalf("maya removes her own: %+v", seen.Tabs)
		}
	})

	t.Run("a channel holds 20 tabs", func(t *testing.T) {
		seen, _ := list(t, "maya", launch)
		for i := len(seen.Tabs); i < 20; i++ {
			addOK(t, "maya", launch, map[string]string{"kind": "link", "url": "https://example.com/" + uuid.NewString()})
		}
		code, _, msg := add("maya", launch, map[string]string{"kind": "link", "url": "https://example.com/one-more"})
		if code != http.StatusConflict || !strings.Contains(msg, "20 tabs") {
			t.Fatalf("the 21st: %d %q", code, msg)
		}
		if full, _ := list(t, "maya", launch); len(full.Tabs) != 20 {
			t.Fatalf("holds %d", len(full.Tabs))
		}
	})

	// Two adds whose reads both find 19 tabs, held so: each change's decide
	// waits (on its first run only) until the other has read too, so both
	// writes go in after both reads, which two requests at once only
	// sometimes do. The later commit has to be aborted and run again, find
	// 20 and be refused; the business layer's refusal there is its 409.
	t.Run("two adds at once when it holds 19: one lands, the other finds 20 and is refused", func(t *testing.T) {
		race := uuid.NewString()
		w.channel(t, race, "race", true, "", []string{"maya", "jonas"}, nil, nil)
		for i := 0; i < 19; i++ {
			addOK(t, "maya", race, map[string]string{"kind": "link", "url": "https://example.com/" + uuid.NewString()})
		}
		full := errors.New("full")
		var read atomic.Int32
		both := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, who := range []string{"maya", "jonas"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				nt := conversationDomain.NewTab{Kind: conversationDomain.TabLink, URL: "https://example.com/race-" + who}
				first := true
				_, errs[i] = conversationDomain.Change(t.Context(), "channel", race, &nt, func(h conversationDomain.Held) (conversationDomain.Write, error) {
					if first {
						first = false
						if read.Add(1) == 2 {
							close(both)
						}
						select {
						case <-both:
						case <-time.After(30 * time.Second):
						}
					}
					if len(h.Tabs) >= 20 {
						return conversationDomain.Write{}, full
					}
					return conversationDomain.Write{Add: &nt, By: w.uids[who], At: time.Now()}, nil
				})
			}()
		}
		wg.Wait()
		landed, refused := 0, 0
		for _, err := range errs {
			switch {
			case err == nil:
				landed++
			case errors.Is(err, full):
				refused++
			default:
				t.Fatalf("a change failed: %v", err)
			}
		}
		held, _ := list(t, "maya", race)
		if landed != 1 || refused != 1 || len(held.Tabs) != 20 {
			t.Fatalf("two adds at once at 19: %d landed, %d refused, %d held; want 1, 1, 20", landed, refused, len(held.Tabs))
		}
	})
}
