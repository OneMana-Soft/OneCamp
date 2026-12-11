package business

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	MQTT "github.com/eclipse/paho.mqtt.golang"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/mqttInit"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
)

// pahoToken is a publish's token that waits as paho's baseToken does
// (v1.5.1 token.go): WaitTimeout selects between its answer and a timer of
// d, so with d <= 0 and an answer in, either may win.
type pahoToken struct {
	MQTT.Token
	complete chan struct{}
	err      error
}

func (b pahoToken) WaitTimeout(d time.Duration) bool {
	timer := time.NewTimer(d)
	select {
	case <-b.complete:
		if !timer.Stop() {
			<-timer.C
		}
		return true
	case <-timer.C:
	}
	return false
}

func (b pahoToken) Done() <-chan struct{} { return b.complete }
func (b pahoToken) Error() error          { return b.err }

// slowClient is a connected broker that answers every publish at once, but
// never the ones to slow's topics, and answers fails' with an error.
type slowClient struct {
	MQTT.Client
	slow  map[string]bool
	fails map[string]error
}

func (c *slowClient) IsConnected() bool { return true }
func (c *slowClient) Publish(topic string, _ byte, _ bool, _ interface{}) MQTT.Token {
	done := make(chan struct{})
	if !c.slow[topic] {
		close(done)
	}
	return pahoToken{complete: done, err: c.fails[topic]}
}

// useSlowClient connects SendActivities to a slowClient for the test.
func useSlowClient(t *testing.T, slow []string, fails map[string]error) {
	t.Helper()
	live := mqttInit.MqttClient
	t.Cleanup(func() { mqttInit.MqttClient = live })
	c := &slowClient{slow: map[string]bool{}, fails: map[string]error{}}
	for _, u := range slow {
		c.slow[helpers.GetMqttTopicForUserActivity(u)] = true
	}
	for u, err := range fails {
		c.fails[helpers.GetMqttTopicForUserActivity(u)] = err
	}
	mqttInit.MqttClient = c
}

// shortenWait has SendActivities wait d for the broker, for the test.
func shortenWait(t *testing.T, d time.Duration) {
	t.Helper()
	was := activityWait
	t.Cleanup(func() { activityWait = was })
	activityWait = d
}

func activitiesTo(users ...string) []*mqttStruct.MqttActivity {
	acts := make([]*mqttStruct.MqttActivity, len(users))
	for i, u := range users {
		acts[i] = &mqttStruct.MqttActivity{UserUuid: u}
	}
	return acts
}

// A send the broker has answered is never reported failed, though one slow
// send used up the wait before it is looked at: a send reported failed is
// given back and sent again, so its person would be told twice.
func TestAnsweredSendsAreNotFailedAfterASlowOne(t *testing.T) {
	useSlowClient(t, []string{"u-slow"}, nil)
	shortenWait(t, 300*time.Millisecond)
	users := []string{"u-slow"}
	for i := 0; i < 40; i++ {
		users = append(users, fmt.Sprintf("u-%02d", i))
	}
	failed := SendActivities(context.Background(), activitiesTo(users...))
	if _, ok := failed["u-slow"]; !ok {
		t.Errorf("the send the broker never answered was not reported failed")
	}
	if n := len(failed) - 1; n > 0 {
		t.Errorf("%d of 40 sends the broker had answered were reported failed once the slow one used up the wait", n)
	}
}

// The wait for the broker ends at the sink's deadline: past it the outbox's
// lease is gone, and a send still waiting could no longer give its claim
// back. What didn't go by then is reported failed.
func TestSendActivitiesStopsAtItsDeadline(t *testing.T) {
	useSlowClient(t, []string{"u-slow"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	failed := SendActivities(ctx, activitiesTo("u-slow", "u-quick"))
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("SendActivities waited %s on a context with 200ms left: it must stop at the context's deadline", took.Round(time.Millisecond))
	}
	if _, ok := failed["u-slow"]; !ok {
		t.Errorf("the send still unanswered at the deadline was not reported failed: %v", failed)
	}
	if err, ok := failed["u-quick"]; ok {
		t.Errorf("the answered send was reported failed: %v", err)
	}
}

// A sink whose context is cancelled (its run given up) stops waiting at once.
func TestSendActivitiesStopsWhenItsContextIsCancelled(t *testing.T) {
	useSlowClient(t, []string{"u-slow"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	defer cancel()
	start := time.Now()
	failed := SendActivities(ctx, activitiesTo("u-slow"))
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("SendActivities waited %s after its context was cancelled at 200ms", took.Round(time.Millisecond))
	}
	if _, ok := failed["u-slow"]; !ok {
		t.Errorf("the send unanswered when the context was cancelled was not reported failed: %v", failed)
	}
}

// Each send is told apart: one the broker answered with an error fails with
// it, one it never answered fails as unanswered, and the rest went.
func TestSendActivitiesSaysWhoseDidntGoAndWhy(t *testing.T) {
	refused := errors.New("not authorized")
	useSlowClient(t, []string{"u-slow"}, map[string]error{"u-refused": refused})
	shortenWait(t, 200*time.Millisecond)
	failed := SendActivities(context.Background(), activitiesTo("u-went", "u-slow", "u-refused"))
	if !reflect.DeepEqual(failed, map[string]error{"u-slow": errNoAnswer, "u-refused": refused}) {
		t.Errorf("failed %v, want u-slow unanswered and u-refused with the broker's error", failed)
	}
}

// With no client (MqttClient nil) nothing is sent and nothing failed.
func TestSendActivitiesWithoutABrokerSendsNothing(t *testing.T) {
	live := mqttInit.MqttClient
	t.Cleanup(func() { mqttInit.MqttClient = live })
	mqttInit.MqttClient = nil
	if failed := SendActivities(context.Background(), activitiesTo("u-a")); failed != nil {
		t.Errorf("failed %v without a broker, want nil", failed)
	}
}
