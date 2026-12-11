package business

import (
	"context"
	"encoding/json"
	"testing"
)

// Chat B28: joins and leaves in a public channel of more than 20 people show
// as lines only when an admin turns it on (business/Conversation reads it).
// The admin's switch is the policy itself: listed for admins, off until set,
// and set and read back like every other switch. Unlisted, the web's switch
// would have nothing to save to.
func TestJoinLinesInLargeChannelsAreAnAdminSwitch(t *testing.T) {
	s := &store{values: map[string]string{}}
	r := withStore(t, s)
	ctx := context.Background()
	var listed *Info
	for _, in := range r.ListAll(ctx) {
		if in.Key == ChatLinesJoinsInLarge.Key {
			in := in
			listed = &in
		}
	}
	if listed == nil || listed.Kind != KindBool || listed.Value != false || listed.IsSet || listed.Label == "" {
		t.Fatalf("not listed for admins as an unset switch that is off: %+v", listed)
	}
	in, err := r.Set(ctx, ChatLinesJoinsInLarge.Key, json.RawMessage(`true`), admin)
	if err != nil || in.Value != true || !in.IsSet {
		t.Fatalf("set: %+v %v", in, err)
	}
	if !r.Bool(ctx, ChatLinesJoinsInLarge) {
		t.Error("the change wasn't read back")
	}
	if len(s.records) != 1 || s.records[0] != "human|policy.changed|settings|Changed “Join and leave lines in large channels” from off to on" {
		t.Errorf("recorded %v", s.records)
	}
}
