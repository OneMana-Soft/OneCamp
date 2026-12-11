package business

// read.moved on a person's own activity topic: their read marker moved in one
// conversation (business/ReadState), or their Inbox's read state moved, from
// opening the Inbox (ReadState InboxSeen), a doc or a board (ResourceView
// Opened) or a thread (Thread MarkRead). Every tab and device they have open
// then reads its badge again (web lib/conversation/readMoved). Here, below
// all four, so each tells it the one way.

import (
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
)

// MovedEvent is read.moved's body.
type MovedEvent struct {
	Kind        string `json:"kind"`
	ID          string `json:"id,omitempty"`
	Unread      int    `json:"unread"`
	FirstUnread string `json:"first_unread,omitempty"`
	// Seen is when they opened their Inbox (kind "inbox"): its badge counts
	// from then, and every tab and device reads it again.
	Seen string `json:"seen,omitempty"`
}

// KindInbox is read.moved's kind for the Inbox as a whole.
const KindInbox = "inbox"

// publishToUser is the publisher: a seam for the tests.
var publishToUser = mqttBusiness.PublishMessageToUser

// TellInboxMoved tells person's own tabs and devices, and nobody else's, that
// their Inbox's read state moved (read.moved, kind inbox), so each reads its
// badge again. seen and unread are when they opened the Inbox and its count
// after, from InboxSeen; elsewhere "" and 0, and the badge counts for itself.
// No one to tell tells nobody.
func TellInboxMoved(person, seen string, unread int) {
	if person == "" {
		return
	}
	publishToUser(person, mqttStruct.MESSAGE_READ_MOVED, MovedEvent{Kind: KindInbox, Unread: unread, Seen: seen})
}
