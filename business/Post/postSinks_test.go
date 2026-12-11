package business

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
	"github.com/google/uuid"
)

// slack-23 H1: a post's events go to the listeners and webhooks as the outbox
// event's own id, the same on every run (business/Hooks keeps one delivery per
// webhook and event), and a queue that fails is the sink's failure, so the
// outbox runs it again.

// stubPostQueue records the id each run queues the event as: a dispatch that
// isn't durable makes a fresh one every time; fail is the durable queue's
// answer.
func stubPostQueue(t *testing.T, fail error) *[]uuid.UUID {
	t.Helper()
	prevDurable, prevEvent := dispatchPostDurable, dispatchPost
	t.Cleanup(func() { dispatchPostDurable, dispatchPost = prevDurable, prevEvent })
	var ids []uuid.UUID
	dispatchPost = func(context.Context, string, interface{}) { ids = append(ids, uuid.New()) }
	dispatchPostDurable = func(_ context.Context, id uuid.UUID, _ string, _ map[string]interface{}) error {
		ids = append(ids, id)
		return fail
	}
	return &ids
}

func postEvent(g goldenPost) outboxBusiness.Event {
	return outboxBusiness.Event{EventID: uuid.NewString(), Topic: MessageTopic, Kind: MessageCreated, Key: "channel:c-launch",
		Entities: map[string]string{"message": g.id.String(), "conversation": "c-launch", "kind": "channel"}, Attempt: 1}
}

func TestPostEventsSinkRetriesWhenTheQueueFails(t *testing.T) {
	g := newGolden()
	recordSinks(t, g.stored("<p>the plan</p>", nil), nil)
	down := errors.New("the webhook queue is down")
	stubPostQueue(t, down)
	if err := eventsSink(context.Background(), postEvent(g)); !errors.Is(err, down) {
		t.Fatalf("the events sink said %v when its queue failed, want that failure so the outbox runs it again", err)
	}
}

func TestAPostEventRunTwiceQueuesOneDelivery(t *testing.T) {
	g := newGolden()
	recordSinks(t, g.stored("<p>the plan</p>", nil), nil)
	ids := stubPostQueue(t, nil)
	ev := postEvent(g)
	for run := 0; run < 2; run++ {
		if err := eventsSink(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
	distinct := map[uuid.UUID]bool{}
	for _, id := range *ids {
		distinct[id] = true
	}
	if len(distinct) != 1 || !distinct[uuid.MustParse(ev.EventID)] {
		t.Fatalf("two runs of one event were queued as %v, want once, as the event's own %s", *ids, ev.EventID)
	}
}

// slack-23 H2: a notice whose send failed is given back and the sink fails,
// so the outbox's retry sends it, and nobody is told twice.

// postNoticeRuns runs a post's notify sink, with its own fan-out
// (notifyNewPost), as the outbox does: again while it returns an error, up to
// MaxAttempts. Those told in the Inbox are each sent an Activity item;
// failOnce's first send fails. It says how many times each was sent one, and
// each run's error.
func postNoticeRuns(t *testing.T, inbox []string, failOnce map[string]bool) (sent map[string]int, errs []error) {
	t.Helper()
	g := newGolden()
	stored := g.stored(g.in.HTMLText, nil)
	author := *stored.PostBy
	author.ProfileKey = nil // its signed URL is a read this test doesn't make
	stored.PostBy = &author
	recordSinks(t, stored, nil)
	pTell, pSend, pBack := tellPost, sendActivityTo, giveBack
	t.Cleanup(func() { tellPost, sendActivityTo, giveBack = pTell, pSend, pBack })
	notifyPost = notifyNewPost
	// As notifyBusiness.Tell's record answers: only the deliveries a run newly
	// writes (ON CONFLICT DO NOTHING), so a retry is answered nobody it told.
	recorded := map[string]bool{}
	tellPost = func(context.Context, notifyBusiness.Event) (newly, planned []notifyBusiness.Decision) {
		for _, id := range inbox {
			d := notifyBusiness.Decision{UserID: id, Cause: notifyBusiness.CauseMention, To: []notifyBusiness.Delivery{notifyBusiness.ToInbox}}
			planned = append(planned, d)
			if !recorded[id] {
				recorded[id] = true
				newly = append(newly, d)
			}
		}
		return newly, planned
	}
	var mu sync.Mutex
	held := map[string]bool{}
	firstTime = func(_ context.Context, ev outboxBusiness.Event, sink, r string) bool {
		mu.Lock()
		defer mu.Unlock()
		if held[ev.EventID+"|"+sink+"|"+r] {
			return false
		}
		held[ev.EventID+"|"+sink+"|"+r] = true
		return true
	}
	giveBack = func(_ context.Context, ev outboxBusiness.Event, sink, r string) {
		mu.Lock()
		defer mu.Unlock()
		delete(held, ev.EventID+"|"+sink+"|"+r)
	}
	sent = map[string]int{}
	failed := map[string]bool{}
	sendActivityTo = func(_ context.Context, to []string, _ *dgraphModels.UnifiedActivityItem) map[string]error {
		mu.Lock()
		defer mu.Unlock()
		errs := map[string]error{}
		for _, r := range to {
			if failOnce[r] && !failed[r] {
				failed[r] = true
				errs[r] = errors.New("the broker didn't answer")
				continue
			}
			sent[r]++
		}
		return errs
	}
	ev := outboxBusiness.Event{EventID: uuid.NewString(), Entities: map[string]string{"message": g.id.String(), "kind": "channel"}}
	for try := 0; try < outboxBusiness.MaxAttempts; try++ {
		err := notifySink(context.Background(), ev)
		errs = append(errs, err)
		if err == nil {
			break
		}
	}
	return sent, errs
}

// A post's Activity item whose send failed is given back and the sink fails,
// so the outbox's retry sends it: once.
func TestANoticeThatFailedIsSentOnRetry(t *testing.T) {
	sent, errs := postNoticeRuns(t, []string{"u-sam", "u-jonas"}, map[string]bool{"u-jonas": true})
	if errs[0] == nil {
		t.Errorf("the run whose send to u-jonas failed returned no error, so the outbox won't retry it")
	}
	if sent["u-jonas"] != 1 {
		t.Errorf("u-jonas was sent the Activity item %d times, want once: a failed send's item is sent on the retry", sent["u-jonas"])
	}
}

// A retry, made by one failed send, sends only that one again: those told
// the first time aren't told twice.
func TestARetryTellsNobodyTwice(t *testing.T) {
	sent, errs := postNoticeRuns(t, []string{"u-sam", "u-jonas", "u-maya"}, map[string]bool{"u-maya": true})
	if !reflect.DeepEqual(sent, map[string]int{"u-sam": 1, "u-jonas": 1, "u-maya": 1}) {
		t.Errorf("sent %v over %d runs: everyone once, the failed one on the retry and nobody twice", sent, len(errs))
	}
}
