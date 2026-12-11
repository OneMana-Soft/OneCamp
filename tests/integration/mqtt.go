//go:build integration
// +build integration

package integration

// The server's MQTT client in the integration binary: never nil.
//
// Code under test publishes from goroutines it doesn't wait for (58 of them
// start with a bare `go mqttBusiness.Publish…`), and one that ran after a
// test had set the global back to nil dereferenced it and took the whole test
// binary down: a crash, not a failure, and every test after it unrun. In
// production the client is never nil either: ConnectMqtt sets it before it
// connects, and a broker that is down leaves it unconnected. So that is the
// shape a test without a broker gets, here from the start and again after
// every test that put its own client in.

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	MQTT "github.com/eclipse/paho.mqtt.golang"

	mqttInit "github.com/akashc777/OneCamp/initializers/mqttInit"
)

func init() {
	if mqttInit.MqttClient == nil {
		mqttInit.MqttClient = unconnectedMqttClient()
	}
}

// unconnectedMqttClient is a client that never connects: publishing on it
// answers ErrNotConnected at once instead of panicking or waiting. Port 1, so
// nothing can connect to it by accident.
func unconnectedMqttClient() MQTT.Client {
	return MQTT.NewClient(MQTT.NewClientOptions().AddBroker("tcp://127.0.0.1:1"))
}

// UseMqttClient makes c the server's MQTT client for the rest of the test.
// When the test ends, once the work it handed off has settled, the server has
// an unconnected client again.
func UseMqttClient(t *testing.T, c MQTT.Client) {
	t.Helper()
	guardTestState(t)
	ensureLoggers()
	mqttInit.MqttClient = c
	t.Cleanup(func() { mqttInit.MqttClient = unconnectedMqttClient() })
	settleBeforeTeardown(t)
}

// StubMqttClient gives the test a client without a broker: publishing works,
// and nothing is delivered (quietMqttClient). For a test about what the
// broker holds or delivers, SetupBroker; about what was published, RecordMqtt.
func StubMqttClient(t *testing.T) {
	t.Helper()
	UseMqttClient(t, quietMqttClient{unconnectedMqttClient()})
}

// quietMqttClient is a client without a broker that takes every publish: it
// answers at once with no error, as a broker that took it would, and delivers
// nothing. The rest is an unconnected client's. So a stubbed broker says
// nothing in the server's log, and a test that reads the log hears only the
// code under test (TestAStubbedBrokerTakesEveryPublish).
type quietMqttClient struct{ MQTT.Client }

func (quietMqttClient) Publish(string, byte, bool, interface{}) MQTT.Token { return taken{} }

// taken is a broker's answer to a publish it took: done, with no error.
type taken struct{}

var takenDone = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

func (taken) Wait() bool                     { return true }
func (taken) WaitTimeout(time.Duration) bool { return true }
func (taken) Done() <-chan struct{}          { return takenDone }
func (taken) Error() error                   { return nil }

// MqttRecorder is the server's MQTT client for a test that asks what was
// published (RecordMqtt): it keeps each publish's topic and payload, in
// order, and is otherwise StubMqttClient's client: each publish is taken at
// once and delivered nowhere. The one recorder for every test that reads
// publishes.
type MqttRecorder struct {
	MQTT.Client
	mu  sync.Mutex
	out []Published
}

// Published is one publish the server made.
type Published struct {
	Topic   string
	Payload []byte
}

// RecordMqtt makes a recorder the server's MQTT client for the rest of the
// test (UseMqttClient) and returns it.
func RecordMqtt(t *testing.T) *MqttRecorder {
	t.Helper()
	r := &MqttRecorder{Client: quietMqttClient{unconnectedMqttClient()}}
	UseMqttClient(t, r)
	return r
}

func (r *MqttRecorder) Publish(topic string, qos byte, retained bool, payload interface{}) MQTT.Token {
	var b []byte
	switch p := payload.(type) {
	case []byte:
		b = append([]byte(nil), p...)
	case string:
		b = []byte(p)
	}
	r.mu.Lock()
	r.out = append(r.out, Published{Topic: topic, Payload: b})
	r.mu.Unlock()
	return r.Client.Publish(topic, qos, retained, payload)
}

// All is every publish so far, in order.
func (r *MqttRecorder) All() []Published {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Published(nil), r.out...)
}

// Messages is the data of every typed message (models/mqtt Message: type and
// data) of type msgType published on topic so far, in order.
func (r *MqttRecorder) Messages(topic string, msgType int8) []json.RawMessage {
	var out []json.RawMessage
	for _, p := range r.All() {
		var m struct {
			Type int8            `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if p.Topic == topic && json.Unmarshal(p.Payload, &m) == nil && m.Type == msgType {
			out = append(out, m.Data)
		}
	}
	return out
}
