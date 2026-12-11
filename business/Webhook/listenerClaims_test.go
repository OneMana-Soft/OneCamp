package business

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	webhookModel "github.com/akashc777/OneCamp/models/postgres/Webhook"
	"github.com/google/uuid"
)

// claimsInMemory is business/Outbox's claims kept in a map, SET NX under a
// lock, so of two runs racing for one claim exactly one gets it.
type claimsInMemory struct {
	mu     sync.Mutex
	held   map[string]string // event|sink|listener -> "run" or "done"
	asked  []string          // the event ids claims were asked for
	given  []string          // the listeners whose claims were given back
	claims atomic.Int32      // ClaimMany calls
}

func claimKey(id, sink, name string) string { return id + "|" + sink + "|" + name }

func (c *claimsInMemory) claim(_ context.Context, ev outboxBusiness.Event, sink string, names []string, _ time.Duration) []outboxBusiness.Claim {
	c.claims.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked = append(c.asked, ev.EventID)
	out := make([]outboxBusiness.Claim, len(names))
	for i, n := range names {
		switch c.held[claimKey(ev.EventID, sink, n)] {
		case "":
			c.held[claimKey(ev.EventID, sink, n)] = "run"
			out[i] = outboxBusiness.Mine
		case "done":
			out[i] = outboxBusiness.Had
		default:
			out[i] = outboxBusiness.Held
		}
	}
	return out
}

func (c *claimsInMemory) state(id, name string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[claimKey(id, listenersSink, name)]
}

func (c *claimsInMemory) set(id, name, v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v == "" {
		delete(c.held, claimKey(id, listenersSink, name))
		return
	}
	c.held[claimKey(id, listenersSink, name)] = v
}

func (c *claimsInMemory) gaveBack() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.given...)
}

// useClaimsInMemory puts the claims in a map for the test, and leaves only
// ls listening (seesRestricted[i] for ls[i]), with no webhook to queue for.
func useClaimsInMemory(t *testing.T, ls []EventListener, sees []bool) *claimsInMemory {
	t.Helper()
	stubReach(t)
	c := &claimsInMemory{held: map[string]string{}}
	sClaim, sSettle := claimListeners, settleListeners
	listenerMu.Lock()
	sL, sS := listeners, seesRestricted
	listeners, seesRestricted = nil, nil
	listenerMu.Unlock()
	sRead := activeOutgoingWebhooks
	t.Cleanup(func() {
		settleHeard(t) // before the seams its work reads go back
		claimListeners, settleListeners = sClaim, sSettle
		listenerMu.Lock()
		listeners, seesRestricted = sL, sS
		listenerMu.Unlock()
		activeOutgoingWebhooks = sRead
		dispatchCache.Purge()
	})
	claimListeners = c.claim
	settleListeners = func(_ context.Context, ev outboxBusiness.Event, sink string, done, back []string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, name := range done {
			c.held[claimKey(ev.EventID, sink, name)] = "done"
		}
		for _, name := range back {
			delete(c.held, claimKey(ev.EventID, sink, name))
			c.given = append(c.given, name)
		}
	}
	activeOutgoingWebhooks = func(context.Context, string, string, *uuid.UUID) ([]*webhookModel.Webhook, error) { return nil, nil }
	dispatchCache.Purge()
	for i, l := range ls {
		register(l, i < len(sees) && sees[i])
	}
	return c
}

// listenerName is the name the doors claim for the one listener registered.
func listenerName(t *testing.T) string {
	t.Helper()
	ls := currentListeners()
	if len(ls) != 1 {
		t.Fatalf("%d listeners, want 1", len(ls))
	}
	return ls[0].name
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The listeners as each package registers them (slack-23 1a): one row each,
// named for the real one, so each is shown to hear an event once.
var heardByRow sync.Map // row name -> *atomic.Int32

func countFor(name string) *atomic.Int32 {
	v, _ := heardByRow.LoadOrStore(name, new(atomic.Int32))
	return v.(*atomic.Int32)
}

func aiAgentHandleTaskAssignedForAgent(context.Context, string, map[string]interface{}) {
	countFor("aiAgentHandleTaskAssignedForAgent").Add(1)
}
func aiAgentHandleTaskCommentForAgent(context.Context, string, map[string]interface{}) {
	countFor("aiAgentHandleTaskCommentForAgent").Add(1)
}
func aiAgentHandleAgentEvent(context.Context, string, map[string]interface{}) {
	countFor("aiAgentHandleAgentEvent").Add(1)
}
func aiCoworkerHandleEvent(context.Context, string, map[string]interface{}) {
	countFor("aiCoworkerHandleEvent").Add(1)
}
func cycleStartedJoinsCycle(context.Context, string, map[string]interface{}) {
	countFor("cycleStartedJoinsCycle").Add(1)
}
func slackBridgeHandleEvent(context.Context, string, map[string]interface{}) {
	countFor("slackBridgeHandleEvent").Add(1)
}
func taskTaskToDocs(context.Context, string, map[string]interface{}) {
	countFor("taskTaskToDocs").Add(1)
}
func taskTaskToThreads(context.Context, string, map[string]interface{}) {
	countFor("taskTaskToThreads").Add(1)
}
func workflowHandleEvent(context.Context, string, map[string]interface{}) {
	countFor("workflowHandleEvent").Add(1)
}

func TestADurableEventReachesEachListenerOnce(t *testing.T) {
	rows := []struct {
		name string
		l    EventListener
		sees bool
	}{
		{"aiAgentHandleTaskAssignedForAgent", aiAgentHandleTaskAssignedForAgent, true},
		{"aiAgentHandleTaskCommentForAgent", aiAgentHandleTaskCommentForAgent, true},
		{"aiAgentHandleAgentEvent", aiAgentHandleAgentEvent, false},
		{"aiCoworkerHandleEvent", aiCoworkerHandleEvent, false},
		{"cycleStartedJoinsCycle", cycleStartedJoinsCycle, false},
		{"slackBridgeHandleEvent", slackBridgeHandleEvent, false},
		{"taskTaskToDocs", taskTaskToDocs, true},
		{"taskTaskToThreads", taskTaskToThreads, false},
		{"workflowHandleEvent", workflowHandleEvent, false},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			c := useClaimsInMemory(t, []EventListener{r.l}, []bool{r.sees})
			name := listenerName(t)
			n := countFor(r.name)
			n.Store(0)
			id := uuid.New()
			data := map[string]interface{}{"post_id": uuid.NewString(), "mention_ids": []string{"u-ai"}}
			if err := DispatchDurable(context.Background(), id, "post.created", data); err != nil {
				t.Fatalf("the first run answered %v", err)
			}
			waitUntil(t, "the first run to be heard and said done", func() bool { return n.Load() == 1 && c.state(id.String(), name) == "done" })
			if err := DispatchDurable(context.Background(), id, "post.created", data); err != nil {
				t.Errorf("a run again of a heard event answered %v, want nil", err)
			}
			time.Sleep(50 * time.Millisecond)
			if got := n.Load(); got != 1 {
				t.Errorf("%s heard one event %d times, want once", r.name, got)
			}
			c.mu.Lock()
			asked := append([]string(nil), c.asked...)
			c.mu.Unlock()
			if len(asked) != 2 || asked[0] != id.String() || asked[1] != id.String() {
				t.Errorf("claims were asked for %v, want the event's own id %s on both runs", asked, id)
			}
		})
	}
}

func TestAListenerThatPanicsGivesItsClaimBack(t *testing.T) {
	var flaky, steady atomic.Int32
	c := useClaimsInMemory(t, []EventListener{
		func(context.Context, string, map[string]interface{}) {
			if flaky.Add(1) == 1 {
				panic("the first try fails")
			}
		},
		func(context.Context, string, map[string]interface{}) { steady.Add(1) },
	}, nil)
	ls := currentListeners()
	id := uuid.New()
	if err := DispatchDurable(context.Background(), id, "post.created", map[string]interface{}{"post_id": "p-1"}); err != nil {
		t.Fatalf("the first run answered %v", err)
	}
	waitUntil(t, "the flaky listener's claim to be given back and the steady one's done", func() bool {
		return flaky.Load() == 1 && c.state(id.String(), ls[1].name) == "done" && c.state(id.String(), ls[0].name) == ""
	})
	if got := c.gaveBack(); len(got) != 1 || got[0] != ls[0].name {
		t.Errorf("claims given back %v, want only the listener that panicked (%s)", got, ls[0].name)
	}
	if err := DispatchDurable(context.Background(), id, "post.created", map[string]interface{}{"post_id": "p-1"}); err != nil {
		t.Fatalf("the retry answered %v", err)
	}
	waitUntil(t, "the retry to reach the listener that panicked", func() bool { return flaky.Load() == 2 })
	time.Sleep(50 * time.Millisecond)
	if got := steady.Load(); got != 1 {
		t.Errorf("the listener that had it heard it %d times, want once", got)
	}
}

// An event's listeners are settled in at most two waves (CR-728 F1): those
// that returned within listenerFirstSettle at once, the rest when they
// return. So when the run dies while a slow listener still runs (a worker's
// crash or restart, the hand-off's 10-min give-up), the next run reaches only
// the slow one: the quick one's claim is already done, and it isn't heard
// twice (an @mention answered twice).
func TestAQuickListenerIsSettledWhileASlowOneStillRuns(t *testing.T) {
	sFirst := listenerFirstSettle
	listenerFirstSettle = 50 * time.Millisecond
	t.Cleanup(func() { listenerFirstSettle = sFirst })
	var quick, slow atomic.Int32
	release := make(chan struct{})
	c := useClaimsInMemory(t, []EventListener{
		func(context.Context, string, map[string]interface{}) { quick.Add(1) },
		func(context.Context, string, map[string]interface{}) {
			if slow.Add(1) == 1 {
				<-release // the first run's slow listener, until the test lets it go
			}
		},
	}, nil)
	var settles atomic.Int32
	settle := settleListeners
	settleListeners = func(ctx context.Context, ev outboxBusiness.Event, sink string, done, back []string) {
		settle(ctx, ev, sink, done, back)
		settles.Add(1)
	}
	var free sync.Once
	t.Cleanup(func() { free.Do(func() { close(release) }) })
	ls := currentListeners()
	id := uuid.New()
	data := map[string]interface{}{"post_id": "p-1"}

	if err := DispatchDurable(context.Background(), id, "post.created", data); err != nil {
		t.Fatalf("the first run answered %v", err)
	}
	waitUntil(t, "the quick listener's claim to be settled done while the slow one still runs", func() bool {
		return quick.Load() == 1 && c.state(id.String(), ls[0].name) == "done"
	})
	if got := c.state(id.String(), ls[1].name); got != "run" {
		t.Errorf("the slow listener's claim is %q while it runs, want \"run\"", got)
	}

	c.set(id.String(), ls[1].name, "") // that run dies here, and the slow one's hold lapses
	if err := DispatchDurable(context.Background(), id, "post.created", data); err != nil {
		t.Fatalf("the next run answered %v", err)
	}
	waitUntil(t, "the next run to reach the slow listener and settle it", func() bool {
		return slow.Load() == 2 && c.state(id.String(), ls[1].name) == "done"
	})
	free.Do(func() { close(release) })
	waitUntil(t, "the first run's second wave", func() bool { return settles.Load() == 3 })
	if got := quick.Load(); got != 1 {
		t.Errorf("the quick listener heard the event %d times, want once: the next run reached it again", got)
	}
	if got := c.gaveBack(); len(got) != 0 {
		t.Errorf("claims given back %v, want none: no listener panicked", got)
	}
}

// A listener that panics after listenerFirstSettle, in the second wave, is
// counted as panicked too (CR-766 F2): hear says so, so the hand-off door
// doesn't ack an entry that listener never heard, and its claim is given back
// for the retry, while the quick one's stays done.
func TestAListenerThatPanicsAfterTheFirstSettleIsCounted(t *testing.T) {
	sFirst := listenerFirstSettle
	listenerFirstSettle = 20 * time.Millisecond
	t.Cleanup(func() { listenerFirstSettle = sFirst })
	release := make(chan struct{})
	c := useClaimsInMemory(t, []EventListener{
		func(context.Context, string, map[string]interface{}) {},
		func(context.Context, string, map[string]interface{}) {
			<-release // until the first wave is settled without it
			panic("the slow listener fails after the first settle")
		},
	}, nil)
	var free sync.Once
	t.Cleanup(func() { free.Do(func() { close(release) }) })
	var settles atomic.Int32
	settle := settleListeners
	settleListeners = func(ctx context.Context, ev outboxBusiness.Event, sink string, done, back []string) {
		settle(ctx, ev, sink, done, back)
		if settles.Add(1) == 1 {
			free.Do(func() { close(release) })
		}
	}
	ls := currentListeners()
	once := uuid.NewString()
	run, held := claimed(context.Background(), once, ls)
	if len(run) != 2 || held != 0 {
		t.Fatalf("claimed %d to run and %d held, want both to run", len(run), held)
	}

	if got := hear(context.Background(), once, run, "post.created", map[string]interface{}{"post_id": "p-1"}, "business/Webhook/listenerClaims_test"); got != 1 {
		t.Errorf("hear counted %d panicked, want 1: the listener that panicked in the second wave", got)
	}
	if got := settles.Load(); got != 2 {
		t.Errorf("hear settled in %d round trips, want 2: the quick one, then the one that panicked", got)
	}
	if got := c.gaveBack(); len(got) != 1 || got[0] != ls[1].name {
		t.Errorf("claims given back %v, want only the listener that panicked (%s)", got, ls[1].name)
	}
	if got := c.state(once, ls[0].name); got != "done" {
		t.Errorf("the quick listener's claim is %q, want \"done\"", got)
	}
}

func TestAHeldInProcessListenerIsRetriedNotDropped(t *testing.T) {
	var heard atomic.Int32
	c := useClaimsInMemory(t, []EventListener{func(context.Context, string, map[string]interface{}) { heard.Add(1) }}, nil)
	name := listenerName(t)
	id := uuid.New()
	data := map[string]interface{}{"post_id": "p-1"}

	c.set(id.String(), name, "run") // another run is hearing it, or died doing so
	if err := DispatchDurable(context.Background(), id, "post.created", data); !errors.Is(err, errListenerHeld) {
		t.Errorf("an event whose listener another run holds answered %v, want errListenerHeld, to be run again", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := heard.Load(); got != 0 {
		t.Fatalf("a held listener heard it %d times, want 0", got)
	}

	c.set(id.String(), name, "done") // that run heard it
	if err := DispatchDurable(context.Background(), id, "post.created", data); err != nil {
		t.Errorf("an event its listener had answered %v, want nil", err)
	}
	c.set(id.String(), name, "") // that run died, and its hold lapsed
	if err := DispatchDurable(context.Background(), id, "post.created", data); err != nil {
		t.Errorf("an event whose hold lapsed answered %v, want nil", err)
	}
	waitUntil(t, "the lapsed listener to hear it", func() bool { return heard.Load() == 1 })
	time.Sleep(50 * time.Millisecond)
	if got := heard.Load(); got != 1 {
		t.Errorf("the listener heard it %d times, want once", got)
	}
}

func TestAFreshEventMakesNoClaim(t *testing.T) {
	var heard atomic.Int32
	c := useClaimsInMemory(t, []EventListener{func(context.Context, string, map[string]interface{}) { heard.Add(1) }}, nil)
	DispatchEvent(context.Background(), "post.created", map[string]interface{}{"post_id": "p-1"})
	waitUntil(t, "the listener to hear it", func() bool { return heard.Load() == 1 })
	if n := c.claims.Load(); n != 0 {
		t.Errorf("an event whose id was made for this run alone asked %d claims, want none (no Redis call)", n)
	}
}

func TestOverlappingRunsActOnce(t *testing.T) {
	var entered atomic.Int32
	release := make(chan struct{})
	useClaimsInMemory(t, []EventListener{func(context.Context, string, map[string]interface{}) {
		entered.Add(1)
		<-release
	}}, nil)
	defer close(release)
	id := uuid.New()
	errs := make(chan error, 2)
	var start sync.WaitGroup
	start.Add(1)
	for i := 0; i < 2; i++ {
		go func() {
			start.Wait()
			errs <- DispatchDurable(context.Background(), id, "post.created", map[string]interface{}{"post_id": "p-1"})
		}()
	}
	start.Done()
	held := 0
	for i := 0; i < 2; i++ {
		if err := <-errs; errors.Is(err, errListenerHeld) {
			held++
		} else if err != nil {
			t.Errorf("a run answered %v", err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if got := entered.Load(); got != 1 {
		t.Errorf("two overlapping runs of one event ran its listener %d times, want once", got)
	}
	if held != 1 {
		t.Errorf("%d runs said the listener was held, want the one that lost the claim", held)
	}
}

// Every durable path hands the door its stored event id: these are all of
// them, and each has a test that it passes the outbox event's own id
// (business/Post postSinks_test.go, business/Chat chatSinks_test.go,
// business/Task taskWebhooks_test.go); DispatchDurable passes it to the
// claim (TestADurableEventReachesEachListenerOnce). A new one fails here
// until it is added with its test.
func TestEveryDurablePathIsKnown(t *testing.T) {
	root := filepath.Join("..", "..")
	var found []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "vendor" || n == "node_modules" || strings.HasPrefix(n, ".") && p != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "webhookBusiness.DispatchDurable") {
			rel, _ := filepath.Rel(root, p)
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	want := []string{"business/Chat/chatBusiness.go", "business/Post/postSinks.go", "business/Task/taskWebhooks.go"}
	if strings.Join(found, ",") != strings.Join(want, ",") {
		t.Errorf("durable paths %v, want %v: a new one needs a test that it passes the outbox event's own id", found, want)
	}
}

// A worker that died holding listeners' claims gives way before the hand-off
// delivers its entry for the last time, and before the outbox stops trying a
// durable event again: a later try runs those listeners.
func TestTheListenerHoldIsShorterThanTheHandOffsLastRedelivery(t *testing.T) {
	var last time.Duration
	for n := int64(1); n < handoffAttempts; n++ {
		last += handoffBackoff(n)
	}
	if listenerHold >= last {
		t.Errorf("listenerHold %v isn't shorter than the hand-off's last redelivery, %v after the first: a worker that died holding a claim would leave its listener unheard", listenerHold, last)
	}
	if h := outboxBusiness.RetryHorizon(); listenerHold >= h {
		t.Errorf("listenerHold %v isn't shorter than the outbox's retry horizon %v: an in-process run that died holding a claim would leave its listener unheard", listenerHold, h)
	}
	// hear's first wave is settled while the claims still hold, and well inside
	// the 15 s a stopping server gives its background work to settle
	// (cmd/server/main.go's helpers.SettleBackground(15 * time.Second)), so a
	// quick listener's claim is kept before the process goes (CR-766 F2).
	if listenerFirstSettle >= listenerHold || listenerFirstSettle > 10*time.Second {
		t.Errorf("listenerFirstSettle %v isn't under listenerHold %v and at most 10 s: a run that stops would leave its quick listeners' claims to lapse, and they'd hear the event again", listenerFirstSettle, listenerHold)
	}
}
