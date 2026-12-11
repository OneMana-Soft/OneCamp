package business

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// freshSinks gives a test sinks of its own, in the Outbox's registry and the
// log's, and puts the server's back after.
func freshSinks(t *testing.T) {
	t.Helper()
	savedOutbox := outboxBusiness.Sinks
	sinksMu.Lock()
	savedKinds, savedHanded := sinksOf, handedTo
	sinksOf, handedTo = map[string][]string{}, map[string]outboxBusiness.Sink{}
	sinksMu.Unlock()
	outboxBusiness.Sinks = &outboxBusiness.Registry{}
	t.Cleanup(func() {
		outboxBusiness.Sinks = savedOutbox
		sinksMu.Lock()
		sinksOf, handedTo = savedKinds, savedHanded
		sinksMu.Unlock()
	})
}

func nothing(context.Context, string, Entry) error { return nil }

// An entry a sink wants is one event for it, naming the entry by its number,
// keyed by its task so one task's changes reach the sink in the order they
// were made; an entry no sink wants is none.
func TestAnEntryIsAnEventForTheSinksThatWantIt(t *testing.T) {
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
	RegisterSink(Sink{Name: "history", Kinds: []string{KindUpdated, KindDeleted}, Run: nothing})
	got := eventsFor(context.Background(), []Change{change("t1", KindUpdated), change("t2", KindCreated), change("t3", KindDeleted)}, []int64{41, 42, 43})
	want := []outboxBusiness.Entry{
		{Topic: Topic, Kind: KindUpdated, Key: "task:t1", Actor: "u1", Sinks: []string{"hooks", "history"},
			Entities: map[string]string{"sequence": "41", "task": "t1", "project": "p1"}},
		{Topic: Topic, Kind: KindDeleted, Key: "task:t3", Actor: "u1", Sinks: []string{"history"},
			Entities: map[string]string{"sequence": "43", "task": "t3", "project": "p1"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events %+v\nwant %+v", got, want)
	}
}

// A bulk import's entries reach no sink: nobody is sent history
// (DispatchEvent). A workflow's or an agent's write carries its marks across,
// so a listener it reaches knows it, and a workflow never wakes itself.
func TestAnEventCarriesTheWritersMarks(t *testing.T) {
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
	cs, seqs := []Change{change("t1", KindUpdated)}, []int64{7}
	if got := eventsFor(context.WithValue(context.Background(), helpers.BulkImportContextKey, true), cs, seqs); len(got) != 0 {
		t.Errorf("a bulk import's change is %+v, want no event", got)
	}
	ctx := helpers.WithAgentWrite(helpers.WithWorkflowGenerated(context.Background()))
	got := eventsFor(ctx, cs, seqs)
	if len(got) != 1 || got[0].Entities["workflow"] != "1" || got[0].Entities["agent_write"] != "1" || got[0].Entities["github"] != "" {
		t.Fatalf("a workflow's agent's change is %+v, want its two marks", got)
	}
	var marks []bool
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(ctx context.Context, _ string, _ Entry) error {
		marks = []bool{helpers.IsWorkflowGenerated(ctx), helpers.IsAgentWrite(ctx), helpers.IsGitHubOrigin(ctx)}
		return nil
	}})
	l := &fakeLog{next: 7}
	swapIn(t, l)
	Record(context.Background(), change("t1", KindUpdated))
	run := outboxBusiness.Event{EventID: "e7", Entities: got[0].Entities}
	if err := runSinkOf(t, "hooks", run); err != nil || !reflect.DeepEqual(marks, []bool{true, true, false}) {
		t.Errorf("the sink ran with marks %v (err %v), want the workflow's and the agent's alone", marks, err)
	}
}

// The sink is handed the entry as the log keeps it and the event's own id,
// the same on every try. An entry gone since (pruned) is done; a log that
// can't be read is tried again.
func TestASinkReadsItsEntryFromTheLog(t *testing.T) {
	freshSinks(t)
	var ran []Entry
	var ids []string
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(_ context.Context, id string, e Entry) error {
		ran, ids = append(ran, e), append(ids, id)
		return nil
	}})
	l := &fakeLog{next: 41}
	swapIn(t, l)
	kept := Record(context.Background(), change("t1", KindUpdated), change("t2", KindUpdated))
	if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e42", Entities: map[string]string{"sequence": "42"}}); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || !reflect.DeepEqual(ran[0], kept[1]) || ids[0] != "e42" {
		t.Fatalf("the sink ran with %+v and ids %v, want entry 42 as kept, with e42", ran, ids)
	}
	l.oldest = 41
	if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e40", Entities: map[string]string{"sequence": "40"}}); err != nil || len(ran) != 1 {
		t.Errorf("a pruned entry ran the sink (%d runs, err %v), want it done", len(ran), err)
	}
	for _, bad := range []string{"", "x", "0"} {
		if err := runSinkOf(t, "hooks", outboxBusiness.Event{Entities: map[string]string{"sequence": bad}}); err != nil || len(ran) != 1 {
			t.Errorf("sequence %q ran the sink (%d runs, err %v), want nothing", bad, len(ran), err)
		}
	}
	gone := errors.New("the database is gone")
	rowsAfter = func(context.Context, int64, int) ([]Row, error) { return nil, gone }
	if err := runSinkOf(t, "hooks", outboxBusiness.Event{Entities: map[string]string{"sequence": "41"}}); !errors.Is(err, gone) {
		t.Errorf("an unreadable log answered %v, want its error, to try again", err)
	}
}

// A sink with no kinds is for nothing, and refused as the Outbox refuses one
// with no name.
func TestASinkNeedsKinds(t *testing.T) {
	freshSinks(t)
	defer func() {
		if recover() == nil {
			t.Error("a sink with no kinds was registered")
		}
	}()
	RegisterSink(Sink{Name: "hooks", Run: nothing})
}

// runSinkOf runs the Outbox sink the log registered as name, as the drain
// would. The Outbox has it: a second sink of that name is refused.
func runSinkOf(t *testing.T, name string, ev outboxBusiness.Event) error {
	t.Helper()
	sinksMu.RLock()
	s, ok := handedTo[name]
	sinksMu.RUnlock()
	if !ok || s.Topic != Topic {
		t.Fatalf("no sink %q of %s: %+v", name, Topic, s)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Errorf("the outbox hasn't sink %q of %s", name, Topic)
			}
		}()
		outboxBusiness.Sinks.Register(outboxBusiness.Sink{Topic: Topic, Name: name, Run: s.Run})
	}()
	return s.Run(context.Background(), ev)
}

// A token's write carries every mark it has across, the token's among them,
// so the listeners its task's event reaches hold an AI teammate it sets going
// to a member's powers, as when the event is dispatched straight from the
// write (HANDOFF-MARK). An entry written before (its marks one by one, by
// name) runs as it did, as no token's.
func TestAnEventCarriesEveryMarkOfTheWrite(t *testing.T) {
	cs, seqs := []Change{change("t1", KindUpdated)}, []int64{7}
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
	ctx := helpers.Quietly(helpers.WithGitHubOrigin(context.WithValue(context.Background(), helpers.ApiTokenIDContextKey, "tok-1")))
	got := eventsFor(ctx, cs, seqs)
	if len(got) != 1 || got[0].Entities[marksEntity] == "" || got[0].Entities["github"] != "1" {
		t.Fatalf("a token's change is %+v, want all its marks and the old names'", got)
	}
	for name, c := range map[string]struct {
		entities             map[string]string
		token, quiet, github bool
	}{
		"a token's entry":         {got[0].Entities, true, true, true},
		"an entry from before it": {map[string]string{"sequence": "7", "task": "t1", "github": "1"}, false, false, true},
	} {
		var token, quiet, github bool
		freshSinks(t)
		RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(ctx context.Context, _ string, _ Entry) error {
			token, quiet, github = helpers.ActsThroughToken(ctx), helpers.Quiet(ctx), helpers.IsGitHubOrigin(ctx)
			return nil
		}})
		swapIn(t, &fakeLog{next: 7})
		Record(context.Background(), change("t1", KindUpdated))
		if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e7", Entities: c.entities}); err != nil ||
			token != c.token || quiet != c.quiet || github != c.github {
			t.Errorf("%s ran its sink as token=%v quiet=%v github=%v (err %v), want %v %v %v", name, token, quiet, github, err, c.token, c.quiet, c.github)
		}
	}
}

// A stranger's submission carries the door it came through to the sink; an
// event written before doors were named ("1") is a form's.
func TestAnEventCarriesTheDoorAStrangersWordsCameThrough(t *testing.T) {
	cs, seqs := []Change{change("t1", KindUpdated)}, []int64{7}
	for _, c := range []struct {
		ctx       context.Context
		value     string
		entity    string
		wantDoor  string
		wantEvent bool
	}{
		{helpers.WithSubmissionDoor(context.Background(), "mail"), "mail", "", "mail", true},
		{helpers.WithPublicSubmission(context.Background()), "form", "", "form", true},
		{context.Background(), "", "1", "form", false},
	} {
		freshSinks(t)
		RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
		got := eventsFor(c.ctx, cs, seqs)
		if len(got) != 1 || got[0].Entities["public_submission"] != c.value {
			t.Fatalf("event %+v, want public_submission %q", got, c.value)
		}
		entities := got[0].Entities
		if !c.wantEvent {
			entities["public_submission"] = c.entity
		}
		door := ""
		freshSinks(t)
		RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(ctx context.Context, _ string, _ Entry) error {
			door = helpers.SubmissionDoor(ctx)
			return nil
		}})
		swapIn(t, &fakeLog{next: 7})
		Record(context.Background(), change("t1", KindUpdated))
		if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e7", Entities: entities}); err != nil || door != c.wantDoor {
			t.Errorf("the sink ran with door %q (err %v), want %q", door, err, c.wantDoor)
		}
	}
}

// A member's door (a message sent to triage) reaches the sink by name and
// never as a stranger's mark; a stranger's submission carries only its own.
func TestAnEventCarriesAMembersDoorWithoutAStrangersMark(t *testing.T) {
	cs, seqs := []Change{change("t1", KindUpdated)}, []int64{7}
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
	got := eventsFor(helpers.WithArrivalDoor(context.Background(), "chat"), cs, seqs)
	if len(got) != 1 || got[0].Entities["arrival_door"] != "chat" || got[0].Entities["public_submission"] != "" {
		t.Fatalf("event %+v", got)
	}
	if got := eventsFor(helpers.WithPublicSubmission(context.Background()), cs, seqs); len(got) != 1 || got[0].Entities["arrival_door"] != "" {
		t.Fatalf("a stranger's submission named a member's door: %+v", got)
	}
	var door string
	var public bool
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(ctx context.Context, _ string, _ Entry) error {
		door, public = helpers.ArrivalDoor(ctx), helpers.IsPublicSubmission(ctx)
		return nil
	}})
	swapIn(t, &fakeLog{next: 7})
	Record(context.Background(), change("t1", KindUpdated))
	if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e7", Entities: map[string]string{"sequence": "7", "arrival_door": "chat"}}); err != nil || door != "chat" || public {
		t.Errorf("the sink ran with door %q public %v (err %v)", door, public, err)
	}
}

// A write made on a context holding the server's own read
// (helpers.WithSystemRead) runs its sinks without it: the Outbox entry, kept
// and tried again for hours, carries the write's marks and never the grant,
// so a sink and the listeners it reaches (business/Task's task events) read
// with the access checks (CODE-REVIEWER-884 item 1).
func TestAWriteUnderTheServersOwnReadRunsItsSinksWithoutIt(t *testing.T) {
	cs, seqs := []Change{change("t1", KindUpdated)}, []int64{7}
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
	got := eventsFor(helpers.WithSystemRead(helpers.WithGitHubOrigin(context.Background())), cs, seqs)
	if len(got) != 1 || strings.Contains(got[0].Entities[marksEntity], "system_read") {
		t.Fatalf("the write's event is %+v, want one without the server's own read", got)
	}
	var system, github bool
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(ctx context.Context, _ string, _ Entry) error {
		system, github = helpers.IsSystemRead(ctx), helpers.IsGitHubOrigin(ctx)
		return nil
	}})
	swapIn(t, &fakeLog{next: 7})
	Record(context.Background(), change("t1", KindUpdated))
	if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e7", Entities: got[0].Entities}); err != nil || system || !github {
		t.Errorf("the sink ran with system read %v and GitHub %v (err %v), want false and true", system, github, err)
	}
}

// A sink reads the store itself: it runs after the write, perhaps hours after
// (a try again), so what the write read of the store (a project with no cycle
// schedule, tasks it made open) is never written on the Outbox entry, and an
// entry that carries it anyway runs its sink without it
// (CODE-REVIEWER-884 item 3).
func TestASinkReadsTheStoreItself(t *testing.T) {
	cs, seqs := []Change{change("t1", KindUpdated)}, []int64{7}
	project, task := uuid.New(), uuid.New()
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: nothing})
	ctx := helpers.WithNoCycleSchedule(helpers.WithOpenTasks(helpers.WithGitHubOrigin(context.Background()), task), project)
	got := eventsFor(ctx, cs, seqs)
	if len(got) != 1 || got[0].Entities["github"] != "1" {
		t.Fatalf("the write's event is %+v, want one with its GitHub mark", got)
	}
	if marks := got[0].Entities[marksEntity]; strings.Contains(marks, "no_cycle_schedule") || strings.Contains(marks, "open_tasks") {
		t.Errorf("the Outbox entry carries what the write read of the store: %s", marks)
	}
	var noSchedule, open, github bool
	freshSinks(t)
	RegisterSink(Sink{Name: "hooks", Kinds: []string{KindUpdated}, Run: func(ctx context.Context, _ string, _ Entry) error {
		noSchedule, open, github = helpers.NoCycleSchedule(ctx, project), helpers.TasksOpen(ctx, task.String()), helpers.IsGitHubOrigin(ctx)
		return nil
	}})
	swapIn(t, &fakeLog{next: 7})
	Record(context.Background(), change("t1", KindUpdated))
	carried := `{"github":true,"no_cycle_schedule":"` + project.String() + `","open_tasks":["` + task.String() + `"]}`
	if err := runSinkOf(t, "hooks", outboxBusiness.Event{EventID: "e7", Entities: map[string]string{"sequence": "7", marksEntity: carried}}); err != nil ||
		noSchedule || open || !github {
		t.Errorf("a sink of an entry carrying the store's reads ran with no cycle schedule %v, task open %v, GitHub %v (err %v), want false false true",
			noSchedule, open, github, err)
	}
}
