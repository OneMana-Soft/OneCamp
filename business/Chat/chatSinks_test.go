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
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"

	"github.com/google/uuid"
)

// slack-23 H1: a DM's or group message's events go to the listeners and
// webhooks as the outbox event's own id, the same on every run
// (business/Hooks keeps one delivery per webhook and event), and a queue that
// fails is the sink's failure, so the outbox runs it again.

// stubChatQueue records the id each run queues the event as: a dispatch that
// isn't durable makes a fresh one every time; fail is the durable queue's
// answer.
func stubChatQueue(t *testing.T, fail error) *[]uuid.UUID {
	t.Helper()
	prevDurable, prevEvent := dispatchChatDurable, dispatchChatEvent
	t.Cleanup(func() { dispatchChatDurable, dispatchChatEvent = prevDurable, prevEvent })
	var ids []uuid.UUID
	dispatchChatEvent = func(context.Context, string, interface{}) { ids = append(ids, uuid.New()) }
	dispatchChatDurable = func(_ context.Context, id uuid.UUID, _ string, _ map[string]interface{}) error {
		ids = append(ids, id)
		return fail
	}
	return &ids
}

func TestAMessageEventRunTwiceQueuesOneDelivery(t *testing.T) {
	for _, kind := range []string{"dm", "group"} {
		t.Run(kind, func(t *testing.T) {
			g := newGoldenChat(kind, false)
			recordChatSinks(t, g.stored("<p>the plan</p>", nil), nil)
			ids := stubChatQueue(t, nil)
			ev := g.event()
			for run := 0; run < 2; run++ {
				if err := chatEventsSink(context.Background(), ev); err != nil {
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
		})
	}
}

func TestChatEventsSinkRetriesWhenTheQueueFails(t *testing.T) {
	g := newGoldenChat("dm", false)
	recordChatSinks(t, g.stored("<p>the plan</p>", nil), nil)
	down := errors.New("the webhook queue is down")
	stubChatQueue(t, down)
	if err := chatEventsSink(context.Background(), g.event()); !errors.Is(err, down) {
		t.Fatalf("the events sink said %v when its queue failed, want that failure so the outbox runs it again", err)
	}
}

// slack-23 H2: a notice whose send failed is given back and the sink fails,
// so the outbox's retry sends it, and nobody is told twice.

// chatNoticeRuns runs a group message's notify sink, with its own fan-out
// (notifyNewChat), as the outbox does: again while it returns an error, up
// to MaxAttempts. Those named are each sent an Activity item; failOnce's
// first send fails. It says how many times each was sent one, and each run's
// error.
func chatNoticeRuns(t *testing.T, named []string, failOnce map[string]bool) (sent map[string]int, errs []error) {
	t.Helper()
	g := newGoldenChat(mqttStruct.CONVERSATION_KIND_GROUP, false)
	stored := g.stored(g.html, nil)
	author := *stored.From
	author.ProfileKey = nil // its signed URL is a read this test doesn't make
	stored.From = &author
	recordChatSinks(t, stored, nil)
	pTell, pEmail, pSend, pBack := tellChat, emailChatDM, sendActivityTo, giveBack
	t.Cleanup(func() { tellChat, emailChatDM, sendActivityTo, giveBack = pTell, pEmail, pSend, pBack })
	notifyChat = notifyNewChat
	// As notifyBusiness.Tell's record answers: only the deliveries a run newly
	// writes (ON CONFLICT DO NOTHING), so a retry is answered nobody it told.
	recorded := map[string]bool{}
	tellChat = func(context.Context, notifyBusiness.Event) (newly, planned []notifyBusiness.Decision) {
		for _, id := range named {
			d := notifyBusiness.Decision{UserID: id, Cause: notifyBusiness.CauseMention, To: []notifyBusiness.Delivery{notifyBusiness.ToInbox}}
			planned = append(planned, d)
			if !recorded[id] {
				recorded[id] = true
				newly = append(newly, d)
			}
		}
		return newly, planned
	}
	emailChatDM = func(_, _, _, _, _, _ string, _ []string, _ bool) {}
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
	ev := g.event()
	for try := 0; try < outboxBusiness.MaxAttempts; try++ {
		err := chatNotifySink(context.Background(), ev)
		errs = append(errs, err)
		if err == nil {
			break
		}
	}
	return sent, errs
}

// A message's Activity item whose send failed is given back and the sink
// fails, so the outbox's retry sends it: once.
func TestANoticeThatFailedIsSentOnRetry(t *testing.T) {
	sent, errs := chatNoticeRuns(t, []string{"u-sam", "u-jonas"}, map[string]bool{"u-jonas": true})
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
	sent, errs := chatNoticeRuns(t, []string{"u-sam", "u-jonas", "u-maya"}, map[string]bool{"u-maya": true})
	if !reflect.DeepEqual(sent, map[string]int{"u-sam": 1, "u-jonas": 1, "u-maya": 1}) {
		t.Errorf("sent %v over %d runs: everyone once, the failed one on the retry and nobody twice", sent, len(errs))
	}
}
