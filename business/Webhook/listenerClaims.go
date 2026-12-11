package business

// Every listener hears an event once (slack-23 1a). An event the outbox runs
// again until it is queued (DispatchDurable) comes to the doors again, the
// in-process one (notifyEventListeners) or the hand-off's (eventDrain.handle),
// and an entry whose worker died is delivered again: without a claim each
// listener would hear it again, and an @mention would be answered twice. So
// both doors claim the event for every listener it goes to before any runs,
// in one round trip (business/Outbox ClaimMany, by the event's id,
// listenersSink and the listener's name), run only those whose claim is
// theirs, and settle their claims (Settle) in at most two waves, one round
// trip each: those that ended within listenerFirstSettle, then the rest once
// they have: kept for each that returned, given back for each that
// panicked, so a retry reaches it. A claim another run holds is that run's:
// the door says the event isn't heard yet (in-process, an error the outbox
// retries; the hand-off, the entry left pending), and a claim whose run died
// lapses after listenerHold, so a later try runs it. A listener returns no
// error (EventListener), so a panic is its only failure.

import (
	"context"
	"errors"
	"time"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	"github.com/akashc777/OneCamp/helpers"
)

// listenersSink names the listeners' claims among the outbox's: each is
// one listener's, by its name, on one event.
const listenersSink = "listeners"

// listenerHold is how long a listener's claim holds while the listeners of
// its event run, before they are settled: a run that died gives way after it.
// Shorter than the hand-off's last redelivery of a pending entry (310 s after
// the first, handoffBackoff), so a worker that died mid-run is followed by
// one that runs the listener; the outbox's sixth try of a sink (8 min 40 s
// after the first) is past it too. A listener that ends within
// listenerFirstSettle is settled then; one that ends later is settled once
// the event's slowest listener returns, so when that one runs past the hold
// while the event is run again, those later ones are run again too.
const listenerHold = 4 * time.Minute

// listenerFirstSettle is how long hear waits for all of an event's listeners
// before it settles those that have returned (the first of at most two
// waves), so a run that dies while a slow one still runs is followed by one
// that runs only the slow one (CR-728 F1). A var for tests.
var listenerFirstSettle = 5 * time.Second

// The claims, seams for tests: business/Outbox's.
var (
	claimListeners  = outboxBusiness.ClaimMany
	settleListeners = outboxBusiness.Settle
)

// errListenerHeld says another run holds a listener's claim on the event
// and hasn't said it is done: try the event again.
var errListenerHeld = errors.New("a listener is still hearing this event in another run")

// claimed claims the event once names for each of ls, in one round trip, and
// says which of them run now (their claim is this run's), and how many
// another run holds. once "" is an event that can't come again (its id was
// made for this run alone): all run, and nothing is asked.
func claimed(ctx context.Context, once string, ls []namedListener) (run []namedListener, held int) {
	if once == "" || len(ls) == 0 {
		return ls, 0
	}
	names := make([]string, len(ls))
	for i, l := range ls {
		names[i] = l.name
	}
	claims := claimListeners(ctx, outboxBusiness.Event{EventID: once}, listenersSink, names, listenerHold)
	for i, c := range claims {
		switch c {
		case outboxBusiness.Mine:
			run = append(run, ls[i])
		case outboxBusiness.Held:
			held++
		}
	}
	return run, held
}

// listenerEnd is how one listener of an event ended: returned, or panicked.
type listenerEnd struct {
	name     string
	returned bool
}

// hear runs each of run on the event, each in its own goroutine (named
// where), and settles their claims in at most two waves, one round trip
// each: those that have ended when listenerFirstSettle is up (or all, if
// they end sooner), then the rest once they have: kept for those that
// returned, given back for those that panicked, so a retry reaches them.
// Says how many panicked.
func hear(ctx context.Context, once string, run []namedListener, eventType string, data map[string]interface{}, where string) (panicked int) {
	ended := make(chan listenerEnd, len(run))
	for _, l := range run {
		helpers.GoSafeNamed(where, func() {
			e := listenerEnd{name: l.name}
			defer func() { ended <- e }()
			e.returned = runListener(ctx, l, eventType, data)
		})
	}
	firstUp := time.NewTimer(listenerFirstSettle)
	first := ends(ended, len(run), firstUp.C)
	firstUp.Stop()
	panicked = settleEnds(ctx, once, first)
	return panicked + settleEnds(ctx, once, ends(ended, len(run)-len(first), nil))
}

// ends takes n listeners' ends from ended, or those that come before up
// fires (nil: never).
func ends(ended <-chan listenerEnd, n int, up <-chan time.Time) []listenerEnd {
	out := make([]listenerEnd, 0, n)
	for len(out) < n {
		select {
		case e := <-ended:
			out = append(out, e)
		case <-up:
			return out
		}
	}
	return out
}

// settleEnds settles the claims of the listeners in es in one round trip:
// kept for those that returned, given back for those that panicked. Says how
// many panicked. once "" (a fresh event) or no ends: nothing is asked.
func settleEnds(ctx context.Context, once string, es []listenerEnd) (panicked int) {
	var done, back []string
	for _, e := range es {
		if e.returned {
			done = append(done, e.name)
		} else {
			back = append(back, e.name)
		}
	}
	if once != "" && len(es) > 0 {
		settleListeners(ctx, outboxBusiness.Event{EventID: once}, listenersSink, done, back)
	}
	return len(back)
}

// toHear is ls without those a restricted task's event mustn't reach
// (RegisterEventListenerSeeingRestricted).
func toHear(ls []namedListener, restricted bool) []namedListener {
	if !restricted {
		return ls
	}
	out := make([]namedListener, 0, len(ls))
	for _, l := range ls {
		if l.seesRestricted {
			out = append(out, l)
		}
	}
	return out
}
