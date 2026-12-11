package business

import (
	"reflect"
	"testing"
)

// The six field rules (asana-14) are choice policies a workspace sets and a
// project sets for itself, each defaulting to "editors": whoever may change
// the task, today's behaviour. Planning and content offer no "members" (no
// commenter has them today, so it would say nothing).
func TestFieldPoliciesAreListedScopedAndDefaultToEditors(t *testing.T) {
	want := map[string][]string{
		"projects.fields.status.who":   {"editors", "members", "admins"},
		"projects.fields.dates.who":    {"editors", "members", "admins"},
		"projects.fields.assignee.who": {"editors", "members", "admins"},
		"projects.fields.values.who":   {"editors", "members", "admins"},
		"projects.fields.planning.who": {"editors", "admins"},
		"projects.fields.content.who":  {"editors", "admins"},
	}
	found := map[string]bool{}
	for _, sp := range specs {
		choices, ok := want[sp.key]
		if !ok {
			continue
		}
		found[sp.key] = true
		if sp.kind != KindChoice || sp.def != "editors" || !reflect.DeepEqual(sp.choices, choices) {
			t.Errorf("%s: kind %s def %v choices %v", sp.key, sp.kind, sp.def, sp.choices)
		}
		if !reflect.DeepEqual(sp.scopes, []string{ScopeProject}) || sp.label == "" || sp.help == "" {
			t.Errorf("%s: scopes %v, label %q", sp.key, sp.scopes, sp.label)
		}
	}
	if len(found) != len(want) {
		t.Errorf("listed %d of the %d field policies: %v", len(found), len(want), found)
	}
}
