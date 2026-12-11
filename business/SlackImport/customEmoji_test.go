package business

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// A Slack emoji name slack_emoji_map doesn't know is the workspace's own
// emoji by that name or alias when one is here (chat B25b), so its reactions
// come across; one that's neither stays "" (CUSTOM_EMOJI_UNSUPPORTED). Each
// name is read once a pass.
func TestASlackCustomEmojiComesAcrossAsTheWorkspacesOwn(t *testing.T) {
	wasMap, wasCustom := lookupSlackEmoji, customEmoji
	t.Cleanup(func() { lookupSlackEmoji, customEmoji = wasMap, wasCustom })
	reads := map[string]int{}
	lookupSlackEmoji = func(_ context.Context, name string) (string, error) {
		reads["map:"+name]++
		if name == "thumbsup" {
			return "+1", nil
		}
		return "", nil
	}
	customEmoji = func(_ context.Context, name string) (string, error) {
		reads["custom:"+name]++
		if name == "partyparrot" || name == "birb" {
			return "partyparrot", nil
		}
		return "", nil
	}
	s := newReactionState(uuid.New())
	ctx := context.Background()
	for name, want := range map[string]string{"thumbsup": "+1", "birb": "partyparrot", "partyparrot": "partyparrot", "nobody_here": ""} {
		for i := 0; i < 2; i++ {
			if got, err := s.emoji(ctx, name); err != nil || got != want {
				t.Fatalf("%s: %q %v, want %q", name, got, err, want)
			}
		}
	}
	if reads["custom:thumbsup"] != 0 || reads["map:birb"] != 1 || reads["custom:birb"] != 1 || reads["custom:nobody_here"] != 1 {
		t.Fatalf("reads %v", reads)
	}
}
