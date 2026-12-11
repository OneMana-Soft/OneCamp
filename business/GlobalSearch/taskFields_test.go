package business

import (
	"context"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
)

// A task field holds only for tasks: every other kind is ruled out, and
// negated, kept; on tasks it filters the index's own field without scoring.
func TestTaskFieldsFilterTasksAlone(t *testing.T) {
	allReady(t)
	for name, tc := range map[string]struct {
		filter *querySpec.Filter
		tasks  string
	}{
		"status:done":      {cond(fieldStatus, querySpec.OperatorIs, querySpec.Value{Text: "done"}), `{"terms":{"task_status":["done"]}}`},
		"priority>medium":  {cond(fieldPriority, querySpec.OperatorGt, querySpec.Value{Text: "medium"}), `{"terms":{"task_priority":["high","urgent"]}}`},
		"priority<=low":    {cond(fieldPriority, querySpec.OperatorLte, querySpec.Value{Text: "low"}), `{"terms":{"task_priority":["low"]}}`},
		"priority<low":     {cond(fieldPriority, querySpec.OperatorLt, querySpec.Value{Text: "low"}), `{"terms":{"task_priority":[]}}`},
		"project:Q4":       {cond(fieldProject, querySpec.OperatorIs, querySpec.Value{ID: "P9", Type: "project"}), `{"terms":{"task_project_id":["P9"]}}`},
		"assignee:me":      {cond(fieldAssignee, querySpec.OperatorIn, querySpec.Value{Text: querySpec.Me}), `{"terms":{"task_assignee_user_id":["U"]}}`},
		"is:open":          {cond("is", querySpec.OperatorIs, querySpec.Value{Text: flagOpen}), `"must_not":[{"terms":{"task_status":["done","canceled"]}}]`},
		"is:done":          {cond("is", querySpec.OperatorIs, querySpec.Value{Text: flagDone}), `{"terms":{"task_status":["done"]}}`},
		"is:unassigned":    {cond("is", querySpec.OperatorIs, querySpec.Value{Text: flagUnassigned}), `"must_not":[{"exists":{"field":"task_assignee_user_id"}}]`},
		"is:open,done any": {cond("is", querySpec.OperatorIs, querySpec.Value{Text: flagOpen}, querySpec.Value{Text: flagDone}), `"minimum_should_match":1`},
	} {
		got := compiled(t, tc.filter)
		if !strings.Contains(got["tasks"], tc.tasks) || !strings.Contains(got["tasks"], `"boost":0`) {
			t.Errorf("%s on tasks: %s, want a filter holding %s that doesn't score", name, got["tasks"], tc.tasks)
		}
		for _, index := range []string{"posts", "chats", "docs", "events", "projects", "users"} {
			if got[index] != "never" {
				t.Errorf("%s on %s: %s, want never (only tasks have it)", name, index, got[index])
			}
		}
		negated := compiled(t, &querySpec.Filter{Op: querySpec.OpNot, Filters: []querySpec.Filter{*tc.filter}})
		if negated["posts"] != "always" || negated["tasks"] == "always" || negated["tasks"] == "never" {
			t.Errorf("-%s: posts %s, tasks %s; want posts kept and tasks filtered", name, negated["posts"], negated["tasks"])
		}
	}
	// is_not (-is:open as Build writes it) keeps every other kind too.
	if got := compiled(t, cond("is", querySpec.OperatorIsNot, querySpec.Value{Text: flagOpen})); got["posts"] != "always" || !strings.Contains(got["tasks"], `"must_not"`) {
		t.Errorf("is_not open: posts %s, tasks %s", got["posts"], got["tasks"])
	}
}

// An is: value no kind holds yet, and an ordered compare on a field that
// isn't ordered or a value off the list, are left out and said, never
// guessed.
func TestWhatTaskFieldsCantFilterIsSaid(t *testing.T) {
	allReady(t)
	for name, f := range map[string]*querySpec.Filter{
		"is:thread":     cond("is", querySpec.OperatorIs, querySpec.Value{Text: "thread"}),
		"status>todo":   cond(fieldStatus, querySpec.OperatorGt, querySpec.Value{Text: "todo"}),
		"priority>none": cond(fieldPriority, querySpec.OperatorGt, querySpec.Value{Text: "none"}),
	} {
		spec := querySpec.Spec{Scope: querySpec.Scope{Kind: querySpec.ScopeSearch}, Filter: f}
		c := newCompiler(context.Background(), sample, spec, time.Now(), time.UTC)
		for _, s := range sources {
			p := c.compile(s, f)
			// A task field still rules out every other kind; on tasks (and
			// for a has: or is: value, everywhere) it's left out.
			want := s.kind == KindTask || f.Field == "is"
			if p.always != want || !want && !p.never {
				t.Errorf("%s on %s: always %v, never %v", name, s.index, p.always, p.never)
			}
		}
		if notes := c.unfilteredNotes(); len(notes) != 1 || notes[0].Code != "unfiltered" {
			t.Errorf("%s: notes %+v, want one unfiltered note", name, notes)
		}
	}
}

// The words people type for task fields build the conditions the index
// compiles: projects' fields are in the one registry, and its synonyms read.
func TestTaskFieldsAreInTheOneGrammar(t *testing.T) {
	who := searchQuery.Asker{Subject: accessBusiness.Subject{UserUUID: "U"}}
	scope := querySpec.Scope{Kind: querySpec.ScopeSearch}
	for text, want := range map[string]string{
		"status:closed":            "status is done",
		`status:"in progress"`:     "status is inProgress",
		"priority >= high":         "priority gte high",
		"assignee:me":              "assignee in " + querySpec.Me,
		"is:open":                  "is is open",
		"-is:unassigned":           "is is_not unassigned",
		"status = todo OR is:done": "or",
		"(status:todo OR status:done) priority:urgent": "and",
	} {
		spec, issues := searchQuery.Build(context.Background(), who, text, scope, searchQuery.ModeSearch)
		for _, is := range issues {
			if is.Level != searchQuery.LevelNote {
				t.Errorf("%q: issue %+v", text, is)
			}
		}
		if spec.Filter == nil {
			t.Fatalf("%q: no filter", text)
		}
		got := spec.Filter.Op
		if got == "" {
			got = spec.Filter.Field + " " + spec.Filter.Operator
			for _, v := range spec.Filter.Values {
				got += " " + v.Text
			}
		}
		if got != want {
			t.Errorf("%q built %q, want %q", text, got, want)
		}
	}
}
