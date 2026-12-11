package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
)

// A saved search keeps its text and the tree built from it as its saver, so
// it means what they meant; read back for someone else, a place that person
// may not open is "(hidden)", never its name. Text that doesn't run isn't
// kept.
func TestASavedSearchKeepsWhatItsSaverMeant(t *testing.T) {
	fakeWorld(t)
	state, err := SavedState(context.Background(), sam.Subject, json.RawMessage(`{"q":"in:#launch status:open launch"}`))
	if err != nil {
		t.Fatal(err)
	}
	var kept struct {
		Q string `json:"q"`
	}
	if err := json.Unmarshal(state, &kept); err != nil || kept.Q != "in:#launch status:open launch" {
		t.Errorf("kept %s", state)
	}
	spec, ok := SavedSpec(state)
	if !ok || spec.Filter == nil || !strings.Contains(string(state), launchID) {
		t.Fatalf("the tree: %s", state)
	}
	if got := Format(context.Background(), sam, spec); !strings.Contains(got, "#launch") {
		t.Errorf("as its saver reads it: %q", got)
	}
	ana := Asker{Subject: accessBusiness.Subject{UserUID: "0x2", UserUUID: anaID}, Email: "ana@example.com"}
	if got := Format(context.Background(), ana, spec); strings.Contains(got, "#launch") || !strings.Contains(got, "(hidden)") {
		t.Errorf("as Ana reads it: %q, want the channel hidden", got)
	}
	for _, sent := range []string{`{"q":"   "}`, `{"q":"(a OR (b OR (c OR (d OR e))))"}`, `[1]`, `{`} {
		if _, err := SavedState(context.Background(), sam.Subject, json.RawMessage(sent)); !errors.Is(err, ErrNoSearch) {
			t.Errorf("kept %s: %v", sent, err)
		}
	}
	if _, ok := SavedSpec(json.RawMessage(`{"q":"launch"}`)); ok {
		t.Errorf("a state with no tree gave one")
	}
}
