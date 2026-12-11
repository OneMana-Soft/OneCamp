package business

import (
	"time"

	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
)

// dropSnoozed is items less those the person snoozed from their Inbox
// (linear-45 #1: a notice's own Later entry, business/SavedItem's inbox type)
// whose time is still ahead of now: snoozed, by the item's key (itemKey), with
// the time each comes back. The feed and the badge both leave them out, so the
// badge never counts what the Inbox doesn't show; at its time an item is back
// in its place. Pure; keeps items' order, and filters in place.
func dropSnoozed(items []dgraphModels.UnifiedActivityItem, snoozed map[string]time.Time, now time.Time) []dgraphModels.UnifiedActivityItem {
	if len(snoozed) == 0 {
		return items
	}
	kept := items[:0]
	for i := range items {
		if until, ok := snoozed[itemKey(&items[i])]; ok && until.After(now) {
			continue
		}
		kept = append(kept, items[i])
	}
	return kept
}
