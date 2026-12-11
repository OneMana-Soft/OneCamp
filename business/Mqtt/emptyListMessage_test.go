package business

import (
	"encoding/json"
	"testing"

	"github.com/akashc777/OneCamp/initializers/mqttInit"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
)

// BH1-C1 (V-1485): a live message is read by the same web code as the answer
// it updates, so a nil list in it goes out as [] too, never null. publishTo is
// every Publish*'s one marshal; a call state built with no People stands for
// any of them.
func TestALiveMessageSendsANilListAsEmpty(t *testing.T) {
	live := mqttInit.MqttClient
	t.Cleanup(func() { mqttInit.MqttClient = live })
	c := &recordingClient{}
	mqttInit.MqttClient = c
	PublishCallState(&mqttStruct.MqttCallState{Session: "s-1", ResourceKind: mqttStruct.CONVERSATION_KIND_CHANNEL, ResourceID: "c-1"})
	if len(c.sent) != 1 {
		t.Fatalf("sent %d messages, want 1", len(c.sent))
	}
	var got struct {
		Data struct {
			People json.RawMessage `json:"people"`
		} `json:"data"`
	}
	if err := json.Unmarshal(c.sent[0].payload, &got); err != nil {
		t.Fatalf("the message isn't JSON: %v: %s", err, c.sent[0].payload)
	}
	if string(got.Data.People) != "[]" {
		t.Fatalf("people went as %s, want []", got.Data.People)
	}
}
