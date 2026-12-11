package business

import (
	"testing"
	"time"

	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
)

// linear-45 N2: a notice whose snooze came back is new again. The Inbox
// measures it from when it came back, not from when it first came: unread
// until the next look at the Inbox, or a read of it where it is after it came
// back, as any arrival; a read before the snooze doesn't count (a notice's
// read mark is cleared when it comes back: business/SavedItem comeBack).
func TestASnoozeThatCameBackIsUnreadUntilLookedAtOrRead(t *testing.T) {
	back := lookAt.Add(time.Hour)
	read := func(item dgraphModels.UnifiedActivityItem) dgraphModels.UnifiedActivityItem {
		item.Notice.Read = true
		return item
	}
	for _, c := range []struct {
		name     string
		item     dgraphModels.UnifiedActivityItem
		returned bool
		look     time.Time
		channel  time.Time
		unread   bool
	}{
		{"a mention read in its channel, then snoozed, came back", inChannel("launch", -time.Hour), true, lookAt, lookAt.Add(5 * time.Minute), true},
		{"the same, its channel read after it came back", inChannel("launch", -time.Hour), true, lookAt, back.Add(time.Minute), false},
		{"the same, the Inbox looked at after it came back", inChannel("launch", -time.Hour), true, back.Add(time.Minute), lookAt.Add(5 * time.Minute), false},
		{"the same, never snoozed", inChannel("launch", -time.Hour), false, lookAt, lookAt.Add(5 * time.Minute), false},
		{"a notice whose snooze came back, its read mark cleared", noticeAt("n1", -time.Hour), true, lookAt, time.Time{}, true},
		{"a notice read after it came back", read(noticeAt("n1", -time.Hour)), true, lookAt, time.Time{}, false},
		{"a notice read, never snoozed", read(noticeAt("n1", -time.Hour)), false, lookAt, time.Time{}, false},
	} {
		l := looks{inbox: c.look}
		if !c.channel.IsZero() {
			l.channels = map[string]time.Time{"launch": c.channel}
		}
		if c.returned {
			l.returned = map[string]time.Time{itemKey(&c.item): back}
		}
		if got := unreadInInbox(&c.item, l); got != c.unread {
			t.Errorf("%s: unread %v; want %v", c.name, got, c.unread)
		}
	}
}
