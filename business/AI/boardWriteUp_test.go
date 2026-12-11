package business

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	"github.com/akashc777/OneCamp/business/Board/scene"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

func TestAWriteUpReadsOneObjectAndItsSingleItemLists(t *testing.T) {
	for name, out := range map[string]string{
		"lists of one": `{"title":"Beta","themes":[{"title":"Ship","points":["In December"],"item_ids":["t1"]}],` +
			`"decisions":[{"text":"Keep the free plan","item_ids":["t2"]}],"actions":[{"text":"Ship it","owner":"Mia","due":"2026-12-01","item_ids":["t1"]}]}`,
		"lone items written bare": "```json\n" + `{"title":"Beta","themes":{"title":"Ship","points":"In December","item_ids":"t1"},` +
			`"decisions":{"text":"Keep the free plan","item_ids":"t2"},"actions":{"text":"Ship it","owner":"Mia","due":"2026-12-01","item_ids":"t1"}}` + "\n```",
	} {
		w, ok := parseWriteUp(out)
		if !ok || len(w.Themes) != 1 || len(w.Decisions) != 1 || len(w.Actions) != 1 {
			t.Fatalf("%s: %+v, %v", name, w, ok)
		}
		if w.Themes[0].Points[0] != "In December" || w.Themes[0].ItemIDs[0] != "t1" || w.Decisions[0].ItemIDs[0] != "t2" {
			t.Errorf("%s: a single item was lost: %+v", name, w)
		}
		if a := w.Actions[0]; a.Owner == nil || a.Owner.Name != "Mia" || a.Due == nil || *a.Due != "2026-12-01" {
			t.Errorf("%s: the action's owner or date was lost: %+v", name, a)
		}
	}
	if _, ok := parseWriteUp(`[{"title":"Ship"}]`); ok {
		t.Error("a bare list stood as the one object")
	}
	if _, ok := parseWriteUp(`{"title":"Nothing","themes":[],"decisions":[],"actions":[]}`); ok {
		t.Error("an answer with nothing in it stood")
	}
}

func TestAWriteUpKeepsOnlyTheItemsInScope(t *testing.T) {
	bad := "next tuesday"
	due := "2026-12-01"
	w := cleanWriteUp(context.Background(), BoardWriteUp{
		Title:     "  Beta\twrite-up ",
		Themes:    []WriteUpTheme{{Title: "Ship", Points: []string{"", "In December"}, ItemIDs: []string{"t1", "elsewhere", "t1"}}, {Title: " "}},
		Decisions: []WriteUpDecision{{Text: "Keep it", ItemIDs: []string{"elsewhere"}}, {Text: ""}},
		Actions:   []WriteUpAction{{Text: "Ship", Due: &due}, {Text: "Plan", Due: &bad}},
	}, map[string]string{"t1": "Ship the beta"})
	if w.Title != "Beta write-up" || len(w.Themes) != 1 || len(w.Decisions) != 1 || len(w.Actions) != 2 {
		t.Fatalf("cleaned: %+v", w)
	}
	if got := w.Themes[0].ItemIDs; len(got) != 1 || got[0] != "t1" || len(w.Themes[0].Points) != 1 {
		t.Errorf("a theme kept %v, %v", got, w.Themes[0].Points)
	}
	if w.Decisions[0].ItemIDs == nil || len(w.Decisions[0].ItemIDs) != 0 {
		t.Errorf("an id not in scope stayed, or the list went null: %#v", w.Decisions[0].ItemIDs)
	}
	if w.Actions[0].Due == nil || *w.Actions[0].Due != "2026-12-01" || w.Actions[1].Due != nil {
		t.Errorf("due dates: %+v", w.Actions)
	}
	empty := cleanWriteUp(context.Background(), BoardWriteUp{}, nil)
	if empty.Themes == nil || empty.Decisions == nil || empty.Actions == nil {
		t.Error("an empty outline's lists are null")
	}
}

// A write-up's action due on a stated day keeps that day, as a Draft task
// does: with the asker's zone in ctx (WithReaderZone, the routes' ?tz=) the
// day is kept as its midnight there, east (UTC+14) or not; with no zone, at
// noon UTC; either way the write-up's due is that instant's day, the day
// stated. (The day alone can't show which zone ctx carried: a stated day is
// that day at any zone's midnight and at noon UTC.)
func TestAWriteUpDueDayIsTheStatedDayWhereTheAskerIs(t *testing.T) {
	due := "2026-12-04"
	for _, c := range []struct{ zone, kept string }{
		{"Asia/Kolkata", "2026-12-04T00:00:00+05:30"},
		{"Pacific/Kiritimati", "2026-12-04T00:00:00+14:00"},
		{"", "2026-12-04T12:00:00Z"},
	} {
		ctx := WithReaderZone(context.Background(), c.zone)
		if got := normalizeDueDate(ctx, due); got != c.kept {
			t.Errorf("zone %q: a task due %s is kept as %s, want %s", c.zone, due, got, c.kept)
		}
		w := cleanWriteUp(ctx, BoardWriteUp{Actions: []WriteUpAction{{Text: "Ship", Due: &due}}}, nil)
		if len(w.Actions) != 1 || w.Actions[0].Due == nil || *w.Actions[0].Due != due || *w.Actions[0].Due != c.kept[:10] {
			t.Errorf("zone %q: the write-up's action due %s came back %+v, want %s", c.zone, due, w.Actions, due)
		}
	}
}

// writeUpScene is a frame "Plans" holding t1 and a box b1 with bound text
// b1t, a loose t2, a deleted t3 and a deleted frame f2.
func writeUpScene() map[string]any {
	frame := scene.Frame("f1", "Plans", 0, 0, 400, 400, 1)
	t1 := scene.Text("t1", 10, 10, 300, "Ship the beta", scene.TextStyle{}, 1)
	t1["frameId"] = "f1"
	box := scene.Base("b1", "rectangle", 10, 100, 200, 80, 1)
	box["frameId"] = "f1"
	bound := scene.Text("b1t", 10, 100, 200, "Price it", scene.TextStyle{}, 1)
	bound["containerId"] = "b1"
	t2 := scene.Text("t2", 500, 10, 300, "Keep the free plan", scene.TextStyle{}, 1)
	t3 := scene.Text("t3", 500, 90, 300, "Gone", scene.TextStyle{}, 1)
	t3["isDeleted"] = true
	gone := scene.Frame("f2", "Old plans", 600, 0, 200, 200, 1)
	gone["isDeleted"] = true
	out := map[string]any{}
	for _, el := range []scene.Element{frame, t1, box, bound, t2, t3, gone} {
		out[el["id"].(string)] = map[string]any(el)
	}
	return out
}

func TestAWriteUpCutsTheBoardToItsScope(t *testing.T) {
	ids := func(in WriteUpScope) string {
		items, err := writeUpCut(writeUpScene(), in)
		if err != nil {
			t.Fatalf("%+v: %v", in, err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.ID)
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	if got := ids(WriteUpScope{Scope: WriteUpScopeBoard}); got != "b1,f1,t1,t2" {
		t.Errorf("the board: %s", got)
	}
	if got := ids(WriteUpScope{Scope: WriteUpScopeFrame, FrameID: "f1"}); got != "b1,f1,t1" {
		t.Errorf("the frame: %s", got)
	}
	if got := ids(WriteUpScope{Scope: WriteUpScopeSelection, ElementIDs: []string{"t2", "b1t"}}); got != "b1,t2" {
		t.Errorf("a selection with a bound text: %s", got)
	}
	if got := ids(WriteUpScope{Scope: WriteUpScopeSelection, ElementIDs: []string{"f1"}}); got != "b1,f1,t1" {
		t.Errorf("a selected frame: %s", got)
	}
	for _, in := range []WriteUpScope{
		{Scope: WriteUpScopeFrame, FrameID: "t1"},
		{Scope: WriteUpScopeFrame, FrameID: "elsewhere"},
		{Scope: WriteUpScopeFrame, FrameID: "f2"},
		{Scope: WriteUpScopeSelection, ElementIDs: []string{"t2", "elsewhere"}},
		{Scope: WriteUpScopeSelection, ElementIDs: []string{"t3"}},
		{Scope: WriteUpScopeSelection},
		{Scope: "everything"},
	} {
		_, err := writeUpCut(writeUpScene(), in)
		var r *helpers.Refusal
		if !errors.As(err, &r) || r.Status != 400 || r.Code != "bad_request" {
			t.Errorf("%+v: want a 400, got %v", in, err)
		}
	}
}

func TestAWriteUpRefusesInOneShape(t *testing.T) {
	var r *helpers.Refusal
	if !errors.As(writeUpRefusal("Launch"), &r) || r.Code != "forbidden" || r.Status != 0 ||
		r.Msg != "Only board editors who can add docs to Launch can write this up." {
		t.Errorf("project refusal: %+v", r)
	}
	if !errors.As(writeUpRefusal(""), &r) || r.Code != "forbidden" || r.Msg != "Only board editors can write this up." {
		t.Errorf("no-project refusal: %+v", r)
	}
	if !errors.As(writeUpUnavailable("off"), &r) || r.Status != 503 {
		t.Errorf("unavailable: %+v", r)
	}
}

// A refusal names a project only to someone in it or acting as an admin for
// it: with linking projects but none of theirs, "this board's project"; with
// none, no project at all.
func TestAWriteUpRefusalNamesOnlyAProjectYouAreIn(t *testing.T) {
	alpha := &dgraphStruct.DgraphProject{Uuid: "p-alpha", Name: "Alpha"}
	zeta := &dgraphStruct.DgraphProject{Uuid: "p-zeta", Name: "Zeta", IsProjectMember: 1}
	member := accessBusiness.Subject{UserUUID: "u-1"}
	admin := accessBusiness.Subject{UserUUID: "u-2", Admin: true}
	viaAgent := accessBusiness.Subject{UserUUID: "u-2", Admin: true, AgentUUID: "a-1"}
	for _, c := range []struct {
		name     string
		projects []*dgraphStruct.DgraphProject
		who      accessBusiness.Subject
		want     string
	}{
		{"a member of the second", []*dgraphStruct.DgraphProject{alpha, zeta}, member, "Zeta"},
		{"in none of them", []*dgraphStruct.DgraphProject{alpha}, member, "this board's project"},
		{"an acting admin", []*dgraphStruct.DgraphProject{alpha, zeta}, admin, "Alpha"},
		{"an admin through an agent", []*dgraphStruct.DgraphProject{alpha}, viaAgent, "this board's project"},
		{"no project", nil, member, ""},
	} {
		if got := writeUpNamed(c.projects, c.who); got != c.want {
			t.Errorf("%s: named %q, want %q", c.name, got, c.want)
		}
	}
}

// The doc goes to the first project by name the person is in (or acts as an
// admin for) that the space's own rule admits: when it refuses one, the next
// of theirs is tried; when it refuses them all, the refusal names the first.
func TestAWriteUpTriesTheNextProjectYouAreIn(t *testing.T) {
	alpha := &dgraphStruct.DgraphProject{Uuid: "p-alpha", Name: "Alpha", IsProjectMember: 1}
	beta := &dgraphStruct.DgraphProject{Uuid: "p-beta", Name: "Beta"}
	zeta := &dgraphStruct.DgraphProject{Uuid: "p-zeta", Name: "Zeta", IsProjectAdmin: 1}
	projects := []*dgraphStruct.DgraphProject{alpha, beta, zeta}
	member := accessBusiness.Subject{UserUUID: "u-1"}
	var asked []string
	enter := func(refuse map[string]error) func(string) (docBusiness.Space, error) {
		asked = nil
		return func(id string) (docBusiness.Space, error) {
			asked = append(asked, id)
			if err := refuse[id]; err != nil {
				return docBusiness.Space{}, err
			}
			return docBusiness.Space{Kind: "project", UUID: id}, nil
		}
	}
	for _, c := range []struct {
		name   string
		who    accessBusiness.Subject
		refuse map[string]error
		want   string
		asked  string
	}{
		{"the first of theirs admits", member, nil, "p-alpha", "p-alpha"},
		{"the first refuses", member, map[string]error{"p-alpha": accessBusiness.ErrNotInSpace}, "p-zeta", "p-alpha,p-zeta"},
		{"the first is gone", member, map[string]error{"p-alpha": docBusiness.ErrNoSuchSpace}, "p-zeta", "p-alpha,p-zeta"},
		{"an acting admin may try every one", accessBusiness.Subject{UserUUID: "u-2", Admin: true},
			map[string]error{"p-alpha": accessBusiness.ErrNotInSpace}, "p-beta", "p-alpha,p-beta"},
	} {
		sp, err := writeUpEnter(projects, c.who, enter(c.refuse))
		if err != nil || sp.UUID != c.want || strings.Join(asked, ",") != c.asked {
			t.Errorf("%s: went to %q (asked %v), want %q (asked %s): %v", c.name, sp.UUID, asked, c.want, c.asked, err)
		}
	}
	_, err := writeUpEnter(projects, member, enter(map[string]error{"p-alpha": accessBusiness.ErrNotInSpace, "p-zeta": accessBusiness.ErrNotInSpace}))
	var r *helpers.Refusal
	if !errors.As(err, &r) || r.Code != "forbidden" || r.Msg != "Only board editors who can add docs to Alpha can write this up." {
		t.Errorf("every one of theirs refuses: %v", err)
	}
	boom := errors.New("the graph is down")
	if _, err := writeUpEnter(projects, member, enter(map[string]error{"p-alpha": boom})); !errors.Is(err, boom) || len(asked) != 1 {
		t.Errorf("a read that failed went on to the next (asked %v): %v", asked, err)
	}
}

func TestAWriteUpsOwnerIsOnlyAPersonInTheProject(t *testing.T) {
	people := []*dgraphStruct.DgraphUser{
		{Uuid: "aaaaaaaa-0000-0000-0000-000000000001", UserName: "mia", UserFullName: "Mia Rao"},
		{Uuid: "aaaaaaaa-0000-0000-0000-000000000002", UserName: "ned", UserFullName: "Ned Ford"},
	}
	if o := writeUpOwner(people, &WriteUpOwner{Name: "@Mia"}); o == nil || o.UUID != people[0].Uuid || o.Name != "Mia Rao" {
		t.Errorf("by first name: %+v", o)
	}
	if o := writeUpOwner(people, &WriteUpOwner{UUID: people[1].Uuid, Name: "<b>someone else</b>"}); o == nil || o.Name != "Ned Ford" {
		t.Errorf("by uuid, named as the member: %+v", o)
	}
	for _, o := range []*WriteUpOwner{nil, {Name: "Zed"}, {UUID: "bbbbbbbb-0000-0000-0000-000000000009", Name: "Mia"}} {
		if got := writeUpOwner(people, o); got != nil {
			t.Errorf("%+v is an owner: %+v", o, got)
		}
	}
}

func TestAWriteUpsDocLinksBackToTheBoardAndEscapes(t *testing.T) {
	due := "2026-12-01"
	w := BoardWriteUp{Themes: []WriteUpTheme{{Title: "<script>x</script>", Points: []string{"a & b"}, ItemIDs: []string{"t 1"}}},
		Actions: []WriteUpAction{{Text: "Ship", Owner: &WriteUpOwner{Name: "Mia"}, Due: &due, ItemIDs: []string{"t1"}}}}
	board := &dgraphStruct.DgraphBoard{Uuid: "b-1", Title: "Launch"}
	got := writeUpHTML(w, board, WriteUpScope{Scope: WriteUpScopeFrame, FrameID: "f1"}, "Plans")
	for _, want := range []string{`<a href="/app/board/b-1">Launch</a>`, `<a href="/app/board/b-1?frame=f1">Plans</a>`,
		"<h2>Themes</h2>", "<h2>Decisions</h2><p>None on the board.</p>", "<h2>Actions</h2>", "&lt;script&gt;", "a &amp; b",
		`?element=t+1`, "Ship — Mia — due 2026-12-01", `?element=t1`} {
		if !strings.Contains(got, want) {
			t.Errorf("the body lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<script>") {
		t.Error("the body carries a script")
	}
}
