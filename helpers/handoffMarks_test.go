package helpers

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

// handoffMark is one mark: how a context gets it, and what its readers say.
type handoffMark struct {
	name string
	set  func(context.Context) context.Context
	read func(context.Context) string
}

func handoffMarksUnderTest() []handoffMark {
	at := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	change, project, task := uuid.MustParse("6f1c1f64-3b8e-4a3e-9c55-0f3e0b0d0001"), uuid.MustParse("6f1c1f64-3b8e-4a3e-9c55-0f3e0b0d0002"), uuid.MustParse("6f1c1f64-3b8e-4a3e-9c55-0f3e0b0d0003")
	value := func(c context.Context, k any) string { return fmt.Sprint(c.Value(k)) }
	return []handoffMark{
		{"github", WithGitHubOrigin, func(c context.Context) string { return fmt.Sprint(IsGitHubOrigin(c)) }},
		{"public submission", func(c context.Context) context.Context { return WithSubmissionDoor(c, "intake") },
			func(c context.Context) string { return fmt.Sprint(IsPublicSubmission(c), SubmissionDoor(c)) }},
		{"member's door", func(c context.Context) context.Context { return WithArrivalDoor(c, "chat") },
			func(c context.Context) string { v, _ := c.Value(arrivalDoorKey{}).(string); return v }},
		{"agent write", WithAgentWrite, func(c context.Context) string { return fmt.Sprint(IsAgentWrite(c)) }},
		{"action", func(c context.Context) context.Context { return WithOrigin(c, "bulk-1") },
			func(c context.Context) string { id, ok := OriginOf(c); return fmt.Sprint(id, ok) }},
		{"through a token", WithActsThroughToken, func(c context.Context) string { return value(c, actsThroughTokenKey) }},
		{"token id", func(c context.Context) context.Context { return context.WithValue(c, ApiTokenIDContextKey, "tok-1") },
			func(c context.Context) string { return GetApiTokenID(c) + fmt.Sprint(ActsThroughToken(c)) }},
		{"token's agent", func(c context.Context) context.Context { return context.WithValue(c, ApiAgentIDContextKey, "agent-1") }, GetApiAgentID},
		{"token's scopes", func(c context.Context) context.Context {
			return context.WithValue(c, ApiScopesContextKey, []string{"tasks:read", "tasks:write"})
		}, func(c context.Context) string { return fmt.Sprint(GetApiScopes(c)) }},
		{"app", func(c context.Context) context.Context { return context.WithValue(c, ApiAppIDContextKey, "app-1") }, GetApiAppID},
		{"call change", func(c context.Context) context.Context { return WithCallChange(c, change) },
			func(c context.Context) string { id, ok := CallChange(c); return fmt.Sprint(id, ok) }},
		{"quiet", Quietly, func(c context.Context) string { return value(c, quietKey{}) }},
		{"bulk import", func(c context.Context) context.Context { return context.WithValue(c, BulkImportContextKey, true) },
			func(c context.Context) string { return fmt.Sprint(IsBulkImport(c), Quiet(c)) }},
		{"workflow generated", WithWorkflowGenerated, func(c context.Context) string { return fmt.Sprint(IsWorkflowGenerated(c)) }},
		{"import time", func(c context.Context) context.Context { return WithImportTimestamp(c, at) },
			func(c context.Context) string {
				if t := GetImportTimestamp(c); t != nil {
					return t.UTC().String()
				}
				return "none"
			}},
		{"workspace only", WithWorkspaceOnly, func(c context.Context) string { return fmt.Sprint(IsWorkspaceOnly(c)) }},
		{"message kind", func(c context.Context) context.Context { return WithMessageKind(c, KindHuddle) }, MessageKind},
		{"remote brain", func(c context.Context) context.Context { return WithRemoteBrain(c, "agent-2") },
			func(c context.Context) string { id, ok := RemoteBrain(c); return fmt.Sprint(id, ok) }},
		{"zone", func(c context.Context) context.Context { return WithZone(c, "Asia/Kolkata") },
			func(c context.Context) string { return ZoneOf(c).String() }},
		{"no cycle schedule", func(c context.Context) context.Context { return WithNoCycleSchedule(c, project) },
			func(c context.Context) string { return fmt.Sprint(NoCycleSchedule(c, project)) }},
		{"open task", func(c context.Context) context.Context { return WithOpenTasks(c, task) },
			func(c context.Context) string { return fmt.Sprint(TasksOpen(c, task.String())) }},
	}
}

// handoffGrantsUnderTest is the context's grants: what lets the work past
// an access check. None crosses (Marks), and every test of a mark's trip
// reads them too, so a mark that comes back as a grant fails.
func handoffGrantsUnderTest() []handoffMark {
	return []handoffMark{
		{"system read", WithSystemRead, func(c context.Context) string { return fmt.Sprint(IsSystemRead(c)) }},
	}
}

// crossed is ctx's marks after the trip a hand-off makes: read, written as
// JSON, read back and put on a fresh context.
func crossed(t *testing.T, ctx context.Context, fresh bool, tasks ...string) context.Context {
	t.Helper()
	b, err := json.Marshal(MarksOf(ctx, tasks...))
	if err != nil {
		t.Fatal(err)
	}
	var back Marks
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	return back.Context(context.Background(), fresh)
}

// Each mark, alone and with all the others, reads the same on the far side of
// the trip as on this one, and a context with none gains none.
func TestEveryMarkReadsTheSameAfterTheHandOff(t *testing.T) {
	marks := handoffMarksUnderTest()
	task := uuid.MustParse("6f1c1f64-3b8e-4a3e-9c55-0f3e0b0d0003").String()
	all := context.Background()
	for _, m := range marks {
		all = m.set(all)
		one := m.set(context.Background())
		if got, want := m.read(crossed(t, one, true, task)), m.read(one); got != want {
			t.Errorf("%s read %q before the hand-off and %q after it", m.name, want, got)
		}
		if got, plain := m.read(crossed(t, context.Background(), true, task)), m.read(context.Background()); got != plain {
			t.Errorf("a context without %s read %q after the hand-off, %q before", m.name, got, plain)
		}
	}
	back := crossed(t, all, true, task)
	for _, m := range marks {
		if got, want := m.read(back), m.read(all); got != want {
			t.Errorf("with every mark set, %s read %q before the hand-off and %q after it", m.name, want, got)
		}
	}
	// Every field of Marks is one of these: a field the table doesn't set is a
	// mark this test never sends across.
	v := reflect.ValueOf(MarksOf(all, task))
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Errorf("Marks.%s is never set by this test's marks: add the mark it carries to handoffMarksUnderTest", v.Type().Field(i).Name)
		}
	}
}

// Each mark crosses alone as itself and as nothing else: set by itself, every
// mark's reader reads on the far side what it read on this one, and the
// marks read back are the marks sent. A restore that turns one mark into
// another (a token's work into the server's own read, a restriction into a
// grant) fails here, which the test above can't see: it reads each mark only
// by its own reader. Comparing with the same context before the trip keeps
// the overlaps the marks are built with (a bulk import is quiet, a token's id
// acts through a token).
func TestEachMarkCrossesAloneAsItselfOnly(t *testing.T) {
	marks := handoffMarksUnderTest()
	readers := append(handoffMarksUnderTest(), handoffGrantsUnderTest()...)
	task := uuid.MustParse("6f1c1f64-3b8e-4a3e-9c55-0f3e0b0d0003").String()
	for _, m := range marks {
		one := m.set(context.Background())
		back := crossed(t, one, true, task)
		for _, o := range readers {
			if got, want := o.read(back), o.read(one); got != want {
				t.Errorf("%s crossed alone, and %s read %q before the hand-off and %q after it", m.name, o.name, want, got)
			}
		}
		sent, err := json.Marshal(MarksOf(one, task))
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(MarksOf(back, task))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(sent) {
			t.Errorf("%s crossed alone as %s, want %s", m.name, got, sent)
		}
	}
}

// The server's own read (helpers.WithSystemRead) never crosses, alone or
// with every mark: it is a read site's own word that it reads with no one's
// access, said where background work reads, never a fact of the work. Carried
// on the hand-off it would let whatever the far side does skip the access
// checks a listener's gates make (business/AIAgent originCanAddressSurface
// reads the task through GetDgraphTaskInfo), on every worker and on every
// retry of an entry hours old (CODE-REVIEWER-884 item 1).
func TestASystemReadNeverCrosses(t *testing.T) {
	task := uuid.MustParse("6f1c1f64-3b8e-4a3e-9c55-0f3e0b0d0003").String()
	all := context.Background()
	for _, m := range handoffMarksUnderTest() {
		all = m.set(all)
	}
	for _, g := range handoffGrantsUnderTest() {
		for name, ctx := range map[string]context.Context{"alone": g.set(context.Background()), "with every mark": g.set(all)} {
			if got, want := g.read(crossed(t, ctx, true, task)), g.read(context.Background()); got != want {
				t.Errorf("%s, %s, read %q on the far side of the hand-off, want %q: it crossed", g.name, name, got, want)
			}
		}
		with, err := json.Marshal(MarksOf(g.set(all), task))
		if err != nil {
			t.Fatal(err)
		}
		without, err := json.Marshal(MarksOf(all, task))
		if err != nil {
			t.Fatal(err)
		}
		if string(with) != string(without) {
			t.Errorf("%s is written on the hand-off: %s, want %s", g.name, with, without)
		}
	}
	// The in-process dispatch takes it off the same way (WithoutSystemRead),
	// and leaves every mark as it was.
	if back := WithoutSystemRead(WithSystemRead(all)); IsSystemRead(back) {
		t.Error("WithoutSystemRead left the server's own read on")
	} else {
		for _, m := range handoffMarksUnderTest() {
			if got, want := m.read(back), m.read(all); got != want {
				t.Errorf("WithoutSystemRead changed %s: %q, want %q", m.name, got, want)
			}
		}
	}
}

// A token's work stays a token's across: the id the API token middleware
// sets, and the mark an agent's job keeps once the id is gone.
func TestATokensWorkActsAsAMemberAfterTheHandOff(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"the token's call":       context.WithValue(context.Background(), ApiTokenIDContextKey, "tok-1"),
		"work a token asked for": WithActsThroughToken(context.Background()),
	} {
		if !ActsThroughToken(crossed(t, ctx, false)) {
			t.Errorf("%s acts beyond a member's powers on the far side", name)
		}
	}
	if ActsThroughToken(crossed(t, context.Background(), false)) {
		t.Error("a member's own work came back as a token's")
	}
}

// The call's change id crosses taken: the far side reads it but takes none,
// so no second change set is made under the call's id.
func TestACallsChangeCrossesTaken(t *testing.T) {
	id := uuid.New()
	back := crossed(t, WithCallChange(context.Background(), id), false)
	if got, ok := CallChange(back); !ok || got != id {
		t.Fatalf("the call's change came back as %s %v", got, ok)
	}
	if got := TakeCallChange(back); got != uuid.Nil {
		t.Errorf("the far side took the call's change id %s", got)
	}
}

// What the write read of the store holds only while the work is fresh, and
// only the work's own tasks cross open.
func TestTheStoresReadsHoldOnlyWhileFresh(t *testing.T) {
	made, other, project := uuid.New(), uuid.New(), uuid.New()
	ctx := WithNoCycleSchedule(WithOpenTasks(context.Background(), made, other), project)
	fresh := crossed(t, ctx, true, made.String())
	if !TasksOpen(fresh, made.String()) || !NoCycleSchedule(fresh, project) {
		t.Error("a fresh hand-off lost what its write read of the store")
	}
	if TasksOpen(fresh, other.String()) {
		t.Error("another task of the batch crossed open with this work")
	}
	stale := crossed(t, ctx, false, made.String())
	if TasksOpen(stale, made.String()) || NoCycleSchedule(stale, project) {
		t.Error("work taken late still trusts what its write read of the store")
	}
}

// An entry from before the token's mark crossed (v1) says nothing of a token,
// and reads as none: the marks it does carry still come back.
func TestAMarksEntryFromBeforeTheTokenReadsAsNoToken(t *testing.T) {
	var old Marks
	if err := json.Unmarshal([]byte(`{"github":true,"public_submission":true,"agent_write":true,"action":"bulk-1"}`), &old); err != nil {
		t.Fatal(err)
	}
	ctx := old.Context(context.Background(), true)
	if ActsThroughToken(ctx) {
		t.Error("an old entry was taken for a token's")
	}
	if id, _ := OriginOf(ctx); !IsGitHubOrigin(ctx) || SubmissionDoor(ctx) != FormDoor || !IsAgentWrite(ctx) || id != "bulk-1" {
		t.Errorf("an old entry's marks came back as github=%v door=%q agent=%v action=%q",
			IsGitHubOrigin(ctx), SubmissionDoor(ctx), IsAgentWrite(ctx), id)
	}
}
