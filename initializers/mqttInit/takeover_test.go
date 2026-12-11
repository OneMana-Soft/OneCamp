package mqttInit

import (
	"context"
	"testing"
)

// The web keeps one client id per tab and asks the broker to keep its session,
// and the api and the worker share the broker's client events. When a tab comes
// back under the same id, the broker ends the old session with reason
// "takenover" (or "discarded"), and the new session's connect can be handled
// before the old session's disconnect. That disconnect must leave the device in
// the set: the client id is still connected. A plain disconnect still takes it
// out.
func TestADisconnectOfATakenOverSessionKeepsTheDevice(t *testing.T) {
	recordDeviceEvents(t, 0)
	set := map[string]bool{}
	connectDevice = func(_ context.Context, user, client string) (int, error) {
		set[user+" "+client] = true
		return len(set), nil
	}
	disconnectDevice = func(_ context.Context, user, client string) (int, error) {
		delete(set, user+" "+client)
		return len(set), nil
	}
	const user = "6f9619ff-8b86-4011-b42d-00cf4fc964ff"
	event := func(reason string) sysEvent {
		return sysEvent{`{"username":"user_` + user + `","clientid":"web-1"` + reason + `}`}
	}
	for _, reason := range []string{"takenover", "discarded"} {
		connectMessageHandler(nil, event(""))
		disconnectMessageHandler(nil, event(`,"reason":"`+reason+`"`))
		if !set[user+" web-1"] || len(set) != 1 {
			t.Errorf("a connect, then the old session's disconnect with reason %q, left the set %v; want web-1 still in it (count 1)", reason, set)
		}
	}
	for _, plain := range []string{`,"reason":"normal"`, `,"reason":"keepalive_timeout"`, ""} {
		connectMessageHandler(nil, event(""))
		disconnectMessageHandler(nil, event(plain))
		if len(set) != 0 {
			t.Errorf("a disconnect with %q left the set %v; want it empty", plain, set)
		}
	}
}
