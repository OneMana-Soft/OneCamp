//go:build integration

package business

// NOTIF M11: nudges vanished, then came back as new. When the pass's read of
// the actionable items failed it went on with no signals, so it superseded
// every open nudge of every person (each badge dropped, a "cleared" went
// out), and the next good pass raised them all again as new rows with new
// ids and a live "new". A failed owner-scope lookup closed that owner's
// nudges the same way, and a read cut off at the pass's cap closed the
// signals past it.
//
// Now a pass closes only what it positively read as gone: a failed read
// closes nothing, a failed scope lookup holds the owner's nudges for those
// items, and a capped read raises, and closes only for the owners it read
// whole (V-1279). And the pass is one statement per step for everyone, not
// one per person. A profile read as gone (a deleted member) or a scope read
// as left is a read: their nudge closes; only the one who left loses the
// item. A pass closes only its own signals' nudges, never an agent's
// regression nudge (V-1278).
//
// Run: go test -tags=integration ./business/AI/ -run 'TestAFailedNudgeReadClosesNothing|TestAFailedScopeLookupHoldsTheNudge|TestAGoneMembersNudgeCloses|TestAMemberWhoLeftLosesTheNudge|TestACappedReadClosesForTheOwnersReadWhole|TestARegressionNudgeOutlivesTheMemoryPass|TestTheNudgePassIsFlatInPeople' -v

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	nudgeModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceNudge"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// nudgeStates is every nudge of these people: its status by its id.
func nudgeStates(t *testing.T, env *integration.Env, who ...uuid.UUID) map[uuid.UUID]string {
	t.Helper()
	rows, err := env.PG.Query(`SELECT id, status FROM workspace_nudges WHERE user_id = ANY($1::uuid[])`, pq.Array(who))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[uuid.UUID]string{}
	for rows.Next() {
		var id uuid.UUID
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		out[id] = status
	}
	return out
}

// nudgeEvent is one live nudge event: what it says, and the nudges it names.
type nudgeEvent struct {
	Action   string   `json:"action"`
	NudgeID  string   `json:"nudge_id"`
	NudgeIDs []string `json:"nudge_ids"`
}

// nudgeEvents is every nudge event published to whom so far, once the work
// the server handed off has settled.
func nudgeEvents(t *testing.T, broker *integration.MqttRecorder, whom uuid.UUID) []nudgeEvent {
	t.Helper()
	if busy := helpers.SettleBackground(10 * time.Second); len(busy) > 0 {
		t.Fatalf("still at work: %v", busy)
	}
	var out []nudgeEvent
	for _, raw := range broker.Messages(helpers.GetMqttTopicForUserActivity(whom.String()), mqttStruct.MESSAGE_AI_NUDGE) {
		var e nudgeEvent
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func TestAFailedNudgeReadClosesNothing(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	broker := integration.RecordMqtt(t)

	// Two members, each nudged already of an overdue commitment and a stale
	// question.
	ana, anaChannel := nudgeMember(t, env, dg, "ana")
	ben, benChannel := nudgeMember(t, env, dg, "ben")
	for _, m := range [][2]uuid.UUID{{ana, anaChannel}, {ben, benChannel}} {
		c := memoryItemFor(t, env, m[0], m[1], "commitment", "Send the venue deposit", "1 day", "NOW() - interval '2 days'")
		q := memoryItemFor(t, env, m[0], m[1], "question", "Who books the photographer?", "10 days", "NULL")
		nudgeRow(t, env, m[0], c, "overdue_commitment", "open", "1 hour")
		nudgeRow(t, env, m[0], q, "stale_question", "open", "1 hour")
	}
	before := nudgeStates(t, env, ana, ben)

	listActionable = func(context.Context, memoryModels.ActionableRead) ([]memoryModels.DigestItem, error) {
		return nil, errors.New("the actionable items are unread")
	}
	t.Cleanup(func() { listActionable = memoryModels.ListActionableForDigest })
	raiseNudges(ctx, time.Now())
	if got := nudgeStates(t, env, ana, ben); !maps.Equal(got, before) {
		t.Errorf("after a pass whose read failed the nudges are %v; want them as they were, %v", got, before)
	}

	// The next good pass finds the same signals: the same nudges stay open,
	// none is new.
	listActionable = memoryModels.ListActionableForDigest
	raiseNudges(ctx, time.Now())
	if got := nudgeStates(t, env, ana, ben); !maps.Equal(got, before) {
		t.Errorf("after the next good pass the nudges are %v; want the same ones open, none new, %v", got, before)
	}
	for _, who := range []uuid.UUID{ana, ben} {
		if events := nudgeEvents(t, broker, who); len(events) > 0 {
			t.Errorf("%s was told %+v; want nothing: no nudge of theirs closed or came new", who, events)
		}
	}
}

func TestAFailedScopeLookupHoldsTheNudge(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	broker := integration.RecordMqtt(t)

	// Ana is nudged of a commitment that still needs her, and of an item
	// that is gone.
	ana, anaChannel := nudgeMember(t, env, dg, "ana")
	live := memoryItemFor(t, env, ana, anaChannel, "commitment", "Send the venue deposit", "1 day", "NOW() - interval '2 days'")
	liveNudge := nudgeRow(t, env, ana, live, "overdue_commitment", "open", "1 hour")
	goneNudge := nudgeRow(t, env, ana, uuid.New(), "stale_question", "open", "1 hour")

	// Where she is can't be read this pass.
	ownerProfileNow = func(ctx context.Context, id string) (*dgraphStruct.DgraphUser, error) {
		if id == ana.String() {
			return nil, errors.New("the graph is unreachable")
		}
		return userDomain.GetActiveDgraphUserInfoByUUID(ctx, id)
	}
	t.Cleanup(func() { ownerProfileNow = userDomain.GetActiveDgraphUserInfoByUUID })
	raiseNudges(ctx, time.Now())

	got := nudgeStates(t, env, ana)
	if got[liveNudge] != "open" {
		t.Errorf("the nudge of the commitment whose scope was unread is %q; want it held open as it was", got[liveNudge])
	}
	if got[goneNudge] != "superseded" {
		t.Errorf("the nudge of the gone item is %q; want it superseded: the hold is for the unread item only", got[goneNudge])
	}
	if len(got) != 2 {
		t.Errorf("ana has nudges %v; want only the two she had", got)
	}
	if owner := memoryItemOwner(t, env, live); owner == nil || *owner != ana {
		t.Errorf("the commitment's owner is %v; want ana still: an unread scope is not leaving it", owner)
	}
	for _, e := range nudgeEvents(t, broker, ana) {
		if e.Action != "cleared" || len(e.NudgeIDs) != 1 || e.NudgeIDs[0] != goneNudge.String() {
			t.Errorf("ana was told %+v; want one cleared naming only the gone item's nudge %s", e, goneNudge)
		}
	}
}

// memoryItemOwner is the memory item's owner now: nil once detached.
func memoryItemOwner(t *testing.T, env *integration.Env, item uuid.UUID) *uuid.UUID {
	t.Helper()
	var owner *uuid.UUID
	if err := env.PG.QueryRow(`SELECT owner_user_id FROM workspace_memory_items WHERE id = $1`, item).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return owner
}

// assertOneCleared fails unless whom was told exactly one cleared, naming
// only nudge.
func assertOneCleared(t *testing.T, broker *integration.MqttRecorder, whom, nudge uuid.UUID) {
	t.Helper()
	events := nudgeEvents(t, broker, whom)
	if len(events) != 1 || events[0].Action != "cleared" || len(events[0].NudgeIDs) != 1 || events[0].NudgeIDs[0] != nudge.String() {
		t.Errorf("%s was told %+v; want one cleared naming only %s", whom, events, nudge)
	}
}

func TestAGoneMembersNudgeCloses(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupDgraph(t)
	broker := integration.RecordMqtt(t)

	// Gil was deleted: his Postgres row is left, his live profile is not.
	// He still owns an overdue commitment, and its nudge is open.
	gil := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'gil@example.test', 'gil', 'gil', NOW(), NOW())`, gil); err != nil {
		t.Fatal(err)
	}
	item := memoryItemFor(t, env, gil, uuid.New(), "commitment", "Send the venue deposit", "1 day", "NOW() - interval '2 days'")
	nudge := nudgeRow(t, env, gil, item, "overdue_commitment", "open", "1 hour")
	raiseNudges(ctx, time.Now())

	// A profile read as gone is a read, not an unread one: the nudge closes.
	if got := nudgeStates(t, env, gil); got[nudge] != "superseded" || len(got) != 1 {
		t.Errorf("gil's nudges are %v; want only %s, superseded: a gone profile closes it, it is not held", got, nudge)
	}
	if owner := memoryItemOwner(t, env, item); owner == nil || *owner != gil {
		t.Errorf("the commitment's owner is %v; want gil still: a gone profile is not leaving the item", owner)
	}
	assertOneCleared(t, broker, gil, nudge)
}

func TestAMemberWhoLeftLosesTheNudge(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	broker := integration.RecordMqtt(t)

	// Ana's profile reads, but her commitment lives in a channel that is no
	// longer one of hers: she left it.
	ana, _ := nudgeMember(t, env, dg, "ana")
	item := memoryItemFor(t, env, ana, uuid.New(), "commitment", "Send the venue deposit", "1 day", "NOW() - interval '2 days'")
	nudge := nudgeRow(t, env, ana, item, "overdue_commitment", "open", "1 hour")
	raiseNudges(ctx, time.Now())

	// Read as left: the nudge closes and the item is no longer hers.
	if got := nudgeStates(t, env, ana); got[nudge] != "superseded" || len(got) != 1 {
		t.Errorf("ana's nudges are %v; want only %s, superseded: she left where it lives", got, nudge)
	}
	if owner := memoryItemOwner(t, env, item); owner != nil {
		t.Errorf("the commitment's owner is %v; want none: an owner read as left is detached", *owner)
	}
	assertOneCleared(t, broker, ana, nudge)
}

// V-1279: a workspace with nudgeMaxRows or more actionable items reads capped
// every pass, and a capped pass closed nothing, so there no nudge ever
// closed. The read is ordered by owner, so every owner before the one it was
// cut in was read whole: their stale nudges close; the cut owner's, and
// those after, hold.
func TestACappedReadClosesForTheOwnersReadWhole(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	broker := integration.RecordMqtt(t)

	// Ana is read whole: she is nudged of an item that is gone, and has a new
	// stale question.
	ana, anaChannel := nudgeMember(t, env, dg, "ana")
	gone := nudgeRow(t, env, ana, uuid.New(), "stale_question", "open", "1 hour")
	fresh := memoryItemFor(t, env, ana, anaChannel, "question", "Who books the photographer?", "10 days", "NULL")

	// Zed sorts after everyone, and the cap cuts the read in his items: his
	// nudge is of an item that may lie past the cap.
	zed := uuid.Max
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'zed@example.test', 'zed', 'zed', NOW(), NOW())`, zed); err != nil {
		t.Fatal(err)
	}
	pastCap := nudgeRow(t, env, zed, uuid.New(), "stale_question", "open", "1 hour")
	listActionable = func(ctx context.Context, r memoryModels.ActionableRead) ([]memoryModels.DigestItem, error) {
		items, err := memoryModels.ListActionableForDigest(ctx, r)
		for len(items) < r.Limit {
			items = append(items, memoryModels.DigestItem{OwnerID: zed, Item: &memoryModels.MemoryItem{ID: uuid.New(), Kind: memoryModels.KindQuestion}})
		}
		return items, err
	}
	t.Cleanup(func() { listActionable = memoryModels.ListActionableForDigest })
	freshNudgeWalk(t)
	raiseNudges(ctx, time.Now())

	if got := nudgeStates(t, env, zed); got[pastCap] != "open" {
		t.Errorf("the nudge of the item past the cap is %q; want it open as it was: the read was cut in zed's items", got[pastCap])
	}
	if events := nudgeEvents(t, broker, zed); len(events) > 0 {
		t.Errorf("zed was told %+v; want nothing", events)
	}
	if got := nudgeStates(t, env, ana); got[gone] != "superseded" {
		t.Errorf("the nudge of ana's gone item is %q; want it superseded: ana was read whole, before the cap", got[gone])
	}
	var raised uuid.UUID
	if err := env.PG.QueryRow(`SELECT id FROM workspace_nudges WHERE user_id = $1 AND source_id = $2 AND status = 'open'`, ana, fresh.String()).Scan(&raised); err != nil {
		t.Fatalf("the new question's nudge: %v; want it raised all the same", err)
	}
	var news, cleared []string
	for _, e := range nudgeEvents(t, broker, ana) {
		if e.Action == "new" {
			news = append(news, e.NudgeID)
		} else {
			cleared = append(cleared, e.Action+" "+fmt.Sprint(e.NudgeIDs))
		}
	}
	if !slices.Equal(news, []string{raised.String()}) || !slices.Equal(cleared, []string{"cleared [" + gone.String() + "]"}) {
		t.Errorf("ana was told new %v and %v; want one new naming %s and one cleared naming %s", news, cleared, raised, gone)
	}
}

// V-1279 rests on the read's order: a capped read closes an owner's nudges
// only because the read is ordered by owner first, so every owner before the
// one it was cut in was read whole. Through the real query, cut at three
// items: three owners' commitments fall due interleaved (the first owner's,
// the second's, the third's, then again), so a read ordered by due date would
// take one of each, be cut in the third owner's, and close the first two
// owners' nudges of the items it never read. Ordered by owner, it takes the
// first owner's two and the second's first: only the first owner's nudge of
// an item that is gone closes.
func TestACappedReadIsCutAtAnOwner(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	integration.RecordMqtt(t)

	// Three members, in the order the read sorts owners (uuid order).
	type member struct{ id, channel uuid.UUID }
	var owners []member
	for _, name := range []string{"ana", "bo", "cy"} {
		id, channel := nudgeMember(t, env, dg, name)
		owners = append(owners, member{id, channel})
	}
	slices.SortFunc(owners, func(a, b member) int { return slices.Compare(a.id[:], b.id[:]) })
	first, cut := owners[0], owners[1]

	// Each owner has two overdue commitments, nudged of already, falling due
	// in turn across the owners.
	items := map[uuid.UUID][]uuid.UUID{}
	var itemNudges []uuid.UUID
	for round := 0; round < 2; round++ {
		for i, o := range owners {
			due := fmt.Sprintf("NOW() - interval '%d hours'", 60-3*round-i)
			item := memoryItemFor(t, env, o.id, o.channel, "commitment", fmt.Sprintf("Commitment %d of owner %d", round+1, i+1), "1 day", due)
			items[o.id] = append(items[o.id], item)
			itemNudges = append(itemNudges, nudgeRow(t, env, o.id, item, "overdue_commitment", "open", "1 hour"))
		}
	}
	// The first two owners are each nudged of an item that is gone.
	firstGone := nudgeRow(t, env, first.id, uuid.New(), "stale_question", "open", "1 hour")
	cutGone := nudgeRow(t, env, cut.id, uuid.New(), "stale_question", "open", "1 hour")

	// The query cut at three: the first owner whole, then the second's first.
	now := time.Now()
	cutAtThree := actionableRead(now, uuid.Nil)
	cutAtThree.Limit = 3
	read, err := memoryModels.ListActionableForDigest(ctx, cutAtThree)
	if err != nil {
		t.Fatal(err)
	}
	var got []uuid.UUID
	for _, di := range read {
		got = append(got, di.Item.ID)
	}
	if want := []uuid.UUID{items[first.id][0], items[first.id][1], items[cut.id][0]}; !slices.Equal(got, want) {
		t.Errorf("the read cut at three took %v; want %v: the first owner's two, then the second's first", got, want)
	}

	// The pass on that read, told it was cut (full to its cap: past the cut,
	// stand-ins of the last owner's that are no item of theirs).
	listActionable = func(ctx context.Context, r memoryModels.ActionableRead) ([]memoryModels.DigestItem, error) {
		short := r
		short.Limit = 3
		page, err := memoryModels.ListActionableForDigest(ctx, short)
		if err != nil || len(page) == 0 {
			return page, err
		}
		last := page[len(page)-1].OwnerID
		for len(page) < r.Limit {
			page = append(page, memoryModels.DigestItem{OwnerID: last, Item: &memoryModels.MemoryItem{ID: uuid.New(), Kind: memoryModels.KindQuestion}})
		}
		return page, nil
	}
	t.Cleanup(func() { listActionable = memoryModels.ListActionableForDigest })
	freshNudgeWalk(t)
	raiseNudges(ctx, now)

	states := nudgeStates(t, env, owners[0].id, owners[1].id, owners[2].id)
	if states[firstGone] != "superseded" {
		t.Errorf("the first owner's nudge of a gone item is %q; want it superseded: they were read whole", states[firstGone])
	}
	if states[cutGone] != "open" {
		t.Errorf("the second owner's nudge of a gone item is %q; want it open as it was: the read was cut in their items", states[cutGone])
	}
	for _, n := range itemNudges {
		if states[n] != "open" {
			t.Errorf("the nudge %s of a commitment still overdue is %q; want it open", n, states[n])
		}
	}
}

// V-1278: the memory pass closed every open nudge it did not keep, of any
// kind, so an agent's regression nudge (not a memory signal) was superseded
// unread within the hour. A pass closes only its own signals' nudges.
func TestARegressionNudgeOutlivesTheMemoryPass(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	broker := integration.RecordMqtt(t)

	// Ana made an agent that started failing its tests, and is nudged of it
	// as the eval watcher does; beside it, a nudge of a memory item that is
	// gone.
	ana, _ := nudgeMember(t, env, dg, "ana")
	agent := uuid.New()
	regression, _, err := nudgeModels.Upsert(ctx, nudgeModels.UpsertInput{
		UserID: ana, Kind: nudgeModels.KindAgentRegression, Title: "An agent started failing its tests",
		CTAURL: "/app/settings/agents", CTAText: "Review the agent", SourceType: "agent", SourceID: agent.String(),
		Priority: 3, DedupKey: "agent_regression:" + agent.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	gone := nudgeRow(t, env, ana, uuid.New(), "stale_question", "open", "1 hour")
	raiseNudges(ctx, time.Now())

	got := nudgeStates(t, env, ana)
	if got[regression] != "open" {
		t.Errorf("ana's regression nudge is %q after a memory pass; want it open: it is not the pass's signal to close", got[regression])
	}
	if got[gone] != "superseded" {
		t.Errorf("the nudge of ana's gone memory item is %q; want it superseded", got[gone])
	}
	assertOneCleared(t, broker, ana, gone)
}

func TestTheNudgePassIsFlatInPeople(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	calls := integration.CountStoreCalls(t, env, dg.Endpoint)
	broker := integration.RecordMqtt(t)

	// people writes n members with a new stale question each, and n whose
	// one open nudge's item is gone.
	people := func(n int, tag string) (raised, resolved []uuid.UUID, gone map[uuid.UUID]uuid.UUID) {
		gone = map[uuid.UUID]uuid.UUID{}
		for i := range n {
			who, channel := nudgeMember(t, env, dg, fmt.Sprintf("raised%s%d", tag, i))
			memoryItemFor(t, env, who, channel, "question", "Who books the photographer?", "10 days", "NULL")
			raised = append(raised, who)
			done, _ := nudgeMember(t, env, dg, fmt.Sprintf("resolved%s%d", tag, i))
			gone[done] = nudgeRow(t, env, done, uuid.New(), "stale_question", "open", "1 hour")
			resolved = append(resolved, done)
		}
		return raised, resolved, gone
	}
	// pass runs one pass and answers the store calls it made: the
	// statements on the nudges, every statement, and the graph calls.
	pass := func() (nudges, all, graph int) {
		if busy := helpers.SettleBackground(10 * time.Second); len(busy) > 0 {
			t.Fatalf("still at work: %v", busy)
		}
		calls.Reset()
		raiseNudges(calls.Context(ctx), time.Now())
		if busy := helpers.SettleBackground(10 * time.Second); len(busy) > 0 {
			t.Fatalf("still at work: %v", busy)
		}
		return calls.Sent("workspace_nudges"), calls.Statements(), calls.Graph()
	}
	check := func(raised, resolved []uuid.UUID, gone map[uuid.UUID]uuid.UUID) {
		t.Helper()
		for _, who := range raised {
			events := nudgeEvents(t, broker, who)
			if len(events) != 1 || events[0].Action != "new" {
				t.Errorf("%s was told %+v; want one new", who, events)
			}
		}
		for _, who := range resolved {
			if got := nudgeStates(t, env, who)[gone[who]]; got != "superseded" {
				t.Errorf("%s's nudge of a gone item is %q; want superseded", who, got)
			}
			assertOneCleared(t, broker, who, gone[who])
		}
	}

	raised1, resolved1, gone1 := people(1, "a")
	nudges1, all1, graph1 := pass()
	check(raised1, resolved1, gone1)
	raised4, resolved4, gone4 := people(4, "b")
	nudges4, all4, graph4 := pass()
	check(raised4, resolved4, gone4)

	t.Logf("a pass for 1+1 people sent %d statements (%d on the nudges) and %d graph calls; for 5+4, %d (%d) and %d",
		all1, nudges1, graph1, all4, nudges4, graph4)
	if nudges4 != nudges1 {
		t.Errorf("a pass for 5 raised + 4 resolved people sent %d statements on the nudges; for 1 + 1, %d: want the same, one per step for everyone", nudges4, nudges1)
	}
}

// nudgeOwner is a member made by nudgeMember: their id and their channel.
type nudgeOwner struct{ id, channel uuid.UUID }

// nudgeOwnersInOrder makes a member for each name and answers them in the
// order the pass's read takes owners: by uuid.
func nudgeOwnersInOrder(t *testing.T, env *integration.Env, dg *integration.DgraphEnv, names ...string) []nudgeOwner {
	t.Helper()
	var owners []nudgeOwner
	for _, name := range names {
		id, channel := nudgeMember(t, env, dg, name)
		owners = append(owners, nudgeOwner{id, channel})
	}
	slices.SortFunc(owners, func(a, b nudgeOwner) int { return slices.Compare(a.id[:], b.id[:]) })
	return owners
}

// fillMemory gives the owner n open items of kind in their channel, in one
// statement; untouched and due are as memoryItemFor takes them.
func fillMemory(t *testing.T, env *integration.Env, o nudgeOwner, n int, kind, untouched, due string) {
	t.Helper()
	if _, err := env.PG.Exec(`INSERT INTO workspace_memory_items
		(kind, content, status, owner_user_id, channel_uuid, due_at, dedup_hash, created_at, updated_at)
		SELECT $1, 'Item ' || g, 'open', $2, $3, `+due+`, md5(random()::text || g), NOW() - $4::interval, NOW() - $4::interval
		FROM generate_series(1, $5::int) AS g`, kind, o.id, o.channel, untouched, n); err != nil {
		t.Fatal(err)
	}
}

// openNudgesOf counts the open nudges of a memory item.
func openNudgesOf(t *testing.T, env *integration.Env, item uuid.UUID) int {
	t.Helper()
	var n int
	if err := env.PG.QueryRow(`SELECT count(*) FROM workspace_nudges WHERE source_id = $1 AND status = 'open'`, item.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// assertReached: the pass reached the owner, so their stale question is
// raised and their nudge of an item that is gone is closed.
func assertReached(t *testing.T, env *integration.Env, o nudgeOwner, question, gone uuid.UUID, after string) {
	t.Helper()
	if n := openNudgesOf(t, env, question); n != 1 {
		t.Errorf("%s the last owner's stale question has %d open nudge(s); want 1: the pass never reached them", after, n)
	}
	if got := nudgeStates(t, env, o.id)[gone]; got != "superseded" {
		t.Errorf("%s the last owner's nudge of a gone item is %q; want it superseded: the pass never reached them", after, got)
	}
}

// openNudgeIDs is the ids of who's open nudges, after a pass that raised
// some: it fails when there are none.
func openNudgeIDs(t *testing.T, env *integration.Env, who uuid.UUID, after string) []uuid.UUID {
	t.Helper()
	var ids []uuid.UUID
	for id, status := range nudgeStates(t, env, who) {
		if status == "open" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		t.Fatalf("%s the first owner has no open nudge; want their overdue commitments nudged: that page read them whole", after)
	}
	return ids
}

// assertStillOpen fails when any of the first owner's open nudges closed on
// a pass that read from past them: a pass closes only for the owners it
// read, from where it started (SupersedeStale's lower bound).
func assertStillOpen(t *testing.T, env *integration.Env, who uuid.UUID, open []uuid.UUID, after string) {
	t.Helper()
	states := nudgeStates(t, env, who)
	closed := 0
	for _, id := range open {
		if states[id] != "open" {
			closed++
		}
	}
	if closed > 0 {
		t.Errorf("%s %d of the first owner's %d open nudge(s) closed; want none: the pass read from past them on", after, closed, len(open))
	}
}

// nudgePassEnv is a pass's world: Postgres, Dgraph and the broker.
func nudgePassEnv(t *testing.T) (context.Context, *integration.Env, *integration.DgraphEnv) {
	t.Helper()
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	integration.RecordMqtt(t)
	freshNudgeWalk(t)
	return ctx, env, dg
}

// freshNudgeWalk starts the pass's walk at the first owner, and starts it
// there again once the test is done: a cut read leaves where the next pass
// resumes in the process (nudgeWalk).
func freshNudgeWalk(t *testing.T) {
	t.Helper()
	nudgeWalk.Store(uuid.Nil)
	t.Cleanup(func() { nudgeWalk.Store(uuid.Nil) })
}

// V-1294: on a workspace over the read's cap every pass read the same first
// nudgeMaxRows items, so the owner the read was cut in, and everyone after
// them in uuid order, were never raised nor closed. The read is paged by
// owner: the next pass resumes at the cut, so a walk of passes reaches
// everyone.
func TestACappedWorkspaceReachesEveryOwner(t *testing.T) {
	ctx, env, dg := nudgePassEnv(t)
	owners := nudgeOwnersInOrder(t, env, dg, "ana", "bo", "zed")
	// The first two hold the cap between them: commitments two days
	// overdue, every one of them nudgeable.
	for _, o := range owners[:2] {
		fillMemory(t, env, o, nudgeMaxRows/2, "commitment", "1 day", "NOW() - interval '2 days'")
	}
	zed := owners[2]
	question := memoryItemFor(t, env, zed.id, zed.channel, "question", "Who books the photographer?", "10 days", "NULL")
	gone := nudgeRow(t, env, zed.id, uuid.New(), "stale_question", "open", "1 hour")

	raiseNudges(ctx, time.Now())
	if got := nudgeStates(t, env, zed.id)[gone]; got != "open" {
		t.Fatalf("after one pass zed's nudge of a gone item is %q; want it open: that read was cut before zed", got)
	}
	anaOpen := openNudgeIDs(t, env, owners[0].id, "after one pass")
	raiseNudges(ctx, time.Now())
	assertReached(t, env, zed, question, gone, "after two passes")
	assertStillOpen(t, env, owners[0].id, anaOpen, "after the second pass, read from bo on,")
}

// V-1294: one person with the cap's worth of items fills a whole page. The
// next pass resumes past them, not at them, or the walk would stop there.
func TestAPersonFillingTheCapDoesNotStopTheWalk(t *testing.T) {
	ctx, env, dg := nudgePassEnv(t)
	owners := nudgeOwnersInOrder(t, env, dg, "ana", "zed")
	fillMemory(t, env, owners[0], nudgeMaxRows, "commitment", "1 day", "NOW() - interval '2 days'")
	zed := owners[1]
	question := memoryItemFor(t, env, zed.id, zed.channel, "question", "Who books the photographer?", "10 days", "NULL")
	gone := nudgeRow(t, env, zed.id, uuid.New(), "stale_question", "open", "1 hour")

	raiseNudges(ctx, time.Now())
	anaOpen := openNudgeIDs(t, env, owners[0].id, "after one pass")
	raiseNudges(ctx, time.Now())
	assertReached(t, env, zed, question, gone, "after two passes")
	assertStillOpen(t, env, owners[0].id, anaOpen, "after the second pass, read from past ana on,")
}

// V-1294: the read had no age bound, so items the pass never nudges of
// (commitments overdue longer than NeedsMeNowDays, questions stale longer,
// commitments with no due date) filled its cap ahead of the owners it could
// nudge. The read is bounded by age to what the pass may nudge of (and
// V-1333: takes commitments by their due date alone); an old item's open
// nudge still closes, its owner read whole.
func TestItemsTooOldToNudgeAreNotRead(t *testing.T) {
	ctx, env, dg := nudgePassEnv(t)
	owners := nudgeOwnersInOrder(t, env, dg, "ana", "zed")
	ana, zed := owners[0], owners[1]
	fillMemory(t, env, ana, nudgeMaxRows/2, "commitment", "1 day", "NOW() - interval '40 days'")
	fillMemory(t, env, ana, nudgeMaxRows/4, "question", "60 days", "NULL")
	fillMemory(t, env, ana, nudgeMaxRows/4, "commitment", "30 days", "NULL")
	old := memoryItemFor(t, env, ana.id, ana.channel, "commitment", "Book the caterer", "1 day", "NOW() - interval '40 days'")
	oldNudge := nudgeRow(t, env, ana.id, old, "overdue_commitment", "open", "1 hour")
	question := memoryItemFor(t, env, zed.id, zed.channel, "question", "Who books the photographer?", "10 days", "NULL")
	gone := nudgeRow(t, env, zed.id, uuid.New(), "stale_question", "open", "1 hour")

	raiseNudges(ctx, time.Now())
	assertReached(t, env, zed, question, gone, "after one pass")
	if got := nudgeStates(t, env, ana.id)[oldNudge]; got != "superseded" {
		t.Errorf("ana's nudge of a commitment 40 days overdue is %q; want it superseded: ana was read whole", got)
	}
}

// V-1333: the read also took commitments untouched for a week, but the pass
// nudges of a commitment by its due date alone (commitmentNeedsMeNow): an
// undated one, or one not yet due, was read and never nudged of. A full page
// of them hid the owners after them for a pass. The read takes commitments
// by their due date only, so the owner after them is reached in the same
// pass, and ana, whose items are none of them read, still has her nudge of
// one closed.
func TestCommitmentsThePassCannotNudgeDoNotFillTheRead(t *testing.T) {
	ctx, env, dg := nudgePassEnv(t)
	owners := nudgeOwnersInOrder(t, env, dg, "ana", "zed")
	ana, zed := owners[0], owners[1]
	// A page of each, untouched for ten days (inside the stale reach):
	// undated, and due in five days. Either alone would fill the read.
	fillMemory(t, env, ana, nudgeMaxRows, "commitment", "10 days", "NULL")
	fillMemory(t, env, ana, nudgeMaxRows, "commitment", "10 days", "NOW() + interval '5 days'")
	undated := memoryItemFor(t, env, ana.id, ana.channel, "commitment", "Book the caterer", "10 days", "NULL")
	undatedNudge := nudgeRow(t, env, ana.id, undated, "overdue_commitment", "open", "1 hour")
	question := memoryItemFor(t, env, zed.id, zed.channel, "question", "Who books the photographer?", "10 days", "NULL")
	gone := nudgeRow(t, env, zed.id, uuid.New(), "stale_question", "open", "1 hour")

	raiseNudges(ctx, time.Now())
	assertReached(t, env, zed, question, gone, "after one pass")
	if got := nudgeStates(t, env, ana.id)[undatedNudge]; got != "superseded" {
		t.Errorf("ana's nudge of an undated commitment is %q; want it superseded: ana was read whole", got)
	}
}

// V-1294: the read's age bound never cuts an item the pass nudges of: a
// commitment due on the oldest day it still needs its person
// (commitmentNeedsMeNow), and a question stale since that day
// (questionNeedsMeNow), are both raised.
func TestTheOldestNudgeableItemsAreRead(t *testing.T) {
	ctx, env, dg := nudgePassEnv(t)
	member, channel := nudgeMember(t, env, dg, "ana")
	now := time.Now()
	// ana keeps no zone, so her days are UTC's (ownerZones.zoneOf), never the
	// server's; her due day is kept the way memoryDueAt keeps one.
	y, m, d := now.UTC().Date()
	oldest := time.Date(y, m, d-NeedsMeNowDays, 0, 0, 1, 0, time.UTC)
	due, ok := memoryDueAt(oldest.Format("2006-01-02"))
	if !ok {
		t.Fatalf("memoryDueAt(%q) is no day", oldest.Format("2006-01-02"))
	}
	commitment := memoryItemFor(t, env, member, channel, "commitment", "Send the venue deposit", "1 day",
		fmt.Sprintf("'%s'::timestamptz", due.Format(time.RFC3339)))
	untouched := fmt.Sprintf("%d seconds", int(now.Sub(oldest.Add(-nudgeStaleAfter)).Seconds()))
	question := memoryItemFor(t, env, member, channel, "question", "Who signs the lease?", untouched, "NULL")

	raiseNudges(ctx, now)
	if n := openNudgesOf(t, env, commitment); n != 1 {
		t.Errorf("the commitment due %s, %d days before today, has %d open nudge(s); want 1", oldest.Format(time.RFC3339), NeedsMeNowDays, n)
	}
	if n := openNudgesOf(t, env, question); n != 1 {
		t.Errorf("the question stale since %s, %d days before today, has %d open nudge(s); want 1", oldest.Format(time.RFC3339), NeedsMeNowDays, n)
	}
}
