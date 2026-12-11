//go:build integration
// +build integration

package integration_test

// A person's sidebar sections (slack-02 B1) are theirs alone. They make,
// rename, reorder, fold and delete them; they file their own channels and DMs
// into them, into Starred, and back; nobody else's section and no
// conversation they aren't in can be named in a write; the sidebar's one
// read carries the sections with what each holds, and the External rule's
// channels; and 500 conversations in 50 sections load in that one read.
//
// Run: go test -tags=integration ./tests/integration/ -run '^TestChatSections' -v

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/business/Tree/position"
	chatSectionController "github.com/akashc777/OneCamp/controllers/ChatSection"
	userController "github.com/akashc777/OneCamp/controllers/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

type sectionsWorld struct {
	t    *testing.T
	ctx  context.Context
	env  *integration.Env
	dg   *integration.DgraphEnv
	ids  map[string]uuid.UUID
	uids map[string]string
}

func newSectionsWorld(t *testing.T) *sectionsWorld {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	integration.SetupLiveKit(t)
	dg := integration.SetupDgraph(t)
	return &sectionsWorld{t: t, ctx: ctx, env: env, dg: dg, ids: map[string]uuid.UUID{}, uids: map[string]string{}}
}

// people writes each person to Postgres and returns their graph nodes, to
// write with the rest of the world.
func (w *sectionsWorld) person(name string, extra map[string]any) map[string]any {
	w.t.Helper()
	w.ids[name] = uuid.New()
	if _, err := w.env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, $2, $3, $4, NOW(), NOW())`,
		w.ids[name], name+"@example.test", name, name); err != nil {
		w.t.Fatal(err)
	}
	n := map[string]any{"uid": "_:" + name, "dgraph.type": "User", "user_uuid": w.ids[name].String(), "user_name": name,
		"user_full_name": name, "user_email_id": name + "@example.test", "user_deleted_at": "0001-01-01T00:00:00Z"}
	for k, v := range extra {
		n[k] = v
	}
	return n
}

func sectionRefs(keys ...string) []map[string]any {
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]any{"uid": "_:" + k})
	}
	return out
}

func (w *sectionsWorld) write(nodes []map[string]any) {
	w.t.Helper()
	for k, v := range w.dg.Mutate(w.t, nodes) {
		w.uids[k] = v
	}
}

// call runs h as who with body and the section in the path.
func (w *sectionsWorld) call(who string, h http.HandlerFunc, section string, body any) (int, string) {
	w.t.Helper()
	info := userModels.UserInfo{}
	info.UserPostgresInfo.Id = w.ids[who]
	info.UserPostgresInfo.EmailID = who + "@example.test"
	info.UserDgraphInfo = dgraphStruct.DgraphUser{Uid: w.uids[who], Uuid: w.ids[who].String()}
	rc := chi.NewRouteContext()
	rc.URLParams.Add("section_uuid", section)
	c := context.WithValue(context.WithValue(w.ctx, helpers.UserInfoContextKey, info), chi.RouteCtxKey, rc)
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)).WithContext(c))
	return rec.Code, rec.Body.String()
}

// create makes a section as who and returns its uuid.
func (w *sectionsWorld) create(who string, body map[string]any) string {
	w.t.Helper()
	code, out := w.call(who, chatSectionController.Create, "", body)
	var got struct {
		Data dgraphStruct.DgraphChatSection `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(out), &got) != nil || got.Data.Uuid == "" {
		w.t.Fatalf("%s making %v: %d %.300s", who, body, code, out)
	}
	return got.Data.Uuid
}

type sidebarAnswer struct {
	Data struct {
		Channels []struct {
			UUID        string `json:"ch_uuid"`
			HasExternal bool   `json:"has_external"`
		} `json:"user_channels"`
		Favs []struct {
			UUID string `json:"ch_uuid"`
		} `json:"user_fav_channels"`
		DMs []struct {
			GroupingID   string `json:"dm_grouping_id"`
			Participants []struct {
				UUID       string `json:"user_uuid"`
				IsExternal bool   `json:"is_external"`
			} `json:"dm_participants"`
		} `json:"user_dms"`
		Sections []dgraphStruct.DgraphChatSection `json:"chat_sections"`
	} `json:"data"`
}

func (w *sectionsWorld) sidebar(who string) sidebarAnswer {
	w.t.Helper()
	code, out := w.call(who, userController.GetDgraphUserInfoByUUIDForSidebarNav, "", nil)
	var a sidebarAnswer
	if code != http.StatusOK || json.Unmarshal([]byte(out), &a) != nil {
		w.t.Fatalf("%s's sidebar: %d %.300s", who, code, out)
	}
	return a
}

func sectionNames(a sidebarAnswer) []string {
	var out []string
	for _, s := range a.Data.Sections {
		name := s.Name
		if s.Rule != "" {
			name = "[" + s.Rule + "]"
		}
		out = append(out, name)
	}
	return out
}

func sectionByID(a sidebarAnswer, id string) *dgraphStruct.DgraphChatSection {
	for i := range a.Data.Sections {
		if a.Data.Sections[i].Uuid == id {
			return &a.Data.Sections[i]
		}
	}
	return nil
}

func TestChatSectionsAreTheirOwnersAlone(t *testing.T) {
	w := newSectionsWorld(t)
	general, secret, shared, archived := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	anaBen, benBot, anaGuest := "dm-ana-ben-"+uuid.NewString()[:8], "dm-ben-bot-"+uuid.NewString()[:8], "grp-ana-guest-"+uuid.NewString()[:8]
	nodes := []map[string]any{
		w.person("ana", map[string]any{"user_channels": sectionRefs("general", "shared", "archived"), "user_dms": sectionRefs("anaben", "anaguest")}),
		w.person("ben", map[string]any{"user_channels": sectionRefs("general", "secret"), "user_dms": sectionRefs("anaben", "benbot")}),
		w.person("guest", map[string]any{"is_external": true, "user_channels": sectionRefs("shared"), "user_dms": sectionRefs("anaguest")}),
		w.person("bot", map[string]any{"is_bot": true, "is_external": true, "user_channels": sectionRefs("general"), "user_dms": sectionRefs("benbot")}),
		{"uid": "_:general", "dgraph.type": "Channel", "ch_uuid": general, "ch_name": "general", "ch_members": sectionRefs("ana", "ben", "bot"), "ch_deleted_at": "0001-01-01T00:00:00Z"},
		{"uid": "_:secret", "dgraph.type": "Channel", "ch_uuid": secret, "ch_name": "secret", "ch_private": true, "ch_members": sectionRefs("ben"), "ch_deleted_at": "0001-01-01T00:00:00Z"},
		{"uid": "_:shared", "dgraph.type": "Channel", "ch_uuid": shared, "ch_name": "shared", "ch_members": sectionRefs("ana", "guest"), "ch_deleted_at": "0001-01-01T00:00:00Z"},
		{"uid": "_:archived", "dgraph.type": "Channel", "ch_uuid": archived, "ch_name": "old", "ch_members": sectionRefs("ana"), "ch_deleted_at": time.Now().UTC().Format(time.RFC3339)},
		{"uid": "_:anaben", "dgraph.type": "Dm", "dm_grouping_id": anaBen, "dm_participants": sectionRefs("ana", "ben")},
		{"uid": "_:benbot", "dgraph.type": "Dm", "dm_grouping_id": benBot, "dm_participants": sectionRefs("ben", "bot")},
		{"uid": "_:anaguest", "dgraph.type": "Dm", "dm_grouping_id": anaGuest, "dm_name": "with guest", "dm_participants": sectionRefs("ana", "ben", "guest")},
	}
	w.write(nodes)

	// ana makes two sections; they come back in the order made.
	clients := w.create("ana", map[string]any{"name": "  Clients  "})
	later := w.create("ana", map[string]any{"name": "Later"})
	if got := fmt.Sprint(sectionNames(w.sidebar("ana"))); got != "[Clients Later]" {
		t.Fatalf("ana's sections after making two: %s", got)
	}
	// A name is needed, and isn't a novel.
	for _, bad := range []map[string]any{{"name": "   "}, {"name": string(bytes.Repeat([]byte("x"), 81))}, {"rule": "everything"}} {
		if code, out := w.call("ana", chatSectionController.Create, "", bad); code != http.StatusBadRequest {
			t.Errorf("making %v: %d %.200s, want 400", bad, code, out)
		}
	}

	// Rename, reorder (Later first, then after Clients again), fold.
	if code, out := w.call("ana", chatSectionController.Update, clients, map[string]any{"name": "Clients A-Z"}); code != http.StatusOK {
		t.Fatalf("renaming: %d %s", code, out)
	}
	if code, out := w.call("ana", chatSectionController.Update, later, map[string]any{"after": ""}); code != http.StatusOK {
		t.Fatalf("moving Later first: %d %s", code, out)
	}
	if got := fmt.Sprint(sectionNames(w.sidebar("ana"))); got != "[Later Clients A-Z]" {
		t.Fatalf("after moving Later first: %s", got)
	}
	if code, out := w.call("ana", chatSectionController.Update, later, map[string]any{"after": clients, "collapsed": true}); code != http.StatusOK {
		t.Fatalf("moving Later after Clients and folding it: %d %s", code, out)
	}
	a := w.sidebar("ana")
	if got := fmt.Sprint(sectionNames(a)); got != "[Clients A-Z Later]" {
		t.Fatalf("after moving Later back: %s", got)
	}
	if s := sectionByID(a, later); s == nil || !s.Collapsed {
		t.Errorf("Later isn't folded: %+v", s)
	}

	// ana files general and her DM with ben into Clients; general again into
	// Later moves it (one place at a time).
	move := func(who, kind, id, to string) (int, string) {
		return w.call(who, chatSectionController.Move, "", map[string]any{"kind": kind, "id": id, "to": to})
	}
	for _, m := range [][3]string{{"channel", general, clients}, {"dm", anaBen, clients}, {"channel", shared, clients}} {
		if code, out := move("ana", m[0], m[1], m[2]); code != http.StatusOK {
			t.Fatalf("ana filing %v: %d %s", m, code, out)
		}
	}
	if code, out := move("ana", "channel", general, later); code != http.StatusOK {
		t.Fatalf("ana moving general to Later: %d %s", code, out)
	}
	a = w.sidebar("ana")
	if c := sectionByID(a, clients); c == nil || len(c.Channels) != 1 || c.Channels[0].Uuid != shared || len(c.DMs) != 1 || c.DMs[0].GroupingId != anaBen {
		t.Errorf("Clients holds %+v, want shared and the DM with ben", c)
	}
	if l := sectionByID(a, later); l == nil || len(l.Channels) != 1 || l.Channels[0].Uuid != general {
		t.Errorf("Later holds %+v, want general alone", l)
	}

	// Starred is a place like any: general to Starred stars it and takes it
	// out of Later; back to a section unstars it.
	if code, out := move("ana", "channel", general, "starred"); code != http.StatusOK {
		t.Fatalf("starring general: %d %s", code, out)
	}
	a = w.sidebar("ana")
	if len(a.Data.Favs) != 1 || a.Data.Favs[0].UUID != general {
		t.Errorf("ana's stars after moving general to Starred: %+v", a.Data.Favs)
	}
	if l := sectionByID(a, later); l == nil || len(l.Channels) != 0 {
		t.Errorf("Later still holds %+v after general went to Starred", l)
	}
	if code, out := move("ana", "dm", anaBen, "starred"); code != http.StatusBadRequest {
		t.Errorf("starring a DM: %d %s, want 400", code, out)
	}
	if code, out := move("ana", "channel", general, clients); code != http.StatusOK {
		t.Fatalf("general back to Clients: %d %s", code, out)
	}
	if a = w.sidebar("ana"); len(a.Data.Favs) != 0 {
		t.Errorf("general is still starred after moving to Clients: %+v", a.Data.Favs)
	}

	// Nobody else's section: ben can't rename, move, delete or file into it,
	// and ana's sections never show in his sidebar.
	if code, out := w.call("ben", chatSectionController.Update, clients, map[string]any{"name": "mine now"}); code != http.StatusNotFound {
		t.Errorf("ben renaming ana's section: %d %s, want 404", code, out)
	}
	if code, out := w.call("ben", chatSectionController.Update, clients, map[string]any{"collapsed": true}); code != http.StatusNotFound {
		t.Errorf("ben folding ana's section: %d %s, want 404", code, out)
	}
	if code, out := w.call("ben", chatSectionController.Delete, clients, nil); code != http.StatusNotFound {
		t.Errorf("ben deleting ana's section: %d %s, want 404", code, out)
	}
	if code, out := move("ben", "channel", general, clients); code != http.StatusNotFound {
		t.Errorf("ben filing into ana's section: %d %s, want 404", code, out)
	}
	if b := w.sidebar("ben"); len(b.Data.Sections) != 0 {
		t.Errorf("ben's sidebar carries sections: %+v", b.Data.Sections)
	}
	if a = w.sidebar("ana"); sectionByID(a, clients) == nil || sectionByID(a, clients).Name != "Clients A-Z" {
		t.Errorf("ana's Clients changed under ben: %+v", sectionByID(a, clients))
	}

	// No conversation she isn't in: ben's private channel, ben's DM with the
	// bot, an archived channel, one that doesn't exist.
	for _, m := range [][2]string{{"channel", secret}, {"dm", benBot}, {"channel", archived}, {"channel", uuid.NewString()}, {"dm", "nope"}} {
		if code, out := move("ana", m[0], m[1], clients); code != http.StatusNotFound {
			t.Errorf("ana filing %v: %d %s, want 404", m, code, out)
		}
	}
	// A rule section takes no filing.
	unread := w.create("ana", map[string]any{"rule": "unread"})
	if again := w.create("ana", map[string]any{"rule": "unread"}); again != unread {
		t.Errorf("asking for Unread twice made two: %s, %s", unread, again)
	}
	if code, out := move("ana", "channel", general, unread); code != http.StatusBadRequest {
		t.Errorf("filing into Unread: %d %s, want 400", code, out)
	}
	if code, out := w.call("ana", chatSectionController.Update, unread, map[string]any{"name": "x"}); code != http.StatusBadRequest {
		t.Errorf("renaming Unread: %d %s, want 400", code, out)
	}
	if code, out := w.call("ana", chatSectionController.Update, unread, map[string]any{"only_here": true}); code != http.StatusOK {
		t.Errorf("Unread only here: %d %s", code, out)
	}
	if code, out := w.call("ana", chatSectionController.Update, clients, map[string]any{"only_here": true}); code != http.StatusBadRequest {
		t.Errorf("a custom section only here: %d %s, want 400", code, out)
	}

	// External: shared has a guest; general's only outsider is a bot, which
	// goes to Agents, not External. The group with the guest says who is
	// external.
	for _, ch := range w.sidebar("ana").Data.Channels {
		if ch.HasExternal {
			t.Errorf("channel %s marked external before External is on", ch.UUID)
		}
	}
	w.create("ana", map[string]any{"rule": "external"})
	a = w.sidebar("ana")
	for _, ch := range a.Data.Channels {
		if want := ch.UUID == shared; ch.HasExternal != want {
			t.Errorf("channel %s has_external %v, want %v", ch.UUID, ch.HasExternal, want)
		}
	}
	sawGuest := false
	for _, dm := range a.Data.DMs {
		for _, p := range dm.Participants {
			sawGuest = sawGuest || (dm.GroupingID == anaGuest && p.UUID == w.ids["guest"].String() && p.IsExternal)
		}
	}
	if !sawGuest {
		t.Errorf("the group with the guest doesn't say the guest is external: %+v", a.Data.DMs)
	}

	// Deleting Clients puts its conversations back: no live section holds
	// them, and the section is gone from the sidebar.
	if code, out := w.call("ana", chatSectionController.Delete, clients, nil); code != http.StatusOK {
		t.Fatalf("deleting Clients: %d %s", code, out)
	}
	a = w.sidebar("ana")
	if sectionByID(a, clients) != nil {
		t.Errorf("Clients is still in the sidebar after its delete")
	}
	for _, s := range a.Data.Sections {
		if len(s.Channels)+len(s.DMs) > 0 {
			t.Errorf("section %q still holds conversations after Clients went: %+v", s.Name, s)
		}
	}
	if code, out := w.call("ana", chatSectionController.Update, clients, map[string]any{"name": "back"}); code != http.StatusNotFound {
		t.Errorf("renaming a deleted section: %d %s, want 404", code, out)
	}
	// The node is kept, stamped (every delete is soft).
	raw := w.dg.Query(t, `{ s(func: eq(chat_section_uuid, "`+clients+`")) { chat_section_deleted_at } }`)
	if !bytes.Contains(raw, []byte("chat_section_deleted_at")) || bytes.Contains(raw, []byte("0001-01-01")) {
		t.Errorf("the deleted section's node: %s, want it kept with a deletion time", raw)
	}
}

// 500 conversations in 50 sections come back whole, in the sidebar's read.
func TestChatSectionsLoadAtScale(t *testing.T) {
	w := newSectionsWorld(t)
	const channels, dms, sections = 400, 100, 50
	var nodes []map[string]any
	chKeys, dmKeys := make([]string, 0, channels), make([]string, 0, dms)
	chIDs := map[string]string{}
	for i := 0; i < channels; i++ {
		k := fmt.Sprintf("c%d", i)
		chKeys = append(chKeys, k)
		chIDs[k] = uuid.NewString()
		nodes = append(nodes, map[string]any{"uid": "_:" + k, "dgraph.type": "Channel", "ch_uuid": chIDs[k], "ch_name": k, "ch_members": sectionRefs("ana"), "ch_deleted_at": "0001-01-01T00:00:00Z"})
	}
	for i := 0; i < dms; i++ {
		k := fmt.Sprintf("d%d", i)
		dmKeys = append(dmKeys, k)
		nodes = append(nodes, map[string]any{"uid": "_:" + k, "dgraph.type": "Dm", "dm_grouping_id": "g-" + k + "-" + uuid.NewString()[:8], "dm_participants": sectionRefs("ana", "ben")})
	}
	nodes = append(nodes,
		w.person("ana", map[string]any{"user_channels": sectionRefs(chKeys...), "user_dms": sectionRefs(dmKeys...)}),
		w.person("ben", map[string]any{"user_dms": sectionRefs(dmKeys...)}))
	// Each section holds 8 channels and 2 DMs: every conversation filed.
	keys, err := position.Spread("", "", sections)
	if err != nil {
		t.Fatal(err)
	}
	for s := 0; s < sections; s++ {
		nodes = append(nodes, map[string]any{"uid": fmt.Sprintf("_:s%d", s), "dgraph.type": "ChatSection", "chat_section_uuid": uuid.NewString(),
			"chat_section_name": fmt.Sprintf("S%02d", s), "chat_section_owner": map[string]any{"uid": "_:ana"}, "chat_section_position": keys[s],
			"chat_section_rule": "", "chat_section_created_at": time.Now().UTC(), "chat_section_deleted_at": time.Time{},
			"chat_section_channels": sectionRefs(chKeys[s*8 : s*8+8]...), "chat_section_dms": sectionRefs(dmKeys[s*2 : s*2+2]...)})
	}
	w.write(nodes)

	start := time.Now()
	a := w.sidebar("ana")
	took := time.Since(start)
	if len(a.Data.Sections) != sections {
		t.Fatalf("the sidebar carried %d sections, want %d", len(a.Data.Sections), sections)
	}
	filed := 0
	for i, s := range a.Data.Sections {
		if want := fmt.Sprintf("S%02d", i); s.Name != want {
			t.Errorf("section %d is %q, want %q (in order)", i, s.Name, want)
		}
		filed += len(s.Channels) + len(s.DMs)
	}
	if filed != channels+dms {
		t.Errorf("the sections hold %d conversations, want %d", filed, channels+dms)
	}
	if len(a.Data.Channels) != channels || len(a.Data.DMs) != dms {
		t.Errorf("the sidebar listed %d channels and %d DMs, want %d and %d", len(a.Data.Channels), len(a.Data.DMs), channels, dms)
	}
	t.Logf("500 conversations in 50 sections: the sidebar answered in %v", took)
	// A 51st can still be made: the cap is 100.
	if code, out := w.call("ana", chatSectionController.Create, "", map[string]any{"name": "one more"}); code != http.StatusOK {
		t.Fatalf("making the 51st: %d %s", code, out)
	}
}
