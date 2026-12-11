//go:build integration
// +build integration

package integration_test

// A server split into an api and workers, against real Redis (BE-BUG-9).
//
// Every event listener (agents, the AI coworker, workflows, the Slack bridge)
// registers with the background loops, which an api-only server never runs, so
// the events its requests raised reached nobody. Now such a server hands each
// event to the workers through a Redis stream, and they run their listeners on
// it:
//   - nothing runs where the event was raised, and it waits for a worker;
//   - a worker's listener gets it with its data, and with where it came from
//     (a GitHub change is never taken to be a member's ask);
//   - a task a batch just made reaches it marked open, so the worker reads no
//     restriction of it (the A4 cost fix's mark);
//   - a listener that fails is tried again, and one that already had the
//     event doesn't get it twice;
//   - the system check says whether a worker is taking events.
//
// One process plays both parts: hand-off on is the api, the drain is the
// worker.
//
// Run: go test -tags=integration ./tests/integration/ -run TestEventsCrossFromAnAPIServerToAWorker -v

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestEventsCrossFromAnAPIServerToAWorker(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err) // outgoing webhooks are read from Postgres on every dispatch
	}
	integration.SetupRedis(t)
	rdb := redisInit.RedisClient

	marker := uuid.NewString()
	type heard struct {
		kind   string
		data   map[string]interface{}
		github bool
		open   bool // the event's task is marked open (helpers.WithOpenTasks)
	}
	var mu sync.Mutex
	var steady []heard // every event of this test the steady listener had
	var flakyTries, flakyDone atomic.Int32
	// The two listeners a worker runs, each ignoring other tests' events.
	webhookBusiness.RegisterEventListener(func(c context.Context, kind string, data map[string]interface{}) {
		if data["marker"] != marker {
			return
		}
		task, _ := data["task_id"].(string)
		mu.Lock()
		steady = append(steady, heard{kind, data, helpers.IsGitHubOrigin(c), helpers.TasksOpen(c, task)})
		mu.Unlock()
	})
	webhookBusiness.RegisterEventListener(func(_ context.Context, kind string, data map[string]interface{}) {
		if data["marker"] != marker || kind != "post.updated" {
			return
		}
		if flakyTries.Add(1) == 1 {
			panic("the first try fails")
		}
		flakyDone.Add(1)
	})
	steadyHeard := func(kind string) []heard {
		mu.Lock()
		defer mu.Unlock()
		var out []heard
		for _, h := range steady {
			if h.kind == kind {
				out = append(out, h)
			}
		}
		return out
	}

	undo := webhookBusiness.HandEventsToWorkers()
	defer undo()

	t.Run("an event raised on the api waits for a worker", func(t *testing.T) {
		webhookBusiness.DispatchEvent(helpers.WithGitHubOrigin(ctx), "post.created", map[string]interface{}{
			"marker": marker, "post_id": "p-1", "mention_ids": []string{"0x1", "u-2"},
		})
		time.Sleep(300 * time.Millisecond)
		if got := steadyHeard("post.created"); len(got) != 0 {
			t.Fatalf("a listener ran where the event was raised: %+v", got)
		}
		if n, err := rdb.XLen(ctx, "events:handoff").Result(); err != nil || n != 1 {
			t.Fatalf("%d events waiting (err %v), want 1", n, err)
		}
	})

	drainCtx, stopDrain := context.WithCancel(ctx)
	defer stopDrain()
	webhookBusiness.StartEventDrain(drainCtx)

	t.Run("a worker's listener gets it, with where it came from", func(t *testing.T) {
		waitFor(t, "the worker to run the event", func() bool { return len(steadyHeard("post.created")) == 1 })
		h := steadyHeard("post.created")[0]
		ids, _ := h.data["mention_ids"].([]interface{})
		if h.data["post_id"] != "p-1" || len(ids) != 2 || ids[0] != "0x1" || ids[1] != "u-2" {
			t.Errorf("data %#v", h.data)
		}
		if !h.github {
			t.Error("a change from GitHub reached the listener as a member's")
		}
		waitFor(t, "the event to be acknowledged", func() bool {
			p, err := rdb.XPending(ctx, "events:handoff", "listeners").Result()
			return err == nil && p.Count == 0
		})
	})

	t.Run("a task a batch just made reaches it marked open", func(t *testing.T) {
		made := uuid.New()
		webhookBusiness.DispatchEvent(helpers.WithOpenTasks(ctx, made), "task.created", map[string]interface{}{"marker": marker, "task_id": made.String()})
		waitFor(t, "the worker to run the task's event", func() bool { return len(steadyHeard("task.created")) == 1 })
		if !steadyHeard("task.created")[0].open {
			t.Error("the batch's task reached the worker unmarked, so its restriction is read again there")
		}
		waitFor(t, "the event to be acknowledged", func() bool {
			p, err := rdb.XPending(ctx, "events:handoff", "listeners").Result()
			return err == nil && p.Count == 0
		})
	})

	t.Run("a listener that fails is tried again, and only it", func(t *testing.T) {
		webhookBusiness.DispatchEvent(ctx, "post.updated", map[string]interface{}{"marker": marker, "post_id": "p-1"})
		// The retry waits out its backoff (10 s) and the next sweep (5 s).
		waitLong(t, "the failing listener's second try", 40*time.Second, func() bool { return flakyDone.Load() == 1 })
		if n := flakyTries.Load(); n != 2 {
			t.Errorf("the failing listener ran %d times, want 2", n)
		}
		if got := steadyHeard("post.updated"); len(got) != 1 {
			t.Errorf("the listener that had it ran %d times, want once", len(got))
		}
		waitFor(t, "the event to be acknowledged", func() bool {
			p, err := rdb.XPending(ctx, "events:handoff", "listeners").Result()
			return err == nil && p.Count == 0
		})
		if keys, _ := rdb.Keys(ctx, "events:handoff:done:*").Result(); len(keys) != 0 {
			t.Errorf("left %v behind", keys)
		}
	})

	check := func() helpers.SystemCheckResult {
		for _, r := range helpers.RunSystemChecks(ctx, 3*time.Second) {
			if r.Name == "event-listeners" {
				return r
			}
		}
		t.Fatal("no event-listeners check")
		return helpers.SystemCheckResult{}
	}
	t.Run("the system check says whether a worker takes events", func(t *testing.T) {
		if r := check(); !r.Healthy {
			t.Fatalf("unhealthy with a worker taking events: %s", r.Detail)
		}
		stopDrain()
		time.Sleep(6 * time.Second) // past one sweep, so the drain is gone
		if err := rdb.Del(ctx, "events:handoff:alive").Err(); err != nil {
			t.Fatal(err)
		}
		if r := check(); r.Healthy {
			t.Fatal("healthy with no worker taking events")
		}
	})
}

// waitLong is waitFor with a deadline of the caller's.
func waitLong(t *testing.T, what string, within time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// An event the outbox runs again is handed to the workers again: a new entry
// with the same event id. Each listener hears it once; a run again while a
// listener is still hearing it leaves its entry pending until that run says
// done, and is then acknowledged without running it again (slack-23 1a).
func TestADurableEventReachesEachWorkerListenerOnce(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	rdb := redisInit.RedisClient

	marker := uuid.NewString()
	var steady, slow atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	defer letGo()
	webhookBusiness.RegisterEventListener(func(_ context.Context, kind string, data map[string]interface{}) {
		if data["marker"] == marker && kind == "post.created" {
			steady.Add(1)
		}
	})
	webhookBusiness.RegisterEventListener(func(_ context.Context, kind string, data map[string]interface{}) {
		if data["marker"] == marker && kind == "post.updated" {
			slow.Add(1)
			<-release
		}
	})
	undo := webhookBusiness.HandEventsToWorkers()
	defer undo()
	drainCtx, stopDrain := context.WithCancel(ctx)
	defer stopDrain()
	webhookBusiness.StartEventDrain(drainCtx)
	pending := func() int64 {
		p, err := rdb.XPending(ctx, "events:handoff", "listeners").Result()
		if err != nil {
			return -1
		}
		return p.Count
	}

	t.Run("run again, each listener hears it once", func(t *testing.T) {
		id := uuid.New()
		for try := 1; try <= 2; try++ {
			if err := webhookBusiness.DispatchDurable(ctx, id, "post.created", map[string]interface{}{"marker": marker, "post_id": "p-1"}); err != nil {
				t.Fatalf("run %d answered %v", try, err)
			}
			waitFor(t, "the entry to be heard and acknowledged", func() bool { return steady.Load() >= 1 && pending() == 0 })
		}
		time.Sleep(300 * time.Millisecond)
		if n := steady.Load(); n != 1 {
			t.Errorf("a listener heard one event run twice %d times, want once", n)
		}
	})

	t.Run("a run again while a listener still hears it waits for it", func(t *testing.T) {
		id := uuid.New()
		data := map[string]interface{}{"marker": marker, "post_id": "p-2"}
		if err := webhookBusiness.DispatchDurable(ctx, id, "post.updated", data); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the slow listener to start", func() bool { return slow.Load() == 1 })
		if err := webhookBusiness.DispatchDurable(ctx, id, "post.updated", data); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if n := pending(); n != 2 {
			t.Errorf("%d entries pending while the first run still hears it, want 2 (the run again waits)", n)
		}
		if n := slow.Load(); n != 1 {
			t.Errorf("the slow listener heard it %d times while its first run held it, want once", n)
		}
		letGo()
		waitLong(t, "both entries to be acknowledged", 40*time.Second, func() bool { return pending() == 0 })
		if n := slow.Load(); n != 1 {
			t.Errorf("the slow listener heard one event %d times, want once", n)
		}
	})
}

// Two runs of one event at once in a process that runs its listeners: one
// claims each listener, the other says the event isn't heard yet (slack-23
// 1a N2), on Redis.
func TestTwoOverlappingRunsOfADurableEventClaimOnce(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)

	marker := uuid.NewString()
	var entered atomic.Int32
	release := make(chan struct{})
	defer close(release)
	webhookBusiness.RegisterEventListener(func(_ context.Context, _ string, data map[string]interface{}) {
		if data["marker"] == marker {
			entered.Add(1)
			<-release
		}
	})
	id := uuid.New()
	errs := make(chan error, 2)
	var start sync.WaitGroup
	start.Add(1)
	for i := 0; i < 2; i++ {
		go func() {
			start.Wait()
			errs <- webhookBusiness.DispatchDurable(ctx, id, "post.created", map[string]interface{}{"marker": marker})
		}()
	}
	start.Done()
	failed := 0
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			failed++
		}
	}
	time.Sleep(300 * time.Millisecond)
	if n := entered.Load(); n != 1 {
		t.Errorf("two overlapping runs ran the listener %d times, want once", n)
	}
	if failed != 1 {
		t.Errorf("%d runs answered an error, want the one that found the listener held, to be run again", failed)
	}
}
