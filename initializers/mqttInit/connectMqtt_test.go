package mqttInit

import (
	"context"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	MQTT "github.com/eclipse/paho.mqtt.golang"
)

// Two processes must never connect as one client: the broker drops the older
// connection whenever the other arrives.
func TestEachProcessConnectsAsItsOwnClient(t *testing.T) {
	ids := map[string]string{}
	for _, p := range []struct {
		name string
		role helpers.ServiceRole
		host string
	}{
		{"go-service", helpers.RoleAll, "3f2a1b9c0d4e"},
		{"go-service as api", helpers.RoleAPI, "3f2a1b9c0d4e"},
		{"a worker", helpers.RoleWorker, "77aa01bc2d3e"},
		{"another worker", helpers.RoleWorker, "88bb12cd3e4f"},
	} {
		id := clientIDFor("backend", p.role, p.host)
		if other, dup := ids[id]; dup {
			t.Errorf("%s and %s both connect as %q", p.name, other, id)
		}
		ids[id] = p.name
		if !strings.HasPrefix(id, "backend-") {
			t.Errorf("%s connects as %q, which doesn't say what it is", p.name, id)
		}
		if again := clientIDFor("backend", p.role, p.host); again != id {
			t.Errorf("%s: the id changed between connections of one process: %q, %q", p.name, id, again)
		}
	}
	if got := clientIDFor("", helpers.RoleWorker, "77aa01bc2d3e"); got != "" {
		t.Errorf("with no configured id the broker should name the client, got %q", got)
	}
	if got := ProcessClientID("backend", helpers.RoleWorker); !strings.HasPrefix(got, "backend-worker-") || got == "backend-worker-" {
		t.Errorf("ProcessClientID = %q", got)
	}
}

type sysEvent struct{ payload string }

func (m sysEvent) Duplicate() bool   { return false }
func (m sysEvent) Qos() byte         { return 0 }
func (m sysEvent) Retained() bool    { return false }
func (m sysEvent) Topic() string     { return "$SYS/brokers/emqx@127.0.0.1/clients/x/connected" }
func (m sysEvent) MessageID() uint16 { return 0 }
func (m sysEvent) Payload() []byte   { return []byte(m.payload) }
func (m sysEvent) Ack()              {}

// deviceEvents stands in for the presence writes and the device update's
// publish, recording what reached them; each write answers count.
type deviceEvents struct {
	mu        sync.Mutex
	connects  []string // "<user uuid> <client id>"
	disconns  []string
	published []mqttStruct.MqttUserDevice
	count     int
}

func recordDeviceEvents(t *testing.T, count int) *deviceEvents {
	t.Helper()
	if helpers.MessageLogs == nil {
		discard := log.New(io.Discard, "", 0)
		helpers.MessageLogs = &helpers.Message{InfoLog: discard, ErrorLog: discard}
	}
	d := &deviceEvents{count: count}
	was := []any{connectDevice, disconnectDevice, publishDevice}
	connectDevice = func(_ context.Context, user, client string) (int, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.connects = append(d.connects, user+" "+client)
		return d.count, nil
	}
	disconnectDevice = func(_ context.Context, user, client string) (int, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.disconns = append(d.disconns, user+" "+client)
		return d.count, nil
	}
	publishDevice = func(m *mqttStruct.MqttUserDevice) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.published = append(d.published, *m)
	}
	t.Cleanup(func() {
		connectDevice = was[0].(func(context.Context, string, string) (int, error))
		disconnectDevice = was[1].(func(context.Context, string, string) (int, error))
		publishDevice = was[2].(func(*mqttStruct.MqttUserDevice))
	})
	return d
}

// The broker announces every client, not only people's. A username without
// "_" (another backend process connects as "backend") was split and indexed,
// which panicked and ended the process. Nothing that isn't a person's client
// may reach the device set.
func TestClientEventsThatAreNotAPersonAreIgnored(t *testing.T) {
	d := recordDeviceEvents(t, 1)
	for _, payload := range []string{
		`{"username":"backend","clientid":"backend-worker-77aa01bc2d3e"}`,
		`{"username":"dashboard"}`,
		`{"username":""}`,
		`{"username":null}`,
		`{}`,
		`{"username":"user_"}`,
		`{"username":"user_not-an-id"}`,
		`{"username":"user_a_b"}`,
		`not json`,
	} {
		for name, handle := range map[string]MQTT.MessageHandler{
			"connected": connectMessageHandler, "disconnected": disconnectMessageHandler,
		} {
			func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("%s %s: %v", name, payload, r)
					}
				}()
				handle(nil, sysEvent{payload})
			}()
		}
	}

	if len(d.connects)+len(d.disconns)+len(d.published) != 0 {
		t.Errorf("a client that isn't a person reached the device set: %v %v %v", d.connects, d.disconns, d.published)
	}

	// The control: a person's client does reach the device set. Without this
	// the test above could pass by the handlers ignoring everything.
	connectMessageHandler(nil, sysEvent{`{"username":"user_6f9619ff-8b86-4011-b42d-00cf4fc964ff","clientid":"web-1"}`})
	if len(d.connects) != 1 {
		t.Errorf("a person's connect never reached the device set: %v", d.connects)
	}
}

// H2-E1: a person's connect and disconnect go to their device set in Redis,
// keyed by the client's id (the payload's clientid, else the topic's), and
// the device update carries the set's size. Neither reads or writes the graph
// (there is none here: a handler that reached it would panic) and neither
// forgets their profile.
func TestAPersonsDeviceEventsGoThroughTheirDeviceSet(t *testing.T) {
	d := recordDeviceEvents(t, 2)
	const user = "6f9619ff-8b86-4011-b42d-00cf4fc964ff"
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("a device event reached the graph: %v", r)
			}
		}()
		connectMessageHandler(nil, sysEvent{`{"username":"user_` + user + `","clientid":"web-1"}`})
		disconnectMessageHandler(nil, sysEvent{`{"username":"user_` + user + `"}`})
	}()
	if fmt.Sprint(d.connects) != "["+user+" web-1]" {
		t.Errorf("the connect added %v, want the payload's client id web-1", d.connects)
	}
	// The disconnect's payload names no client: the topic's segment does.
	if fmt.Sprint(d.disconns) != "["+user+" x]" {
		t.Errorf("the disconnect removed %v, want the topic's client id x", d.disconns)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		n := len(d.published)
		d.mu.Unlock()
		if n == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.published) != 2 {
		t.Fatalf("published %d device updates, want 2", len(d.published))
	}
	for _, m := range d.published {
		if m.Type != mqttStruct.TYPE_UPDATE || m.Device != 2 || m.UserUuid != user {
			t.Errorf("device update %+v, want TYPE_UPDATE of %s with the set's size 2", m, user)
		}
	}
}

// A client event without a usable id in its payload or topic changes no set.
func TestADeviceEventWithNoClientIDIsIgnored(t *testing.T) {
	d := recordDeviceEvents(t, 1)
	connectMessageHandler(nil, noClientEvent{sysEvent{`{"username":"user_6f9619ff-8b86-4011-b42d-00cf4fc964ff"}`}})
	if len(d.connects) != 0 {
		t.Errorf("a connect without a client id reached the device set: %v", d.connects)
	}
	if got := clientIDOf(sysEvent{}, " web-2 "); got != "web-2" {
		t.Errorf("clientIDOf trims the payload's id: got %q", got)
	}
}

type noClientEvent struct{ sysEvent }

func (noClientEvent) Topic() string { return "$SYS/brokers/emqx@127.0.0.1/clients//connected" }

type subscribeToken struct{}

func (subscribeToken) Wait() bool                     { return true }
func (subscribeToken) WaitTimeout(time.Duration) bool { return true }
func (subscribeToken) Done() <-chan struct{}          { c := make(chan struct{}); close(c); return c }
func (subscribeToken) Error() error                   { return nil }

type recordingClient struct {
	MQTT.Client
	topics []string
}

func (c *recordingClient) Subscribe(topic string, _ byte, _ MQTT.MessageHandler) MQTT.Token {
	c.topics = append(c.topics, topic)
	return subscribeToken{}
}

// Every connection subscribes (it's the connect handler), and to a shared
// subscription, so one backend process, not each, takes each announcement.
func TestClientEventsAreSharedAmongBackendProcesses(t *testing.T) {
	if helpers.MessageLogs == nil {
		discard := log.New(io.Discard, "", 0)
		helpers.MessageLogs = &helpers.Message{InfoLog: discard, ErrorLog: discard}
	}
	c := &recordingClient{}
	subscribeClientEvents(c)
	want := []string{
		"$share/backend/$SYS/brokers/+/clients/+/connected",
		"$share/backend/$SYS/brokers/+/clients/+/disconnected",
	}
	if strings.Join(c.topics, " ") != strings.Join(want, " ") {
		t.Errorf("subscribed to %v, want %v", c.topics, want)
	}
}

// A one-shot subcommand connects to publish what it changes, and takes no
// share of the announcements the server counts devices by: it would count
// them a second time, or take some with it when it exits. Its id is its own,
// beside a server on the same host and beside another one-shot.
func TestAOneShotListensToNothing(t *testing.T) {
	if helpers.MessageLogs == nil {
		discard := log.New(io.Discard, "", 0)
		helpers.MessageLogs = &helpers.Message{InfoLog: discard, ErrorLog: discard}
	}
	quiet := &recordingClient{}
	onConnect(quiet, false)
	if len(quiet.topics) != 0 {
		t.Errorf("a one-shot subscribed to %v", quiet.topics)
	}
	server := &recordingClient{}
	onConnect(server, true)
	if len(server.topics) != 2 {
		t.Errorf("the server subscribed to %v", server.topics)
	}
	id := ProcessClientID("backend", helpers.RoleOneShot)
	if !strings.HasPrefix(id, "backend-oneshot-") || id == ProcessClientID("backend", helpers.RoleAPI) {
		t.Errorf("a one-shot connects as %q", id)
	}
}
