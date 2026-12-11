package livekitInit

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	livekit "github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"google.golang.org/protobuf/proto"

	"github.com/akashc777/OneCamp/helpers"
)

// probedServer is a LiveKit that lists its rooms while up and answers 503 while
// down, pointed at for the rest of the test.
func probedServer(t *testing.T, up *atomic.Bool) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := proto.Marshal(&livekit.ListRoomsResponse{})
		w.Header().Set("Content-Type", "application/protobuf")
		_, _ = w.Write(b)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func pointAt(url string) {
	const key, secret = "test-key", "test-secret-long-enough-to-sign-with"
	LiveKitService = LiveKitServiceStruct{
		LiveKitClient: lksdk.NewRoomServiceClient(url, key, secret),
		Config:        &LiveKitConfigStruct{HostURL: url, ApiKey: key, ApiSecret: secret},
	}
}

// availabilityOf runs a test with its own reachability cache of the given
// time-to-live, and the server's LiveKit put back after it.
func availabilityOf(t *testing.T, ttl time.Duration) {
	t.Helper()
	savedCache, savedService := reachable, LiveKitService
	t.Cleanup(func() { reachable, LiveKitService = savedCache, savedService })
	reachable = helpers.NewTTLCache[bool](ttl)
}

// Calling heals itself (availability.go): a LiveKit that failed its probe is
// unavailable only until the cached answer's time is up, then asked again.
func TestCallingComesBackWhenLiveKitDoes(t *testing.T) {
	const ttl = 100 * time.Millisecond
	availabilityOf(t, ttl)
	var up atomic.Bool
	pointAt(probedServer(t, &up))

	if Available() {
		t.Fatal("LiveKit down: calling is offered")
	}
	up.Store(true)
	if Available() {
		t.Error("LiveKit back within the cache's time: calling is offered before the cached answer ran out")
	}
	time.Sleep(ttl + 50*time.Millisecond)
	if !Available() {
		t.Error("LiveKit back and the cached answer run out: calling is still not offered")
	}
}

// V-1304. A host's reachability is its own: the answer cached for one LiveKit
// is never the answer for another. One key for every host let a host that was
// down keep a working one dark, and a working one vouch for a host never asked.
func TestReachabilityIsTheHostsOwn(t *testing.T) {
	availabilityOf(t, time.Minute)
	var aUp, bUp atomic.Bool
	aUp.Store(true)
	a, b := probedServer(t, &aUp), probedServer(t, &bUp)

	pointAt(a)
	if !Available() {
		t.Fatal("a LiveKit that is up: calling is not offered")
	}
	pointAt(b)
	if Available() {
		t.Error("a LiveKit that is down, after one that is up: calling is offered on the other's answer")
	}
	pointAt(a)
	if !Available() {
		t.Error("back on the LiveKit that is up: calling is not offered")
	}
}
