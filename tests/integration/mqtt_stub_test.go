//go:build integration
// +build integration

package integration_test

// A stubbed broker is quiet. StubMqttClient said "publishing works, and
// nothing is delivered", but the client it put in refused every publish ("not
// Connected"), and publishTo logs a refusal: a test that read the log heard
// the stub. One dropped every line with "mqtt" in it, and when the publishers'
// log line stopped naming the package (one publishTo for all of them) the
// stub's refusals got through and failed it on every CI run; the filter also
// hid any writer's error that named the broker. Now the stub, and the
// recorder, take every publish at once with no error, and no test that reads
// the log filters it by the broker's words
// (TestNoTestFiltersTheLogByTheBrokersWords).

import (
	"context"
	"log/slog"
	"testing"

	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/mqttInit"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	"github.com/akashc777/OneCamp/tests/integration"
)

// TestAStubbedBrokerTakesEveryPublish: under StubMqttClient, and RecordMqtt,
// a publish is answered at once with no error, the server's sends that wait
// for the broker hear that nothing failed, and its publishers log nothing.
func TestAStubbedBrokerTakesEveryPublish(t *testing.T) {
	for _, c := range []struct {
		name string
		use  func(*testing.T)
	}{
		{"StubMqttClient", integration.StubMqttClient},
		{"RecordMqtt", func(t *testing.T) { integration.RecordMqtt(t) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			logged := &errorLines{}
			was := helpers.Logger
			helpers.Logger = slog.New(logged)
			t.Cleanup(func() { helpers.Logger = was })
			c.use(t)

			res := mqttInit.MqttClient.Publish("message/stubbed", 1, false, []byte(`{}`))
			select {
			case <-res.Done():
			default:
				t.Fatal("the stubbed broker didn't answer a publish at once")
			}
			if err := res.Error(); err != nil {
				t.Fatalf("the stubbed broker refused a publish: %v", err)
			}
			if failed := mqttBusiness.SendActivities(context.Background(), []*mqttStruct.MqttActivity{{UserUuid: "stubbed"}}); len(failed) != 0 {
				t.Fatalf("sends through the stubbed broker failed: %v", failed)
			}
			mqttBusiness.PublishChannelUpdate("stubbed", "renamed")
			integration.Settle(t)
			if lines := logged.take(); len(lines) != 0 {
				t.Fatalf("a publish through the stubbed broker logged errors: %q", lines)
			}
		})
	}
}
