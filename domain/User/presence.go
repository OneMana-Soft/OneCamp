package domain

import (
	"context"
	"errors"
	"strings"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
)

// A person's connected devices are a set in Redis (registry.UserPresence),
// one member per MQTT client id: the broker's connect event adds the client,
// its disconnect removes it, whichever server sees each, and the set's size
// is how many devices they have online. Nothing caches it: every place that
// shows or decides on it reads it with DevicesConnectedOf, so a connect or a
// disconnect never touches the graph or the auth profile cache.
//
// A lost disconnect (the broker restarting, a server crashing mid-event)
// leaves its client in the set until that client connects and disconnects
// again, or until a week passes with no connect refreshing the set: the
// person shows online meanwhile, and a push waits its delay before going.
// With Redis down every count reads 0 (offline), so notifications fall to
// email as they do on any presence error. Presence never decides access.

// errNoClientID is a device event that names no client.
var errNoClientID = errors.New("presence: a device event without a client id")

func presenceKey(userUUID string) []string { return []string{strings.ToLower(userUUID)} }

// ConnectDevice records that the person userUUID names connected a device,
// its MQTT client id clientID, and returns how many devices they have
// connected now. The same client connecting again counts once.
func ConnectDevice(ctx context.Context, userUUID, clientID string) (int, error) {
	if clientID == "" {
		return 0, errNoClientID
	}
	n, err := redisStore.AddToSetAndCount(ctx, registry.UserPresence, presenceKey(userUUID), clientID)
	return int(n), err
}

// DisconnectDevice records that the device clientID of the person userUUID
// names disconnected, and returns how many devices they have connected now.
func DisconnectDevice(ctx context.Context, userUUID, clientID string) (int, error) {
	if clientID == "" {
		return 0, errNoClientID
	}
	n, err := redisStore.RemoveFromSetAndCount(ctx, registry.UserPresence, presenceKey(userUUID), clientID)
	return int(n), err
}

// DevicesConnectedOf sets DevicesConnected on every user to how many devices
// they have connected now, in one round trip for the whole list (a person
// listed twice is read once). A person whose status is offline shows 0
// whatever they have connected, and so does everyone when Redis can't be read
// (logged by the store).
func DevicesConnectedOf(ctx context.Context, users ...*dgraphStruct.DgraphUser) {
	index := make(map[string]int, len(users))
	var keys []redisStore.CounterKey
	for _, u := range users {
		if u == nil || u.Uuid == "" {
			continue
		}
		id := strings.ToLower(u.Uuid)
		if _, seen := index[id]; !seen {
			index[id] = len(keys)
			keys = append(keys, redisStore.CounterKey{Spec: registry.UserPresence, Args: []string{id}})
		}
	}
	sizes, _ := redisStore.CountSetsMany(ctx, keys)
	for _, u := range users {
		if u == nil || u.Uuid == "" {
			continue
		}
		n := DevicesShown(u.Status, sizes[index[strings.ToLower(u.Uuid)]])
		u.DevicesConnected = &n
	}
}

// DevicesShown is how many devices a person whose status is status shows when
// their device set holds setSize: none when they set themselves offline,
// whatever they have connected. DevicesConnectedOf and the email online check
// both decide by it.
func DevicesShown(status string, setSize int64) int {
	if status == dgraphStruct.USER_OPT_STATUS_OFFLINE {
		return 0
	}
	return int(setSize)
}
