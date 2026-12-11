//go:build integration
// +build integration

package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
)

// channelAsker asks the real router as someone, signed in by a session
// cookie; a handler that panics comes back as the router's 500.
func channelAsker(t *testing.T, people map[string]uuid.UUID) func(who, method, path, body string) (int, string) {
	t.Helper()
	routes := router.Routes()
	return func(who, method, path, body string) (int, string) {
		t.Helper()
		token, err := helpers.SignSessionToken(people[who].String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}
}

// seededChannel is a channel node a test writes: its privacy only when it
// has one, who besides Sam is in it, and whether it is archived.
type seededChannel struct {
	id       uuid.UUID
	private  *bool
	members  []string
	archived bool
}

// seedChannelPeople writes a user node for each of people (its uid key and
// name are the person's), and a node for each of channels (its uid key is its
// name), Sam its creator, member and manager.
func seedChannelPeople(t *testing.T, dg *integration.DgraphEnv, people map[string]uuid.UUID, channels map[string]seededChannel) {
	t.Helper()
	var nodes []map[string]any
	for who, id := range people {
		nodes = append(nodes, map[string]any{"uid": "_:" + who, "dgraph.type": "User", "user_uuid": id.String(), "user_name": who})
	}
	for name, c := range channels {
		in := []map[string]any{{"uid": "_:sam"}}
		for _, who := range c.members {
			in = append(in, map[string]any{"uid": "_:" + who})
		}
		deletedAt := "0001-01-01T00:00:00Z"
		if c.archived {
			deletedAt = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		}
		node := map[string]any{"uid": "_:" + name, "dgraph.type": "Channel", "ch_uuid": c.id.String(), "ch_name": name,
			"ch_created_at": time.Now().UTC().Format(time.RFC3339), "ch_deleted_at": deletedAt,
			"ch_created_by": map[string]any{"uid": "_:sam"}, "ch_moderators": []map[string]any{{"uid": "_:sam"}}, "ch_members": in}
		if c.private != nil {
			node["ch_private"] = *c.private
		}
		nodes = append(nodes, node)
	}
	dg.Mutate(t, nodes)
}

// A channel node with no ch_private (the app writes the flag on every channel
// it makes, so only a node written some other way lacks it) reads as a
// private one: its member gets it, and someone outside it gets what a private
// channel answers them, never a 500, whether reading it or marking it seen.
// Restoring one, archived, keeps it private.
func TestAChannelWithNoPrivacyFlagReadsAsAPrivateOne(t *testing.T) {
	env, dg := liveSessionStores(t)
	t.Setenv("CSRF_DISABLED", "true")
	people := livePeople(t, env, "sam", "lee")
	private := true
	channels := map[string]seededChannel{"loose": {id: uuid.New()}, "vault": {id: uuid.New(), private: &private},
		"attic": {id: uuid.New(), archived: true}}
	seedChannelPeople(t, dg, people, channels)
	if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private, created_by, deleted_at) VALUES ($1, 'attic', true, $2, NOW())`,
		channels["attic"].id, people["sam"]); err != nil {
		t.Fatal(err)
	}
	ask := channelAsker(t, people)
	info := func(who, channel string) (int, string) {
		return ask(who, http.MethodGet, "/ch/channelInfoWithMemberAdminFlag/"+channels[channel].id.String(), "")
	}
	seen := func(who, channel string) (int, string) {
		return ask(who, http.MethodPost, "/ch/markSeen/"+channels[channel].id.String(), "")
	}

	code, body := info("sam", "loose")
	var got struct {
		Info struct {
			Uuid string `json:"ch_uuid"`
		} `json:"channel_info"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	if code != http.StatusOK || got.Info.Uuid != channels["loose"].id.String() {
		t.Errorf("sam, in loose: %d %q, want 200 with the channel", code, got.Info.Uuid)
	}

	closedCode, closedBody := info("lee", "vault")
	if closedCode != http.StatusForbidden {
		t.Fatalf("lee, outside private vault: %d %s, want 403", closedCode, closedBody)
	}
	if code, body := info("lee", "loose"); code != closedCode || body != closedBody {
		t.Errorf("lee, outside loose: %d %s, want what a private channel answers: %d %s", code, body, closedCode, closedBody)
	}

	seenClosedCode, seenClosedBody := seen("lee", "vault")
	if seenClosedCode != http.StatusForbidden {
		t.Fatalf("lee marks private vault seen: %d %s, want 403", seenClosedCode, seenClosedBody)
	}
	if code, body := seen("lee", "loose"); code != seenClosedCode || body != seenClosedBody {
		t.Errorf("lee marks loose seen: %d %s, want what a private channel answers: %d %s", code, body, seenClosedCode, seenClosedBody)
	}

	attic := channels["attic"].id.String()
	if code, body := ask("sam", http.MethodPost, "/ch/restore", `{"channel_uuid":"`+attic+`"}`); code != http.StatusOK {
		t.Fatalf("sam, attic's manager, restores it: %d %s, want 200", code, body)
	}
	var restored struct {
		C []struct {
			Private *bool `json:"ch_private"`
		} `json:"c"`
	}
	raw := dg.Query(t, `{ c(func: eq(ch_uuid, "`+attic+`")) { ch_private } }`)
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	if len(restored.C) != 1 || restored.C[0].Private == nil || !*restored.C[0].Private {
		t.Errorf("attic, restored: %s, want one node, private", raw)
	}
}

// Making someone a channel's manager names the channel by the body's
// channel_id, in any spelling of it (upper case, braces): they become a
// manager of that channel, and no other node is written. A request with no
// channel id, with the id under another key or with something that isn't an
// id is a bad request; an id of no channel is answered as a channel closed to
// the asker (V-1163). Neither changes anything.
func TestAModeratorIsAddedToTheChannelItsIdNames(t *testing.T) {
	env, dg := liveSessionStores(t)
	t.Setenv("CSRF_DISABLED", "true")
	people := livePeople(t, env, "sam", "lee", "kim")
	open, roomID := false, uuid.New()
	seedChannelPeople(t, dg, people, map[string]seededChannel{"room": {id: roomID, private: &open, members: []string{"lee", "kim"}}})
	ask := channelAsker(t, people)
	room := roomID.String()
	body := func(channelID, who string) string {
		return `{"channel_id":"` + channelID + `","user_id":"` + people[who].String() + `"}`
	}
	add := func(body string) (int, string) { return ask("sam", http.MethodPost, "/ch/addModerator", body) }
	manages := func(who string) bool {
		var got struct {
			C []struct {
				Mods []struct {
					Name string `json:"user_name"`
				} `json:"ch_moderators"`
			} `json:"c"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ c(func: eq(ch_uuid, "`+room+`")) { ch_moderators { user_name } } }`), &got); err != nil {
			t.Fatal(err)
		}
		for _, c := range got.C {
			for _, m := range c.Mods {
				if m.Name == who {
					return true
				}
			}
		}
		return false
	}
	channelNodes := func() int {
		var got struct {
			N []struct {
				Count int `json:"count"`
			} `json:"n"`
		}
		if err := json.Unmarshal(dg.Query(t, `{ n(func: type(Channel)) { count(uid) } }`), &got); err != nil || len(got.N) != 1 {
			t.Fatalf("count the channel nodes: %+v %v", got, err)
		}
		return got.N[0].Count
	}
	nodes := channelNodes()

	if code, answer := add(body(uuid.NewString(), "lee")); code != http.StatusForbidden {
		t.Errorf("a channel there isn't: %d %s, want 403", code, answer)
	}
	for _, c := range []struct{ name, body string }{
		{"no channel id", `{"user_id":"` + people["lee"].String() + `"}`},
		{"an empty channel id", body("", "lee")},
		{"the id under another key", `{"channel_uuid":"` + room + `","user_id":"` + people["lee"].String() + `"}`},
		{"a channel id that isn't one", body("room", "lee")},
	} {
		if code, answer := add(c.body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", c.name, code, answer)
		}
	}
	if manages("lee") || channelNodes() != nodes {
		t.Errorf("after requests that named no channel: Lee manages room %v, %d channel nodes, want false, %d", manages("lee"), channelNodes(), nodes)
	}

	for _, c := range []struct{ spelling, who string }{
		{strings.ToUpper(room), "lee"},
		{"{" + room + "}", "kim"},
	} {
		if code, answer := add(body(c.spelling, c.who)); code != http.StatusOK || !manages(c.who) {
			t.Errorf("naming room as %s: %d %s, %s a manager %v, want 200 and a manager", c.spelling, code, answer, c.who, manages(c.who))
		}
	}
	if n := channelNodes(); n != nodes {
		t.Errorf("after naming room in other spellings: %d channel nodes, want %d", n, nodes)
	}
}
