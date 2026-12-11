package business

import (
	"context"
	"encoding/json"
	"testing"
)

// Chat P4: link previews in messages are on by default on every install
// (owner question O16), and an admin's switch turns them off: listed for
// admins as an unset switch that is on, set and read back like every other.
func TestLinkPreviewsAreOnUntilAnAdminSwitchesThemOff(t *testing.T) {
	s := &store{values: map[string]string{}}
	r := withStore(t, s)
	ctx := context.Background()
	if !r.Bool(ctx, ChatLinkPreviews) {
		t.Fatal("link previews must be on by default")
	}
	var listed *Info
	for _, in := range r.ListAll(ctx) {
		if in.Key == ChatLinkPreviews.Key {
			in := in
			listed = &in
		}
	}
	if listed == nil || listed.Kind != KindBool || listed.Value != true || listed.IsSet || listed.Label == "" {
		t.Fatalf("not listed for admins as an unset switch that is on: %+v", listed)
	}
	if _, err := r.Set(ctx, ChatLinkPreviews.Key, json.RawMessage(`false`), admin); err != nil {
		t.Fatal(err)
	}
	if r.Bool(ctx, ChatLinkPreviews) {
		t.Error("switched off, but still read as on")
	}
}
