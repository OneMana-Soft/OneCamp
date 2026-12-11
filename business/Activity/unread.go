package business

// What the Inbox badge counts and the dots the Inbox draws: one rule
// (unreadInInbox) over one set of items, the Inbox's default view (the feed
// with its notices, after keepReadable, and the person's urgent OneCamp AI
// nudges at the top of it), so the badge never counts an item the Inbox
// doesn't mark, and the Inbox marks every item the badge counted.

import (
	"context"
	"strings"
	"time"

	lastSeenActivityBusiness "github.com/akashc777/OneCamp/business/LastSeenActivity"
	readStateDomain "github.com/akashc777/OneCamp/domain/ReadState"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
	"github.com/google/uuid"
)

// looks is what the person has looked at: their Inbox as a whole (the last
// look, which only POST /activity/seen moves), each conversation they have
// read (its ReadState marker, the last_seen_channel and last_seen_chat rows
// that reading it moves: business/ReadState), and each thread they have read
// (thread_participants.last_read_at, the marker the Threads badge counts by),
// by its root's lower-case uuid.
type looks struct {
	inbox    time.Time
	channels map[string]time.Time
	chats    map[string]time.Time
	threads  map[string]time.Time
	// snoozed are the items snoozed from the Inbox, by key, with the time each
	// comes back (dropSnoozed).
	snoozed map[string]time.Time
	// returned are the items whose snooze came back at its time since the
	// last look, by key, with the time each came back (since).
	returned map[string]time.Time
}

// engaged reports whether they have read item where it is since at (when it
// came, or came back from a snooze: since): a notice by its own read mark
// (they opened what it is about since: NoticeItem.Read; a snooze that comes
// back clears the mark, business/SavedItem comeBack, so a read before it
// doesn't count), a reply, or a mention in one, by its thread's marker, and
// an item in a channel, a DM or a group by the conversation's marker, at or
// after the item. One rule for every place a thing is read in: reading a
// thread clears its replies from the Inbox as it does from Threads. An item
// in none of these (a reaction, a mention on a task) has nowhere to be read.
func (l looks) engaged(item *dgraphModels.UnifiedActivityItem, at time.Time) bool {
	if item.Notice != nil && item.Notice.Read {
		return true
	}
	if at.IsZero() {
		return false
	}
	if seen, ok := l.threads[threadOf(item)]; ok && !seen.Before(at) {
		return true
	}
	kind, id := activityScope(item)
	if id == "" {
		return false
	}
	var seen time.Time
	var ok bool
	switch kind {
	case "channel":
		seen, ok = l.channels[id]
	case "chat":
		seen, ok = l.chats[id]
	}
	return ok && !seen.Before(at)
}

// unreadInInbox is the one rule the badge counts by and the Inbox draws its
// dots by: the item is newer than the person's last look at their Inbox, and
// they haven't read it where it is since (its conversation's marker at or
// after it: looks.engaged). Which items it is asked of is the
// Inbox's default view, the feed with its notices after keepReadable, so it
// never counts what they can't open. Pure.
func unreadInInbox(item *dgraphModels.UnifiedActivityItem, l looks) bool {
	at, err := time.Parse(activityTimeLayout, item.Time)
	if err != nil {
		return false
	}
	at = l.since(item, at)
	return at.After(l.inbox) && !l.engaged(item, at)
}

// since is when item came to the Inbox: at, its own time, or, when a snooze
// of it came back after that (linear-45 N2), the time it came back. A notice
// that came back is new again: unread from then, as an arrival, on every
// device, until the next look or a read of it after it came back. Pure.
func (l looks) since(item *dgraphModels.UnifiedActivityItem, at time.Time) time.Time {
	if len(l.returned) == 0 {
		return at
	}
	if back, ok := l.returned[itemKey(item)]; ok && back.After(at) {
		return back
	}
	return at
}

// markUnread sets each item's Unread by unreadInInbox and answers how many
// are.
func markUnread(items []dgraphModels.UnifiedActivityItem, l looks) int {
	n := 0
	for i := range items {
		items[i].Unread = unreadInInbox(&items[i], l)
		if items[i].Unread {
			n++
		}
	}
	return n
}

// threadOf is the root (its lower-case uuid) of the thread item lives in
// (activityThread): a reply's, a mention's in a reply, or a mention's in the
// root message itself, which its thread shows. "" for an item in no thread.
// Pure.
func threadOf(item *dgraphModels.UnifiedActivityItem) string {
	_, id := activityThread(item)
	return strings.ToLower(id)
}

// Seams for the badge's tests: the stored count since a last look, the read
// marks (readStateDomain.Marks: the last look, every conversation's and the
// threads' since the last look, in one statement), and the feed's page.
var (
	storedUnread = lastSeenActivityBusiness.GetTotalUnreadActivityCount
	marksOf      = readStateDomain.Marks
	pageOf       = feedPage
)

// readLooks reads what the person has looked at: their read marks, once. Marks
// that can't be read are the error, and nothing is marked unread.
func readLooks(ctx context.Context, user uuid.UUID) (looks, error) {
	s, err := marksOf(ctx, user)
	if err != nil {
		return looks{}, err
	}
	return looksFrom(s), nil
}

// looksFrom is what the person has looked at, by the marks s: their Inbox's
// last look, each conversation's mark and each thread's.
func looksFrom(s readStateDomain.State) looks {
	l := looks{inbox: s.Activity, snoozed: s.Snoozed, returned: s.Returned}
	if len(s.Channels) > 0 {
		l.channels = make(map[string]time.Time, len(s.Channels))
		for id, m := range s.Channels {
			l.channels[id] = m.At
		}
	}
	if len(s.Chats) > 0 {
		l.chats = make(map[string]time.Time, len(s.Chats))
		for id, m := range s.Chats {
			l.chats[id] = m.At
		}
	}
	l.threads = s.Threads
	return l
}

// NoticeTimes reads NoticeSource's notices, unread only and bare: each item's
// kind and time, with none of the titles, people or access reads the Inbox
// draws them with, which the badge has no use for. A read notice never
// counts, so the badge's page reads none. business/Follow sets it from its
// init; until then there are none.
var NoticeTimes func(ctx context.Context, userUUID string, before time.Time, limit int) ([]dgraphModels.UnifiedActivityItem, error)

// UrgentNudges reads the person's own open urgent OneCamp AI nudges, bare:
// each an item of type NUDGE at the time it was last raised (made, or raised
// again), which is all the badge needs of it. business/AI sets it from its
// init, and answers none while OneCamp AI is off, as the Inbox lists none
// then; the edition without AI links no AI package, so it stays nil there and
// the badge counts no nudges.
var UrgentNudges func(ctx context.Context, user uuid.UUID, limit int) ([]dgraphModels.UnifiedActivityItem, error)

// MarkUnread sets Unread on items the Inbox lists beside the feed (the
// person's OneCamp AI nudges) by the one rule, unreadInInbox, so it draws
// their dots on exactly what the badge counts. A last look that can't be read
// is the error, and marks nothing, as with the feed.
func MarkUnread(ctx context.Context, user uuid.UUID, items []dgraphModels.UnifiedActivityItem) error {
	l, err := readLooks(ctx, user)
	if err != nil {
		return err
	}
	markUnread(items, l)
	return nil
}
