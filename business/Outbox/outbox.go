// Package business (Outbox) hands the events changes make to the things that
// happen because of them, once each, after a crash, and on whichever process
// is up (PROGRAM.md §4.2 #48; chat A2 builds it, for the message pipeline
// first).
//
// A change writes its event in its own transaction (AddMany): what it is (topic,
// kind), what it is about (entities: ids by name, never a body: a sink reads
// what is there when it runs, so a message edited since sends its words now,
// and one deleted since is skipped), which of the topic's sinks it is for, and
// the key whose order it keeps (a conversation's messages reach their sinks one
// at a time, oldest first). The row is held until the change's other stores are
// written (a message's graph node) and then released (ReleaseMany); a writer that
// dies between the two leaves it held, and its topic's resolver decides it.
//
// The drain gives a released row to its topic's sinks, in their order, and
// remembers which had it: a sink that fails is tried again later (backoff),
// without the others running again, and after MaxAttempts tries the row is
// dead, kept for a month and counted by the admins' system check. The writer
// drains the row it released at once (DeliverMany), so what's live stays live; the
// Sweeper's drain on every worker (outbox.drain, which claims its own rows) is
// the net under it.
//
// Delivery is at least once per sink. A sink makes a repeat harmless itself: an
// upsert by id, a unique row, or FirstTime, a claim per (event, sink,
// recipient) kept past the last retry.
package business

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	sweepBusiness "github.com/akashc777/OneCamp/business/Sweep"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	models "github.com/akashc777/OneCamp/models/postgres/Outbox"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
	"github.com/google/uuid"
)

// Entry is one event a change made, as it writes it.
type Entry struct {
	Topic string
	Kind  string
	// Key orders the topic's events: those with one key reach their sinks one
	// at a time, oldest first. One waiting out a backoff, or still held by its
	// writer, doesn't hold back those after it.
	Key string
	// Entities are the ids the event is about, by name.
	Entities map[string]string
	// Actor is who made the change, when a person did.
	Actor string
	// Sinks are the topic's sinks it is for; none is all of them.
	Sinks []string
}

// Event is an entry as a sink is handed it.
type Event struct {
	ID       int64
	EventID  string
	Topic    string
	Kind     string
	Key      string
	Entities map[string]string
	Actor    string
	// Attempt is which try this is, from 1.
	Attempt int
}

// Sink is one thing that happens for a topic's events.
type Sink struct {
	Topic string
	// Name is stable: the rows remember which sinks had them by it.
	Name string
	// Order places it among its topic's sinks, lowest first.
	Order int
	// Run does it. An error is tried again later; nil is done, which is also
	// the answer for an event about something gone since.
	Run func(ctx context.Context, ev Event) error
}

// Resolver decides an event its writer never released: whether the change's
// other stores were written (release it) or not (it undoes the change and
// answers false, and the event is cancelled).
type Resolver func(ctx context.Context, ev Event) (written bool, err error)

// The drain's numbers.
const (
	// MaxAttempts is how many tries an event gets before it is dead.
	MaxAttempts = 10
	// lease is how long a claim on a row lasts: a drain that died mid-row
	// leaves it to another once it runs out.
	lease = 2 * time.Minute
	// sinkTimeout bounds one sink's run, inside the lease.
	sinkTimeout = 60 * time.Second
	// drainEvery is the Sweeper's pass.
	drainEvery = 2 * time.Second
	// heldFor is how long a writer has between AddMany and ReleaseMany before its
	// topic's resolver is asked.
	heldFor = 30 * time.Second
	// batch is how many rows a pass claims at once; parallel how many run together.
	batch    = 50
	parallel = 8
	// chain is how many rows of a key a drain takes in a row after the first.
	chain = 20
	// doneKeep and deadKeep are how long finished rows are kept: a dead one
	// longer, to be seen.
	doneKeep = 7 * 24 * time.Hour
	deadKeep = 30 * 24 * time.Hour
	// stuckAfter is how long the oldest pending event may wait before the
	// system check says the drain is stuck.
	stuckAfter = 5 * time.Minute
)

// backoff is the wait after each failed try: after the first, backoff[0].
var backoff = []time.Duration{
	10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute,
	10 * time.Minute, 20 * time.Minute, 30 * time.Minute, time.Hour,
}

// RetryHorizon is the longest an event can take from being written to being
// given up on: held until its resolver is asked (heldFor, then a pass), then
// MaxAttempts tries, each waiting a pass to be claimed and holding its lease to
// the end (a drain that died mid-run), with every backoff between them in
// full. With today's numbers:
//
//	held:      30 s + 2 s                                       =      32 s
//	tries:     10 × (2 s + 2 min)                               = 20 min 20 s
//	backoffs:  10 s + 30 s + 1 + 2 + 5 + 10 + 20 + 30 min + 1 h = 2 h 8 min 40 s
//	in all                                                      = 2 h 29 min 32 s
//
// (TestTheRetryHorizonIsWhatItsCommentSays keeps these numbers honest.) Pure.
func RetryHorizon() time.Duration {
	h := heldFor + drainEvery + time.Duration(MaxAttempts)*(lease+drainEvery)
	for n := 1; n < MaxAttempts; n++ {
		h += helpers.ScheduleWait(backoff, n, 0)
	}
	return h
}

// OnceTTL is how long FirstTime remembers a delivery: past the retry horizon,
// with an hour to spare, so the latest retry an event can have still finds it
// (3 h 29 min 32 s today). A shorter memory would let a late retry send again.
// The hour also covers what the horizon leaves out: an event's turn behind its
// key's earlier ones, each of which runs once in a lease while it waits.
func OnceTTL() time.Duration { return RetryHorizon() + time.Hour }

// FirstTime says whether sink is giving ev to recipient for the first time, and
// remembers that it has for OnceTTL: a sink that tells people (a push, an
// Activity item) asks before each one, so a retry tells only those it hadn't.
// Without Redis, or when it doesn't answer, it says yes: a repeat is better
// than someone never told.
func FirstTime(ctx context.Context, ev Event, sink, recipient string) bool {
	return ClaimMany(ctx, ev, sink, []string{recipient}, OnceTTL())[0] == Mine
}

// GiveBack forgets that sink gave ev to recipient, for a notice whose send
// failed: FirstTime says yes again, so the outbox's retry sends it. It is
// Settle with one claim given back: one write, and only on a failure.
// Without Redis there is no claim to give.
func GiveBack(ctx context.Context, ev Event, sink, recipient string) {
	Settle(ctx, ev, sink, nil, []string{recipient})
}

// Claim is what claiming one (event, sink, recipient) found (ClaimMany).
type Claim int

const (
	// Mine: nobody held it, and the caller does now: it acts, then settles
	// the claim, Done once it acted, GiveBack when it couldn't.
	Mine Claim = iota
	// Had: an earlier run acted and said so (Done): nothing to do.
	Had
	// Held: another run holds it and hasn't said it is done: it is acting
	// now, or it died and its hold lapses, after which a later try acts.
	Held
)

// The values a claim holds: taken by a run that is acting, or acted (Done).
const (
	claimRun  = "run"
	claimDone = "done"
)

// ClaimMany claims ev for each of recipients through sink, all in one round
// trip, holding each claim it gets for hold, and says what each found. The
// caller acts on its Mine claims and settles them (Settle): kept once it
// acted, so the claim lasts OnceTTL, past every retry the event can have;
// given back when it couldn't, so a retry acts. A run that dies holding a
// claim gives way when its hold lapses. SET NX is the claim, so of two runs
// at once exactly one gets it. Without Redis, or when it doesn't answer,
// every claim is Mine: a repeat is better than one never acted on.
func ClaimMany(ctx context.Context, ev Event, sink string, recipients []string, hold time.Duration) []Claim {
	keys := make([]redisStore.CounterKey, len(recipients))
	for i, r := range recipients {
		keys[i] = onceKey(ev, sink, r)
	}
	set, was, err := redisStore.SetStringIfAbsentMany(ctx, keys, claimRun, hold)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "outbox: %d claims of %s on event %s couldn't all be asked, so it acts on those: %v", len(keys), sink, ev.EventID, err)
	}
	out := make([]Claim, len(recipients))
	for i := range out {
		switch {
		case set[i]:
			out[i] = Mine
		case was[i] == claimDone:
			out[i] = Had
		default:
			out[i] = Held
		}
	}
	return out
}

// Settle settles sink's claims on ev (ClaimMany), all in one round trip,
// after the acts: those of done acted, so their claims last OnceTTL and every
// later try finds them Had; those of back couldn't, so their claims are given
// back and a retry acts. A write that can't be kept leaves each claim as its
// claim left it, to lapse after its hold (OnceTTL for FirstTime's): a kept
// one may be acted on again once it lapses, a given-back one waits it out.
func Settle(ctx context.Context, ev Event, sink string, done, back []string) {
	sets := make([]redisStore.StringSet, len(done))
	for i, r := range done {
		sets[i] = redisStore.StringSet{Key: onceKey(ev, sink, r), Value: claimDone, TTL: OnceTTL()}
	}
	drop := make([]redisStore.CounterKey, len(back))
	for i, r := range back {
		drop[i] = onceKey(ev, sink, r)
	}
	if err := redisStore.WriteStringsMany(ctx, sets, drop); err != nil {
		helpers.LogErrorWithContext(ctx, "outbox: %d kept and %d given-back claims of %s on event %s couldn't be written: a kept one may be acted on again once its hold lapses, a given-back one waits out its hold: %v", len(done), len(back), sink, ev.EventID, err)
	}
}

// onceKey is the claim of sink on ev for recipient (registry.OutboxOnce).
func onceKey(ev Event, sink, recipient string) redisStore.CounterKey {
	return redisStore.CounterKey{Spec: registry.OutboxOnce, Args: []string{ev.EventID, sink, recipient}}
}

// Notices is a sink's telling of one event to people, one way at a time
// ("activity", "push", "email"). Each notice is claimed (FirstTime) before
// it is sent, so a retry tells only those it hadn't; one whose send failed
// is given back (GiveBack) and its failure kept, so the sink returns it and
// the outbox's retry sends that one again. nil is a write's own fan-out: it
// tells everyone and has no claims.
type Notices struct {
	ctx      context.Context
	ev       Event
	sink     string
	claim    func(context.Context, Event, string, string) bool
	giveBack func(context.Context, Event, string, string)
	mu       sync.Mutex
	failed   int
	first    error
}

// NoticesOf is sink's telling of ev, claiming through claim and giving a
// failed send's claim back through giveBack: FirstTime and GiveBack, or a
// test's.
func NoticesOf(ctx context.Context, ev Event, sink string, claim func(context.Context, Event, string, string) bool, giveBack func(context.Context, Event, string, string)) *Notices {
	return &Notices{ctx: ctx, ev: ev, sink: sink, claim: claim, giveBack: giveBack}
}

// Whom is whom a telling n sends its notices to, of whom an event's delivery
// newly told and whom its plan tells (business/Notify TellPlanned): a write's
// own fan-out (nil) tells the newly told, as ever; a sink tells the planned,
// as its retry is newly told nobody, and Only lets through those not told
// yet and those whose send failed and was given back.
func Whom[T any](n *Notices, newly, planned T) T {
	if n == nil {
		return newly
	}
	return planned
}

// Only is the recipients n tells one way this time, claiming each: those it
// hasn't told yet, and all of them when n is nil.
func (n *Notices) Only(how string, recipients []string) []string {
	if n == nil {
		return recipients
	}
	out := make([]string, 0, len(recipients))
	for _, r := range recipients {
		if n.claim(n.ctx, n.ev, n.sink+":"+how, r) {
			out = append(out, r)
		}
	}
	return out
}

// giveBackWait bounds a failed send's give-back (one Redis DEL).
const giveBackWait = 2 * time.Second

// Failed is a notice one way to recipient whose send failed: its claim is
// given back and the failure kept for Err. A write's own fan-out (nil) has
// no claim and no retry, so it only logs it.
func (n *Notices) Failed(how, recipient string, err error) {
	if n == nil {
		helpers.LogErrorWithContext(context.Background(), "outbox: a notice (%s) to %s (hashed) didn't go: %v", how, helpers.HashString(recipient), err)
		return
	}
	if n.giveBack != nil {
		// On a context of its own: a send that outran the sink's time (its
		// lease) still returns its claim, or no retry would send it.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(n.ctx), giveBackWait)
		n.giveBack(ctx, n.ev, n.sink+":"+how, recipient)
		cancel()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.failed++
	if n.first == nil {
		n.first = fmt.Errorf("%s to %s (hashed): %w", how, helpers.HashString(recipient), err)
	}
}

// Err is what the sink returns: nil when every send went, else how many
// didn't and the first's failure, so the outbox runs the sink again and the
// retry sends only those.
func (n *Notices) Err() error {
	if n == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.failed == 0 {
		return nil
	}
	return fmt.Errorf("%d notices didn't go and are given back for the retry; the first, %w", n.failed, n.first)
}

// The store, a seam for tests.
type store interface {
	insert(ctx context.Context, ex models.Execer, rs []models.Row) ([]int64, error)
	release(ctx context.Context, ids []int64) error
	releaseWith(ctx context.Context, ids []int64, more []map[string]string) error
	cancel(ctx context.Context, ex models.Execer, id int64) error
	claimDue(ctx context.Context, by string, lease time.Duration, limit int) ([]models.Row, error)
	claim(ctx context.Context, ids []int64, by string, lease time.Duration) ([]models.Row, error)
	claimNextOfKey(ctx context.Context, key string, after int64, by string, lease time.Duration) (models.Row, bool, error)
	finish(ctx context.Context, id int64, by string, done []string) (bool, error)
	retry(ctx context.Context, id int64, by string, done []string, at time.Time, lastErr string, dead bool) (bool, error)
	staleHeld(ctx context.Context, olderThan time.Duration, limit int) ([]models.Row, error)
	purge(ctx context.Context, doneBefore, deadBefore time.Time, limit int) (int64, error)
	stats(ctx context.Context) (models.Stats, error)
}

type pgStore struct{}

func (pgStore) insert(ctx context.Context, ex models.Execer, rs []models.Row) ([]int64, error) {
	return models.Insert(ctx, ex, rs)
}
func (pgStore) release(ctx context.Context, ids []int64) error { return models.Release(ctx, ids) }
func (pgStore) releaseWith(ctx context.Context, ids []int64, more []map[string]string) error {
	return models.ReleaseManyWith(ctx, ids, more)
}
func (pgStore) cancel(ctx context.Context, ex models.Execer, id int64) error {
	return models.Cancel(ctx, ex, id)
}
func (pgStore) claimDue(ctx context.Context, by string, l time.Duration, limit int) ([]models.Row, error) {
	return models.ClaimDue(ctx, by, l, limit)
}
func (pgStore) claim(ctx context.Context, ids []int64, by string, l time.Duration) ([]models.Row, error) {
	return models.Claim(ctx, ids, by, l)
}
func (pgStore) claimNextOfKey(ctx context.Context, key string, after int64, by string, l time.Duration) (models.Row, bool, error) {
	return models.ClaimNextOfKey(ctx, key, after, by, l)
}
func (pgStore) finish(ctx context.Context, id int64, by string, done []string) (bool, error) {
	return models.Finish(ctx, id, by, done)
}
func (pgStore) retry(ctx context.Context, id int64, by string, done []string, at time.Time, lastErr string, dead bool) (bool, error) {
	return models.Retry(ctx, id, by, done, at, lastErr, dead)
}
func (pgStore) staleHeld(ctx context.Context, olderThan time.Duration, limit int) ([]models.Row, error) {
	return models.StaleHeld(ctx, olderThan, limit)
}
func (pgStore) purge(ctx context.Context, doneBefore, deadBefore time.Time, limit int) (int64, error) {
	return models.Purge(ctx, doneBefore, deadBefore, limit)
}
func (pgStore) stats(ctx context.Context) (models.Stats, error) { return models.ReadStats(ctx) }

var (
	rows store = pgStore{}
	now        = time.Now
)

// instance names this process in the claims it takes.
var instance = func() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s/%d/%s", host, os.Getpid(), uuid.NewString()[:8])
}()

// Registry holds each topic's sinks and resolver.
type Registry struct {
	mu        sync.RWMutex
	sinks     map[string][]Sink
	resolvers map[string]Resolver
}

// Sinks is the server's one registry. A sink registers from its package's init.
var Sinks = &Registry{}

// Register adds a sink. One with no topic, name or run, or a name its topic
// already has, panics: registration is in init, where that fails the tests.
func (r *Registry) Register(s Sink) {
	if s.Topic == "" || s.Name == "" || s.Run == nil {
		panic(fmt.Sprintf("outbox: sink %q of %q needs a topic, a name and something to run", s.Name, s.Topic))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sinks == nil {
		r.sinks = map[string][]Sink{}
	}
	for _, have := range r.sinks[s.Topic] {
		if have.Name == s.Name {
			panic(fmt.Sprintf("outbox: sink %q of %q is registered twice", s.Name, s.Topic))
		}
	}
	r.sinks[s.Topic] = append(r.sinks[s.Topic], s)
	sort.SliceStable(r.sinks[s.Topic], func(i, j int) bool {
		a, b := r.sinks[s.Topic][i], r.sinks[s.Topic][j]
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.Name < b.Name
	})
}

// Resolve sets a topic's resolver for its held events.
func (r *Registry) Resolve(topic string, res Resolver) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resolvers == nil {
		r.resolvers = map[string]Resolver{}
	}
	r.resolvers[topic] = res
}

// of is the topic's sinks an event is for, in order: only those named, when
// it names any.
func (r *Registry) of(topic string, only []string) []Sink {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Sink
	for _, s := range r.sinks[topic] {
		if len(only) == 0 || contains(only, s.Name) {
			out = append(out, s)
		}
	}
	return out
}

func (r *Registry) resolver(topic string) Resolver {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.resolvers[topic]
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// AddMany writes es as held in one statement, inside ex, and answers their
// ids in es's order for ReleaseMany: what a change that makes many events
// (CreateTasks' new tasks, a table's rows) writes. Every entry is checked
// before anything is written; none writes nothing.
func AddMany(ctx context.Context, ex models.Execer, es []Entry) ([]int64, error) {
	return addMany(ctx, ex, es, models.StateHeld)
}

// addMany is AddMany writing es in state: held, or ready (Enqueue's).
func addMany(ctx context.Context, ex models.Execer, es []Entry, state string) ([]int64, error) {
	if len(es) == 0 {
		return nil, nil
	}
	rs := make([]models.Row, len(es))
	for i, e := range es {
		if e.Topic == "" || e.Kind == "" || e.Key == "" {
			return nil, errors.New("outbox: an event needs a topic, a kind and a key")
		}
		rs[i] = models.Row{EventID: uuid.New(), Topic: e.Topic, Kind: e.Kind, Key: e.Key, Entities: e.Entities, Sinks: e.Sinks, State: state}
		if e.Actor != "" {
			if id, err := uuid.Parse(e.Actor); err == nil {
				rs[i].Actor = &id
			}
		}
	}
	return rows.insert(ctx, ex, rs)
}

// errNoPostgres is an event Enqueue can't write: Postgres isn't connected.
var errNoPostgres = errors.New("outbox: Postgres isn't connected")

// Enqueue writes es ready and delivers them at once: for events no change's
// transaction holds (a job asked for, or a change already saved). It writes
// them in one statement, already ready, however many there are, so none is
// left held for a release. A writer that dies after the write and before its
// delivery leaves them ready, and the drain runs them on its next pass, as
// it ran those a release had made ready.
func Enqueue(ctx context.Context, es ...Entry) error {
	if postgresInit.DBConn == nil || postgresInit.DBConn.SqlDB == nil {
		return errNoPostgres
	}
	ids, err := addMany(ctx, postgresInit.DBConn.SqlDB, es, models.StateReady)
	if err != nil {
		return err
	}
	DeliverMany(ids)
	return nil
}

// ReleaseMany makes the held events of ids ready, in one statement, once the
// change's other stores are written. It doesn't run the sinks: DeliverMany
// does.
func ReleaseMany(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	return rows.release(ctx, ids)
}

// ReleaseManyWith releases held events as ReleaseMany does, in one statement,
// adding to each one's entities what its change learnt for it while it wrote
// its other stores, more[id] (a DM's first message: that it made the
// conversation, and for whom). A writer that dies before releasing leaves the
// events to their topic's resolver, which releases them as they were written.
func ReleaseManyWith(ctx context.Context, ids []int64, more map[int64]map[string]string) error {
	if len(ids) == 0 {
		return nil
	}
	aligned, carries := make([]map[string]string, len(ids)), false
	for i, id := range ids {
		if m := more[id]; len(m) > 0 {
			aligned[i], carries = m, true
		}
	}
	if !carries {
		return rows.release(ctx, ids)
	}
	return rows.releaseWith(ctx, ids, aligned)
}

// Cancel drops an event whose change was undone, inside ex.
func Cancel(ctx context.Context, ex models.Execer, id int64) error {
	return rows.cancel(ctx, ex, id)
}

// DeliverMany gives released events to their sinks now, on a goroutine of its
// own, and each one's later events with the same key: what the writer does
// after ReleaseMany, so a live change reaches open apps at once. The events
// are claimed a batch at a time (one statement each, as the drain claims) and
// run as the drain runs what it claims; a key's events among them still run
// one at a time, oldest first. One another drain has already is left to it;
// one that fails is the Sweeper's to try again.
func DeliverMany(ids []int64) {
	if len(ids) == 0 {
		return
	}
	helpers.GoSafeNamed("outbox.deliver", func() {
		for from := 0; from < len(ids); from += batch {
			deliverBatch(ids[from:min(from+batch, len(ids))])
		}
	})
}

// deliverBatch claims ids, at most a batch, and runs them inside their own
// lease, so a long list's last ones don't wait out the first ones' lease.
func deliverBatch(ids []int64) {
	ctx, cancel := context.WithTimeout(context.Background(), lease)
	defer cancel()
	claimed, err := rows.claim(ctx, ids, instance, lease)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "outbox: %d events couldn't be claimed to deliver, so the drain will: %v", len(ids), err)
		return
	}
	runClaimed(ctx, "outbox.deliver", claimed)
}

// runClaimed runs claimed rows, each followed by its key's next ones, parallel
// at a time, and waits for them.
func runClaimed(ctx context.Context, name string, claimed []models.Row) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for _, r := range claimed {
		slots <- struct{}{}
		wg.Add(1)
		helpers.GoSafeNamed(name, func() {
			defer func() { <-slots; wg.Done() }()
			deliverKey(ctx, r)
		})
	}
	wg.Wait()
}

// deliverKey runs r, then the rows of its key after it, up to chain of them.
func deliverKey(ctx context.Context, r models.Row) {
	for i := 0; ; i++ {
		run(ctx, r)
		if i >= chain || ctx.Err() != nil {
			return
		}
		next, ok, err := rows.claimNextOfKey(ctx, r.Key, r.ID, instance, lease)
		if err != nil || !ok {
			return
		}
		r = next
	}
}

// run gives a claimed row to the sinks that haven't had it, and records what
// happened: done when they all have, tried again later (or dead) when one failed.
func run(ctx context.Context, r models.Row) {
	ev := Event{ID: r.ID, EventID: r.EventID.String(), Topic: r.Topic, Kind: r.Kind, Key: r.Key, Entities: r.Entities, Attempt: r.Attempts}
	if r.Actor != nil {
		ev.Actor = r.Actor.String()
	}
	done := append([]string(nil), r.SinksDone...)
	var failures []string
	for _, s := range Sinks.of(r.Topic, r.Sinks) {
		if contains(done, s.Name) {
			continue
		}
		if err := runSink(ctx, s, ev); err != nil {
			failures = append(failures, s.Name+": "+err.Error())
			continue
		}
		done = append(done, s.Name)
	}
	if len(failures) == 0 {
		if _, err := rows.finish(ctx, r.ID, instance, done); err != nil {
			helpers.LogErrorWithContext(ctx, "outbox: event %d ran but couldn't be marked done, so it may run again: %v", r.ID, err)
		}
		return
	}
	dead := r.Attempts >= MaxAttempts
	why := strings.Join(failures, "; ")
	if dead {
		helpers.LogErrorWithContext(ctx, "outbox: event %d (%s %s, key %s hashed: a DM's holds its people's ids) is given up on after %d tries: %s", r.ID, r.Topic, r.Kind, helpers.HashString(r.Key), r.Attempts, why)
	}
	if _, err := rows.retry(ctx, r.ID, instance, done, now().Add(helpers.ScheduleWait(backoff, r.Attempts, 0)), why, dead); err != nil {
		helpers.LogErrorWithContext(ctx, "outbox: event %d failed (%s) and couldn't be put back, so its lease will: %v", r.ID, why, err)
	}
}

// runSink runs one sink inside its time, a panic counted as its failure.
func runSink(ctx context.Context, s Sink, ev Event) (err error) {
	sctx, cancel := context.WithTimeout(ctx, sinkTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panicked: %v", p)
		}
	}()
	return s.Run(sctx, ev)
}

// Drain is one pass of the outbox, as the Sweeper runs it on every worker (and
// a test may): held events past their time are decided, then
// due events are claimed and run, a key's in order, several keys at once.
func Drain(ctx context.Context) error {
	resolveHeld(ctx)
	for {
		claimed, err := rows.claimDue(ctx, instance, lease, batch)
		if err != nil {
			return err
		}
		runClaimed(ctx, "outbox.drain", claimed)
		if len(claimed) < batch || ctx.Err() != nil {
			return nil
		}
	}
}

// resolveHeld asks each held event's topic about it, once its writer has had
// its time: released when its change was written, cancelled when it wasn't. A
// topic with no resolver has its held events released: the change was
// committed with them.
func resolveHeld(ctx context.Context) {
	held, err := rows.staleHeld(ctx, heldFor, batch)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "outbox: the held events couldn't be read: %v", err)
		return
	}
	for _, r := range held {
		written := true
		if res := Sinks.resolver(r.Topic); res != nil {
			ev := Event{ID: r.ID, EventID: r.EventID.String(), Topic: r.Topic, Kind: r.Kind, Key: r.Key, Entities: r.Entities}
			ok, err := res(ctx, ev)
			if err != nil {
				helpers.LogErrorWithContext(ctx, "outbox: held event %d couldn't be decided, so it waits: %v", r.ID, err)
				continue
			}
			written = ok
		}
		if written {
			if err := rows.release(ctx, []int64{r.ID}); err != nil {
				helpers.LogErrorWithContext(ctx, "outbox: held event %d couldn't be released: %v", r.ID, err)
			}
			continue
		}
		if err := rows.cancel(ctx, nil, r.ID); err != nil {
			helpers.LogErrorWithContext(ctx, "outbox: held event %d couldn't be cancelled: %v", r.ID, err)
		}
	}
}

// purgePass deletes finished events past their keep, a thousand at a time.
func purgePass(ctx context.Context) error {
	t := now()
	for {
		n, err := rows.purge(ctx, t.Add(-doneKeep), t.Add(-deadKeep), 1000)
		if err != nil || n < 1000 || ctx.Err() != nil {
			return err
		}
	}
}

// probe is the admins' system check: how deep the outbox is (and how much of
// it waits for its writers), how long its oldest pending or held event has
// waited, and how many were given up on and kept.
func probe(ctx context.Context) error {
	s, err := rows.stats(ctx)
	if err != nil {
		return fmt.Errorf("the outbox couldn't be read: %w", err)
	}
	waiting := fmt.Sprintf("%d events wait for their sinks (%d of them for their writers)", s.Pending, s.Held)
	if s.OldestPending > stuckAfter {
		return fmt.Errorf("%s, the oldest for %s: is a worker running the outbox drain?", waiting, s.OldestPending.Round(time.Second))
	}
	if s.Dead > 0 {
		return fmt.Errorf("%d events were given up on after %d tries in the last 30 days; the newest failed with: %s", s.Dead, MaxAttempts, s.LastDead)
	}
	if s.Pending > 0 {
		return helpers.SystemCheckNote(fmt.Sprintf("%s; the oldest has waited %s.", waiting, s.OldestPending.Round(time.Second)))
	}
	return nil
}

func init() {
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: "outbox.drain", Every: drainEvery, ClaimsItsOwnWork: true, Run: Drain})
	sweepBusiness.Jobs.Register(sweepBusiness.Job{Name: "outbox.purge", Every: time.Hour, Run: purgePass})
	helpers.RegisterSystemCheck(helpers.SystemCheck{
		Name: "outbox",
		Kind: helpers.CheckKindBehaviour,
		Describe: "Reads the outbox: how many events wait for their sinks (notifications, search, live updates, " +
			"webhooks), how long the oldest has waited, and how many were given up on in the last 30 days. " +
			"It runs no sink itself.",
		Probe: probe,
	})
}
