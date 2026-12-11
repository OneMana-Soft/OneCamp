//go:build integration

package integration_test

// A call dot never fails its page (V-1304, 19 Nov 2026). A person's profile,
// a channel's header and a group conversation each show whether a call is
// going on in it, and each asked LiveKit on the request's own context with no
// time-out of its own: when LiveKit was not configured, refused or failed, the
// whole page answered 5xx, and when it accepted and never answered, the page
// never answered either. Calling is optional (livekitInit.Available): losing
// LiveKit costs the dot, never the page. The dot reads "no call" when LiveKit
// can't say, and exactly what it read before when it can.
//
// The pages are read through the server's own routes as the fixture's viewer,
// with LiveKit unconfigured, refusing, hanging and reachable, and the store
// calls each read makes are counted at the stores' own clients (TapStores).

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path"
	"testing"
	"time"

	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"google.golang.org/protobuf/proto"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/livekitInit"
	"github.com/akashc777/OneCamp/initializers/opensearchInit"
	"github.com/akashc777/OneCamp/router"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/akashc777/OneCamp/tests/integration/dgfixture"
)

// callServerAt points the server's LiveKit at url, as ConnectLiveKit would
// with that host configured, until the test ends.
func callServerAt(t *testing.T, url string) {
	t.Helper()
	const key, secret = "test-key", "test-secret-long-enough-to-sign-with"
	saved := livekitInit.LiveKitService
	t.Cleanup(func() { livekitInit.LiveKitService = saved })
	livekitInit.LiveKitService = livekitInit.LiveKitServiceStruct{
		LiveKitClient: lksdk.NewRoomServiceClient(url, key, secret),
		Config:        &livekitInit.LiveKitConfigStruct{HostURL: url, ApiKey: key, ApiSecret: secret},
	}
}

// refusingCallServer answers the address of a port nothing listens on.
func refusingCallServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return "http://" + addr
}

// hangingCallServer is a LiveKit that is up (it lists its rooms, so calling is
// offered) and never answers who is in a room: each such request waits until
// its caller gives up or the test ends.
func hangingCallServer(t *testing.T) string {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path.Base(r.URL.Path) == "ListRooms" {
			b, _ := proto.Marshal(&livekit.ListRoomsResponse{})
			w.Header().Set("Content-Type", "application/protobuf")
			_, _ = w.Write(b)
			return
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	return server.URL
}

func TestACallDotNeverFailsItsPage(t *testing.T) {
	t.Setenv("JWT_SECRET", "call-dot-integration-secret")
	ctx := context.Background()
	env := integration.SetupEnv(t)
	integration.SetupRedis(t)
	dg := integration.SetupDgraph(t)
	search := integration.SetupOpenSearch(t)
	if err := opensearchInit.ConnectOpenSearch(&opensearchInit.OpenSearchConfig{Host: search.URL}); err != nil {
		t.Fatalf("the search indices: %v", err)
	}
	lk := integration.SetupLiveKit(t)
	taps := integration.TapStores(t, env, dg, search)
	f, err := dgfixture.Write(ctx, dgfixture.Small, dgfixture.DefaultSeed, dgraphInit.DgraphClient, env.PG)
	if err != nil {
		t.Fatalf("the fixture: %v", err)
	}
	if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'general', false)`, f.General); err != nil {
		t.Fatalf("#general's row: %v", err)
	}
	session, err := helpers.SignSessionToken(f.Viewer.UUID, helpers.TokenTypeAccess, time.Now().Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	routes := router.Routes()
	get := func(p string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.AddCookie(&http.Cookie{Name: "Authorization", Value: session})
		req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "call-dot-device"})
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.Bytes()
	}

	// Each page, and how its answer says who or what it is and whether its
	// call's dot is lit.
	type page struct {
		name, path, want string
		read             func(body []byte) (id string, lit bool, err error)
	}
	pages := []page{
		{name: "a teammate's profile", path: "/user/profile/" + f.SuperPoster.UUID, want: f.SuperPoster.UUID,
			read: func(body []byte) (string, bool, error) {
				var r struct {
					Data struct {
						UUID string `json:"user_uuid"`
						Lit  bool   `json:"user_call_active"`
					} `json:"data"`
				}
				err := json.Unmarshal(body, &r)
				return r.Data.UUID, r.Data.Lit, err
			}},
		{name: "#general's header", path: "/ch/channelBasicInfo/" + f.General, want: f.General,
			read: func(body []byte) (string, bool, error) {
				var r struct {
					Info struct {
						UUID   string `json:"ch_uuid"`
						Member uint8  `json:"ch_is_member"`
						Lit    bool   `json:"ch_call_active"`
					} `json:"channel_info"`
				}
				err := json.Unmarshal(body, &r)
				if err == nil && r.Info.Member != 1 {
					return "", false, errNotAMember
				}
				return r.Info.UUID, r.Info.Lit, err
			}},
		{name: "a group conversation", path: "/groupChat/getDmParticipants/" + f.ViewerGroup, want: f.ViewerGroup,
			read: func(body []byte) (string, bool, error) {
				var r struct {
					Data struct {
						ID  string `json:"dm_grouping_id"`
						Lit bool   `json:"dm_call_active"`
					} `json:"data"`
				}
				err := json.Unmarshal(body, &r)
				return r.Data.ID, r.Data.Lit, err
			}},
	}
	readsNoCall := func(t *testing.T, p page, code int, body []byte) {
		t.Helper()
		id, lit, err := p.read(body)
		switch {
		case code != http.StatusOK:
			t.Errorf("%s answered %d %.200s; want 200 with no call", p.name, code, body)
		case err != nil || id != p.want:
			t.Errorf("%s answered %q (%v) for %s; want its own answer: %.200s", p.name, id, err, p.want, body)
		case lit:
			t.Errorf("%s reads a call going on; LiveKit can't say, so want none", p.name)
		}
	}

	// The store calls each page's read makes, by the LiveKit it met.
	spent := map[string]map[string]integration.Counts{}
	measure := func(t *testing.T, world string, p page) (int, []byte) {
		t.Helper()
		var code int
		var body []byte
		w, err := taps.Measure(func() { code, body = get(p.path) })
		if err != nil {
			t.Fatalf("%s, %s: %v", p.name, world, err)
		}
		if spent[p.name] == nil {
			spent[p.name] = map[string]integration.Counts{}
		}
		spent[p.name][world] = w.Sync
		t.Logf("%s with LiveKit %s: %d, sync %v (total %d), async %v", p.name, world, code, w.Sync, w.Sync.Total(), w.Async)
		return code, body
	}

	t.Run("LiveKit reachable, nobody in the call", func(t *testing.T) {
		for _, p := range pages {
			code, body := measure(t, "reachable", p)
			readsNoCall(t, p, code, body)
		}
	})

	for _, world := range []struct {
		name  string
		point func(t *testing.T)
	}{
		{"unconfigured", func(t *testing.T) {
			saved := livekitInit.LiveKitService
			t.Cleanup(func() { livekitInit.LiveKitService = saved })
			livekitInit.LiveKitService = livekitInit.LiveKitServiceStruct{}
		}},
		{"refusing", func(t *testing.T) { callServerAt(t, refusingCallServer(t)) }},
	} {
		t.Run("LiveKit "+world.name, func(t *testing.T) {
			world.point(t)
			for _, p := range pages {
				code, body := measure(t, world.name, p)
				readsNoCall(t, p, code, body)
				if got, was := spent[p.name][world.name], spent[p.name]["reachable"]; got.Total() > was.Total() {
					t.Errorf("%s with LiveKit %s made %v store calls, more than with it reachable (%v)", p.name, world.name, got, was)
				}
			}
		})
	}

	// A LiveKit that never answers who is in a room holds no page: the dot
	// gives up on its own time-out (one second) and the page answers.
	t.Run("LiveKit hanging", func(t *testing.T) {
		callServerAt(t, hangingCallServer(t))
		const within = 2 * time.Second // the dot's time-out, and a second's slack
		for _, p := range pages {
			type answer struct {
				code int
				body []byte
			}
			done := make(chan answer, 1)
			start := time.Now()
			go func() {
				code, body := get(p.path)
				done <- answer{code, body}
			}()
			select {
			case a := <-done:
				if took := time.Since(start); took > within {
					t.Errorf("%s took %v to answer with LiveKit hanging; want within %v", p.name, took.Round(time.Millisecond), within)
				}
				readsNoCall(t, p, a.code, a.body)
			case <-time.After(3 * within):
				t.Errorf("%s hasn't answered after %v with LiveKit hanging; want within %v", p.name, 3*within, within)
				return // the server's release, at cleanup, ends the read
			}
		}
	})

	// With a person in the call, the dot reads exactly as it did.
	t.Run("LiveKit reachable, the viewer in the DM's call", func(t *testing.T) {
		room := helpers.GetGroupingId(f.Viewer.UUID, f.SuperPoster.UUID)
		if _, err := livekitInit.LiveKitService.CreateRoom(ctx, room); err != nil {
			t.Fatal(err)
		}
		token, err := livekitInit.LiveKitService.GenerateToken(room, f.ViewerUID(), "Viewer", false, "", livekitInit.CallPublishSources)
		if err != nil {
			t.Fatal(err)
		}
		j := join(t, lk, token)
		t.Cleanup(j.room.Disconnect)
		joinSettled(t, room, f.ViewerUID(), j)
		profile := pages[0]
		eventually(t, "the profile's dot to light", func() bool {
			code, body := get(profile.path)
			id, lit, err := profile.read(body)
			return code == http.StatusOK && err == nil && id == profile.want && lit
		})
	})
}

// errNotAMember: the header reads its dot for members only.
var errNotAMember = errors.New("the viewer is not a member, so the header read no dot")
