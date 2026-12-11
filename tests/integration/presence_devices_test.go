//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	userBusiness "github.com/akashc777/OneCamp/business/User"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/mqttInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/akashc777/OneCamp/tests/integration/dgfixture"
)

// H2-E1: a person's connected devices are a set in Redis, one member per MQTT
// client id, so a connect and its disconnect agree whichever server saw each
// (the graph's counter was read and written under a lock of one process, so
// two drifted), and the count is read live where it is shown.

// The three set helpers: a member counts once however often it is added,
// every add refreshes the key's TTL, and the sizes of any number of sets come
// back in one round trip.
func TestDeviceSetsCountEachMemberOnceInOneRoundTrip(t *testing.T) {
	integration.SetupRedis(t)
	ctx := context.Background()
	user := []string{uuid.NewString()}
	for i, step := range []struct {
		add    bool
		member string
		want   int64
	}{{true, "web-1", 1}, {true, "web-1", 1}, {true, "phone-1", 2}, {false, "web-1", 1}, {false, "web-1", 1}, {false, "phone-1", 0}} {
		var n int64
		var err error
		if step.add {
			n, err = redisStore.AddToSetAndCount(ctx, registry.UserPresence, user, step.member)
		} else {
			n, err = redisStore.RemoveFromSetAndCount(ctx, registry.UserPresence, user, step.member)
		}
		if err != nil || n != step.want {
			t.Fatalf("step %d (add %v %s): %d, %v; want %d", i, step.add, step.member, n, err, step.want)
		}
		if step.add {
			ttl := redisInit.RedisClient.TTL(ctx, registry.UserPresence.Build(user...)).Val()
			if ttl < registry.UserPresence.TTL-time.Minute || ttl > registry.UserPresence.TTL {
				t.Fatalf("step %d: the set's TTL is %v, want the spec's %v", i, ttl, registry.UserPresence.TTL)
			}
		}
	}

	// 200 people, every other one with a device: one pipeline of SCARDs.
	keys := make([]redisStore.CounterKey, 200)
	for i := range keys {
		keys[i] = redisStore.CounterKey{Spec: registry.UserPresence, Args: []string{uuid.NewString()}}
		if i%2 == 0 {
			if _, err := redisStore.AddToSetAndCount(ctx, registry.UserPresence, keys[i].Args, "web"); err != nil {
				t.Fatal(err)
			}
		}
	}
	counter := countRedis(t)
	sizes, err := redisStore.CountSetsMany(ctx, keys)
	if err != nil || len(sizes) != len(keys) {
		t.Fatalf("CountSetsMany: %d sizes, %v", len(sizes), err)
	}
	for i, n := range sizes {
		if want := int64(1 - i%2); n != want {
			t.Fatalf("set %d has size %d, want %d", i, n, want)
		}
	}
	if counter.trips != 1 {
		t.Fatalf("200 sizes took %d round trips, want 1 pipeline", counter.trips)
	}
	if sizes, err := redisStore.CountSetsMany(ctx, nil); err != nil || len(sizes) != 0 || counter.trips != 1 {
		t.Fatalf("no keys: %v, %v, and %d round trips; want none", sizes, err, counter.trips)
	}
}

// A connect seen by one server and its disconnect by another bring the count
// back to 0: the set is the shared truth, not a process's counter.
func TestAConnectAndItsDisconnectOnTwoServersAgree(t *testing.T) {
	integration.SetupRedis(t)
	ctx := context.Background()
	user := uuid.NewString()
	if n, err := userDomain.ConnectDevice(ctx, user, "web-1"); err != nil || n != 1 {
		t.Fatalf("the connect: %d, %v; want 1", n, err)
	}
	if n, err := userDomain.ConnectDevice(ctx, user, "web-1"); err != nil || n != 1 {
		t.Fatalf("the same client connecting again: %d, %v; want still 1", n, err)
	}
	other := redis.NewClient(redisInit.RedisClient.Options())
	saved := redisInit.RedisClient
	redisInit.RedisClient = other
	t.Cleanup(func() { redisInit.RedisClient = saved; _ = other.Close() })
	if n, err := userDomain.DisconnectDevice(ctx, user, "web-1"); err != nil || n != 0 {
		t.Fatalf("the disconnect on the other server: %d, %v; want 0", n, err)
	}
	people := []*dgraphStruct.DgraphUser{{Uuid: user}}
	userDomain.DevicesConnectedOf(ctx, people...)
	if people[0].DevicesConnected == nil || *people[0].DevicesConnected != 0 {
		t.Fatalf("after both, DevicesConnectedOf says %v, want 0", people[0].DevicesConnected)
	}
}

// DevicesConnectedOf fills a whole list in one round trip, a person listed
// twice included, and a person who set themselves offline shows 0 whatever
// they have connected, as the profile read did.
func TestDevicesConnectedOfFillsAListInOneRoundTrip(t *testing.T) {
	integration.SetupRedis(t)
	ctx := context.Background()
	on, off, none := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, c := range []struct{ user, client string }{{on, "web"}, {on, "phone"}, {off, "web"}} {
		if _, err := userDomain.ConnectDevice(ctx, c.user, c.client); err != nil {
			t.Fatal(err)
		}
	}
	people := []*dgraphStruct.DgraphUser{{Uuid: on}, {Uuid: off, Status: dgraphStruct.USER_OPT_STATUS_OFFLINE}, {Uuid: none}, {Uuid: on}}
	counter := countRedis(t)
	userDomain.DevicesConnectedOf(ctx, people...)
	if counter.trips != 1 {
		t.Fatalf("filling 4 rows took %d round trips, want 1", counter.trips)
	}
	for i, want := range []int{2, 0, 0, 2} {
		if got := people[i].DevicesConnected; got == nil || *got != want {
			t.Errorf("row %d shows %v devices, want %d", i, got, want)
		}
	}
}

// A device's connect and disconnect, as the broker's events drive them, write
// the set and nothing else: the graph keeps no counter for them (it is not
// read or written), and no profile is forgotten, so the person's next request
// finds their auth profile cached.
func TestADeviceConnectKeepsTheAuthProfileCached(t *testing.T) {
	call, id := verifyAuthMember(t, "presence-connect@example.test")
	// Creating the member wrote their graph node, which forgets their profile
	// now and once more 2 s later (forgetProfile's settle): verifyAuthMember
	// let that pass, so only the device events can drop what the first request
	// caches.
	if code := call(); code != http.StatusOK {
		t.Fatalf("first request (fills the cache): %d", code)
	}
	ctx := context.Background()
	cached := func(when string) {
		t.Helper()
		if n, err := redisInit.RedisClient.Exists(ctx, registry.UserDgraphProfile.Build(id)).Result(); err != nil || n != 1 {
			t.Fatalf("their cached graph profile %s: exists=%d, %v; want kept", when, n, err)
		}
	}
	cached("before the device events")
	mqttInit.DeviceConnected(ctx, id, "web-1")
	mqttInit.DeviceConnected(ctx, id, "phone-1")
	cached("after two connects")
	mqttInit.DeviceDisconnected(ctx, id, "phone-1")
	cached("after a disconnect")
	// A forget used to run again 2 s after each event; wait that out too.
	time.Sleep(2500 * time.Millisecond)
	cached("2.5 s after the device events")
	counter := countRedis(t)
	if code := call(); code != http.StatusOK {
		t.Fatalf("the request after a connect: %d", code)
	}
	for _, name := range counter.take() {
		if name == "set" || name == "get" || name == "del" {
			t.Fatalf("the request after a connect sent %s: its profile was not cached (%v)", name, counter.names)
		}
	}
	// uid too: Dgraph leaves out a node that has none of the predicates asked
	// for, and a node that never had the counter is the answer we want.
	var counted struct {
		Q []struct {
			UID string `json:"uid"`
			N   *int   `json:"user_device_connected"`
		} `json:"q"`
	}
	resp, err := dgraphInit.DgraphClient.NewReadOnlyTxn().QueryWithVars(ctx,
		`query Q($id: string) { q(func: eq(user_uuid, $id)) { uid user_device_connected } }`, map[string]string{"$id": id})
	if err != nil || json.Unmarshal(resp.Json, &counted) != nil || len(counted.Q) != 1 {
		t.Fatalf("their graph record: %v %s", err, resp.GetJson())
	}
	if counted.Q[0].N != nil {
		t.Fatalf("the graph counted their devices (%d): a device event wrote the graph", *counted.Q[0].N)
	}
	if n, _ := redisStore.CountSetsMany(ctx, []redisStore.CounterKey{{Spec: registry.UserPresence, Args: []string{id}}}); len(n) != 1 || n[0] != 1 {
		t.Fatalf("their device set holds %v, want the one device left", n)
	}
}

// presenceWorld is the fixture's people and conversations behind the router,
// and a request as its viewer.
func presenceWorld(t *testing.T) (dgfixture.Fixture, func(method, path, body string) (int, string)) {
	t.Helper()
	t.Setenv("JWT_SECRET", "presence-devices-integration-secret")
	t.Setenv("CSRF_DISABLED", "true")
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	// Someone's profile says whether a call is on in your DM with them, which
	// asks LiveKit; without a server that read fails and the profile is a 500.
	integration.SetupLiveKit(t)
	integration.SetupDgraph(t)
	f, err := dgfixture.Write(ctx, dgfixture.Small, dgfixture.DefaultSeed, dgraphInit.DgraphClient, env.PG)
	if err != nil {
		t.Fatalf("the fixture: %v", err)
	}
	// An admin, so the members page answers them too. The admin flag is an
	// admin_users row for their email (loadActiveUserWithAdminFlag), not a
	// users column.
	if res, err := env.PG.Exec(`INSERT INTO admin_users (email_id) SELECT email_id FROM users WHERE id = $1`, f.Viewer.UUID); err != nil {
		t.Fatal(err)
	} else if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("made %d admin rows for the viewer, want 1", n)
	}
	session, err := helpers.SignSessionToken(f.Viewer.UUID, helpers.TokenTypeAccess, time.Now().Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	routes := router.Routes()
	return *f, func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: session})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "presence-device"})
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
}

// devicesShown is every user_device_connected shown for the person id names
// in a response (absent = 0: the app shows them offline). A profile's own
// count is its data's alone (top): the people nested in it (a channel's
// members, a team's) carry no count, and the app shows none from them.
func devicesShown(body []byte, id string, top bool) []int {
	var doc any
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	if top {
		data, _ := doc.(map[string]any)["data"].(map[string]any)
		if data == nil || data["user_uuid"] != id {
			return nil
		}
		n, _ := data["user_device_connected"].(float64)
		return []int{int(n)}
	}
	var shown []int
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if v["user_uuid"] == id {
				n, _ := v["user_device_connected"].(float64)
				shown = append(shown, int(n))
			}
			for _, c := range v {
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(doc)
	return shown
}

// Every place the app shows how many devices someone has connected shows the
// live count: after a connect, theirs; after the disconnect, 0.
func TestEveryPlaceThatShowsPresenceShowsTheLiveCount(t *testing.T) {
	f, call := presenceWorld(t)
	ctx := context.Background()
	them := f.SuperPoster.UUID // in a DM with the viewer
	// Someone a search finds by a name no one else's contains (person1xx
	// and up are the only three-digit names).
	var found dgfixture.Person
	for _, p := range f.People[100:] {
		if !p.Bot && !p.External && !p.Deleted {
			found = p
			break
		}
	}
	// The fixture sets every third person's status offline (person1 and
	// person100 among them), and an offline status shows 0 whatever is
	// connected; these two set themselves online first.
	for _, id := range []string{them, found.UUID} {
		if err := userBusiness.UpdateUserStatusInDgraph(ctx, dgraphStruct.USER_OPT_STATUS_ONLINE, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ user, client string }{{them, "web"}, {them, "phone"}, {f.Viewer.UUID, "web"}, {found.UUID, "web"}} {
		if _, err := userDomain.ConnectDevice(ctx, c.user, c.client); err != nil {
			t.Fatal(err)
		}
	}
	places := []struct {
		name, method, path, body, who string
		top                           bool
	}{
		{"their own profile", "GET", "/user/profile", "", f.Viewer.UUID, true},
		{"someone's profile", "GET", "/user/profile/" + them, "", them, true},
		{"the chat list", "GET", "/dm/getLatestChatList", "", them, false},
		{"the sidebar's DMs", "GET", "/user/sidebarNav", "", them, false},
		{"the chat search", "POST", "/dm/searchChatWithUser", `{"search_text":"` + f.SuperPoster.Name + `"}`, them, false},
		{"the members page", "GET", "/admin/getAllUsersList?q=" + found.Name, "", found.UUID, false},
		{"the people picker's search", "GET", "/user/allUsers?q=" + found.Name, "", found.UUID, false},
	}
	check := func(when string, want map[string]int) {
		for _, p := range places {
			code, out := call(p.method, p.path, p.body)
			if code != http.StatusOK {
				t.Errorf("%s, %s: %s %s answered %d: %.300s", when, p.name, p.method, p.path, code, strings.Join(strings.Fields(out), " "))
				continue
			}
			shown := devicesShown([]byte(out), p.who, p.top)
			if len(shown) == 0 {
				t.Errorf("%s, %s: %s is not in the response", when, p.name, p.who)
			}
			for _, n := range shown {
				if n != want[p.who] {
					t.Errorf("%s, %s shows %d devices for %s, want %d", when, p.name, n, p.who, want[p.who])
				}
			}
		}
	}
	check("connected", map[string]int{them: 2, f.Viewer.UUID: 1, found.UUID: 1})
	for _, c := range []string{"web", "phone"} {
		if _, err := userDomain.DisconnectDevice(ctx, them, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{f.Viewer.UUID, found.UUID} {
		if _, err := userDomain.DisconnectDevice(ctx, id, "web"); err != nil {
			t.Fatal(err)
		}
	}
	check("disconnected", map[string]int{them: 0, f.Viewer.UUID: 0, found.UUID: 0})
}
