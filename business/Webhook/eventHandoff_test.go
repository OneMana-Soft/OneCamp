package business

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/google/uuid"
)

// crossing is ev as a worker reads it: written as JSON and read back.
func crossing(t *testing.T, ev handedOffEvent) handedOffEvent {
	t.Helper()
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var back handedOffEvent
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	return back
}

// What a listener reads from the dispatching context survives the crossing:
// an agent run must not be taken to be asked for by a member when the words
// came from GitHub or a public form (business/AIAgent eventAsker).
func TestHandoffKeepsWhereAnEventCameFrom(t *testing.T) {
	ctx := helpers.WithAgentWrite(helpers.WithPublicSubmission(helpers.WithGitHubOrigin(context.Background())))
	back := crossing(t, handedOff(ctx, "post.created", nil, ""))
	got := back.context(time.Now())
	if !helpers.IsGitHubOrigin(got) || !helpers.IsPublicSubmission(got) || !helpers.IsAgentWrite(got) {
		t.Fatalf("origin %+v came back as github=%v public=%v agent=%v", back.Origin,
			helpers.IsGitHubOrigin(got), helpers.IsPublicSubmission(got), helpers.IsAgentWrite(got))
	}
	plain := crossing(t, handedOff(context.Background(), "post.created", nil, "")).context(time.Now())
	if helpers.IsGitHubOrigin(plain) || helpers.IsPublicSubmission(plain) || helpers.IsAgentWrite(plain) {
		t.Fatal("a member's event gained an origin on the way")
	}
}

// An event dispatched through an API token reaches the workers' listeners as
// a token's, so an AI teammate it gives a task is held to a member's powers
// there as in one process (business/AIAgent queueTaskWork; HANDOFF-MARK, CR
// 4888): both the token's id the API token middleware sets and the mark of
// work a token asked for. A member's event in the app stays a member's.
func TestHandoffKeepsThatATokenDispatchedTheEvent(t *testing.T) {
	data := map[string]interface{}{"task_id": uuid.NewString(), "assignee_id": "bot-1"}
	for name, ctx := range map[string]context.Context{
		"a token's call":         context.WithValue(context.Background(), helpers.ApiTokenIDContextKey, uuid.NewString()),
		"work a token asked for": helpers.WithActsThroughToken(context.Background()),
	} {
		if got := crossing(t, handedOff(ctx, "task.assigned", data, "")).context(time.Now()); !helpers.ActsThroughToken(got) {
			t.Errorf("%s reached the workers' listeners as a member's own", name)
		}
	}
	if helpers.ActsThroughToken(crossing(t, handedOff(context.Background(), "task.assigned", data, "")).context(time.Now())) {
		t.Error("a member's assignment reached the workers as a token's")
	}
}

// An entry an api of the build before wrote (version 1) still reads as it
// did: where its words came from, its action and its task's open mark, and
// no token, which it never said (handedOffEvent.Origin).
func TestAVersionOneEntryReadsAsItDid(t *testing.T) {
	task := uuid.New()
	at := time.Now().UTC()
	raw := `{"v":1,"kind":"task.assigned","at":"` + at.Format(time.RFC3339Nano) + `","origin":{"github":true,"public_submission":true,` +
		`"agent_write":true,"action":"bulk-1"},"open_task":"` + task.String() + `","data":{"task_id":"` + task.String() + `"}}`
	var ev handedOffEvent
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	ctx := ev.context(at.Add(time.Second))
	if id, _ := helpers.OriginOf(ctx); !helpers.IsGitHubOrigin(ctx) || helpers.SubmissionDoor(ctx) != helpers.FormDoor ||
		!helpers.IsAgentWrite(ctx) || id != "bulk-1" || !helpers.TasksOpen(ctx, task.String()) {
		t.Errorf("a version 1 entry came back as github=%v door=%q agent=%v action=%q open=%v", helpers.IsGitHubOrigin(ctx),
			helpers.SubmissionDoor(ctx), helpers.IsAgentWrite(ctx), id, helpers.TasksOpen(ctx, task.String()))
	}
	if helpers.ActsThroughToken(ctx) {
		t.Error("a version 1 entry, which says nothing of a token, was taken for a token's")
	}
	if helpers.TasksOpen(ev.context(at.Add(handoffOpenFor+time.Second)), task.String()) {
		t.Error("a version 1 entry that waited past handoffOpenFor still marks its task open")
	}
}

// The action an event is one of (helpers.WithOrigin: a bulk change) crosses
// to the workers, so the rule runs its events set going there are still told
// together (business/Task's Urgent window); an event of no action gains none.
func TestHandoffKeepsTheActionAnEventIsOneOf(t *testing.T) {
	back := crossing(t, handedOff(helpers.WithOrigin(context.Background(), "bulk-1"), "task.status_changed", nil, ""))
	if id, ok := helpers.OriginOf(back.context(time.Now())); !ok || id != "bulk-1" {
		t.Fatalf("the action came back as %q %v from %+v", id, ok, back.Origin)
	}
	if _, ok := helpers.OriginOf(crossing(t, handedOff(context.Background(), "task.status_changed", nil, "")).context(time.Now())); ok {
		t.Fatal("an event of no action gained one on the way")
	}
}

// A follow-up to the A4 cost fix (CR-9): the mark on a task a batch just made
// (helpers.WithOpenTasks) didn't cross, so a split install's workers read each
// created task's restriction twice. The event's own task's mark crosses, and
// holds only while the entry is fresh: a worker that takes it later reads the
// restriction, which may have been set while the entry waited.
func TestABatchsTaskCrossesOpenWhileItsEntryIsFresh(t *testing.T) {
	made, other := uuid.New(), uuid.New()
	batch := helpers.WithOpenTasks(context.Background(), made, other)
	cross := func(ctx context.Context, data map[string]interface{}) handedOffEvent {
		t.Helper()
		return crossing(t, handedOff(ctx, "task.created", data, ""))
	}

	ev := cross(batch, map[string]interface{}{"task_id": made.String()})
	at := ev.At
	if !helpers.TasksOpen(ev.context(at.Add(time.Second)), made.String()) {
		t.Error("a fresh entry's task isn't marked open, so the workers read its restriction again")
	}
	if helpers.TasksOpen(ev.context(at.Add(time.Second)), other.String()) {
		t.Error("another task of the batch crossed with this event")
	}
	if helpers.TasksOpen(ev.context(at.Add(handoffOpenFor+time.Second)), made.String()) {
		t.Error("an entry that waited past handoffOpenFor still marks its task open")
	}
	for name, e := range map[string]handedOffEvent{
		"a task the batch didn't make": cross(batch, map[string]interface{}{"task_id": uuid.NewString()}),
		"an event that names no task":  cross(batch, map[string]interface{}{"post_id": "p1"}),
		"an event of no batch":         cross(context.Background(), map[string]interface{}{"task_id": made.String()}),
	} {
		if len(e.Origin.OpenTasks) != 0 || helpers.TasksOpen(e.context(e.At), made.String()) {
			t.Errorf("%s crossed as open (%v)", name, e.Origin.OpenTasks)
		}
	}
}

// The event's data arrives as JSON, which every listener reads: a list as
// []interface{} of strings (mentionIDsFromEvent, toStringSlice, mentionsBot),
// a flag as a bool.
func TestHandoffDataReadsAsListenersExpect(t *testing.T) {
	data := map[string]interface{}{"post_id": "p1", "mention_ids": []string{"0x1", "u-2"}, "merged": true}
	b, err := json.Marshal(handedOffEvent{V: 1, Kind: "post.created", Data: data})
	if err != nil {
		t.Fatal(err)
	}
	var back handedOffEvent
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	ids, ok := back.Data["mention_ids"].([]interface{})
	if !ok || len(ids) != 2 || ids[0] != "0x1" || ids[1] != "u-2" {
		t.Fatalf("mention_ids came back as %#v", back.Data["mention_ids"])
	}
	if merged, _ := back.Data["merged"].(bool); !merged || back.Data["post_id"] != "p1" {
		t.Fatalf("data came back as %#v", back.Data)
	}
}

func TestHandoffBackoffDoublesToItsCeiling(t *testing.T) {
	want := map[int64]time.Duration{0: 10 * time.Second, 1: 10 * time.Second, 2: 20 * time.Second, 3: 40 * time.Second, 6: 320 * time.Second, 7: 10 * time.Minute, 40: 10 * time.Minute}
	for n, d := range want {
		if got := handoffBackoff(n); got != d {
			t.Errorf("after %d deliveries wait %s, want %s", n, got, d)
		}
	}
}

func listenerA(context.Context, string, map[string]interface{}) {}
func listenerB(context.Context, string, map[string]interface{}) {}

// A worker that takes an event over knows which listeners had it by name, so
// the name is the function's, the same in every process of one build.
func TestListenersAreNamedByTheirFunction(t *testing.T) {
	listenerMu.Lock()
	saved := listeners
	listeners = []EventListener{listenerA, listenerB, listenerA}
	listenerMu.Unlock()
	t.Cleanup(func() {
		listenerMu.Lock()
		listeners = saved
		listenerMu.Unlock()
	})

	got := currentListeners()
	if len(got) != 3 {
		t.Fatalf("%d listeners", len(got))
	}
	a, b, a2 := got[0].name, got[1].name, got[2].name
	if !strings.HasSuffix(a, "/business/Webhook.listenerA") || !strings.HasSuffix(b, "/business/Webhook.listenerB") || a2 != a+"#2" {
		t.Fatalf("named %q, %q, %q", a, b, a2)
	}
}

// Only a process that hands its events over sends them anywhere; one that
// does never runs its own listeners as well, which would run them twice.
func TestAProcessHandsOverOrRunsItsListenersNeverBoth(t *testing.T) {
	ran := make(chan string, 4)
	listenerMu.Lock()
	saved := listeners
	listeners = []EventListener{func(_ context.Context, kind string, _ map[string]interface{}) { ran <- kind }}
	listenerMu.Unlock()
	t.Cleanup(func() {
		listenerMu.Lock()
		listeners = saved
		listenerMu.Unlock()
	})
	savedRedis := redisInit.RedisClient
	redisInit.RedisClient = nil // a hand-off that fails says so, and runs nothing here
	t.Cleanup(func() { redisInit.RedisClient = savedRedis })

	notifyEventListeners(context.Background(), "post.created", map[string]interface{}{}, "")
	select {
	case kind := <-ran:
		if kind != "post.created" {
			t.Fatalf("ran %s", kind)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a process that runs its listeners didn't")
	}

	undo := HandEventsToWorkers()
	defer undo()
	notifyEventListeners(context.Background(), "post.created", map[string]interface{}{}, "")
	select {
	case kind := <-ran:
		t.Fatalf("ran %s here as well as handing it over", kind)
	case <-time.After(200 * time.Millisecond):
	}
	if err := probeEventHandoff(context.Background()); err == nil {
		t.Fatal("the system check passed a split server with no way to reach a worker")
	}
	undo()
	if err := probeEventHandoff(context.Background()); err != nil {
		t.Fatalf("the system check failed a server that runs its own listeners: %v", err)
	}
}

// An event dispatched on a context that holds the server's own read
// (helpers.WithSystemRead) reaches no listener with it, in one process or on
// the workers: it is a read site's word that it reads with no one's access,
// never the event's, and a listener's gates (business/AIAgent
// originCanAddressSurface) would read past a task's access checks with it
// (CODE-REVIEWER-884 item 1). The Work Feed's Outbox entries carry none
// either (business/WorkFeed TestAWriteUnderTheServersOwnReadRunsItsSinksWithoutIt).
func TestNoListenerHearsAnEventWithTheServersOwnRead(t *testing.T) {
	ctx := helpers.WithSystemRead(helpers.WithGitHubOrigin(context.Background()))
	data := map[string]interface{}{"task_id": uuid.NewString()}

	heard := make(chan [2]bool, 1)
	listenerMu.Lock()
	savedL, savedS := listeners, seesRestricted
	listeners, seesRestricted = nil, nil
	listenerMu.Unlock()
	savedR := restrictedTaskEvent
	t.Cleanup(func() {
		listenerMu.Lock()
		listeners, seesRestricted = savedL, savedS
		listenerMu.Unlock()
		restrictedTaskEvent = savedR
	})
	restrictedTaskEvent = func(context.Context, map[string]interface{}) bool { return false }
	RegisterEventListener(func(ctx context.Context, _ string, _ map[string]interface{}) {
		heard <- [2]bool{helpers.IsSystemRead(ctx), helpers.IsGitHubOrigin(ctx)}
	})
	if err := notifyEventListeners(ctx, "task.updated", data, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-heard:
		if got[0] {
			t.Error("a listener in this process heard the event with the server's own read")
		}
		if !got[1] {
			t.Error("a listener in this process lost the event's GitHub mark with the read")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the listener wasn't told")
	}

	entry := handedOff(ctx, "task.updated", data, "")
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "system_read") {
		t.Errorf("the hand-off's entry carries the server's own read: %s", raw)
	}
	if got := crossing(t, entry).context(time.Now()); helpers.IsSystemRead(got) || !helpers.IsGitHubOrigin(got) {
		t.Errorf("the workers' listeners hear the event with system read %v and GitHub %v, want false and true",
			helpers.IsSystemRead(got), helpers.IsGitHubOrigin(got))
	}
}
