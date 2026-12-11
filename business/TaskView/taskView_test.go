package business

import (
	"encoding/json"
	"strings"
	"testing"
)

// The checks a view passes before it is kept (moved from the controller's
// checkTaskView when the rules came here): a list's scope, a tidy name, a
// bounded object for its state.
func TestAViewIsCheckedBeforeItIsKept(t *testing.T) {
	state := json.RawMessage(`{"filters":[],"sort":[]}`)
	if name, err := tidyName("  My   overdue "); err != nil || name != "My overdue" {
		t.Fatalf("tidy: %q %v", name, err)
	}
	if err := CheckScope("project:9f1c2a3e-1111-4222-8333-944455556666"); err != nil {
		t.Fatalf("project scope: %v", err)
	}
	if err := CheckScope("mine"); err != nil || checkState(state) != nil {
		t.Fatalf("mine: %v", err)
	}
	for _, scope := range []string{"everyone", "project:nope", ""} {
		if CheckScope(scope) == nil {
			t.Errorf("accepted the scope %q", scope)
		}
	}
	for _, name := range []string{"   ", strings.Repeat("é", 61)} {
		if _, err := tidyName(name); err == nil {
			t.Errorf("accepted the name %q", name)
		}
	}
	for _, s := range []string{`[1,2]`, `{`, `{"a":"` + strings.Repeat("a", 9000) + `"}`} {
		if checkState(json.RawMessage(s)) == nil {
			t.Errorf("accepted the state %.20q", s)
		}
	}
}
