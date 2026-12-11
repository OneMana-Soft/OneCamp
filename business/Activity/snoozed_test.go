package business

import (
	"testing"
	"time"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
)

func TestDropSnoozedLeavesOutOnlyWhatIsStillAhead(t *testing.T) {
	now := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	notice := func(id string) dgraphModels.UnifiedActivityItem {
		return dgraphModels.UnifiedActivityItem{ActivityType: "NOTICE", Notice: &dgraphModels.NoticeItem{ID: id}}
	}
	mention := dgraphModels.UnifiedActivityItem{ActivityType: "MENTION", Mention: &dgraphStruct.DgraphMentions{Uid: "0x7"}}
	items := []dgraphModels.UnifiedActivityItem{notice("ahead"), notice("back"), mention, notice("never")}
	got := dropSnoozed(items, map[string]time.Time{
		"NOTICE|id|ahead": now.Add(time.Hour),
		"NOTICE|id|back":  now.Add(-time.Minute),
		"MENTION|id|0x7":  now.Add(24 * time.Hour),
	}, now)
	var keys []string
	for i := range got {
		keys = append(keys, itemKey(&got[i]))
	}
	want := []string{"NOTICE|id|back", "NOTICE|id|never"}
	if len(keys) != len(want) || keys[0] != want[0] || keys[1] != want[1] {
		t.Fatalf("dropSnoozed kept %v; want %v (what is still ahead leaves, what is back stays, in order)", keys, want)
	}
	if same := dropSnoozed(items[:1], nil, now); len(same) != 1 {
		t.Fatalf("with nothing snoozed it kept %d of 1", len(same))
	}
}
