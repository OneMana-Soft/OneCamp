package business

import (
	"testing"

	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
)

// V-1401: the Inbox's read state moving is told on read.moved, kind inbox, to
// the person's own activity topic alone, once; with InboxSeen's when and count
// when it has them; and no one to tell tells nobody.
func TestTheInboxMovingIsToldToItsPersonAlone(t *testing.T) {
	type told struct {
		user string
		typ  int8
		ev   MovedEvent
	}
	var got []told
	prev := publishToUser
	t.Cleanup(func() { publishToUser = prev })
	publishToUser = func(user string, typ int8, data interface{}) {
		ev, ok := data.(MovedEvent)
		if !ok {
			t.Errorf("published a %T, want a MovedEvent", data)
		}
		got = append(got, told{user, typ, ev})
	}

	TellInboxMoved("u-ann", "", 0)
	if len(got) != 1 || got[0] != (told{"u-ann", mqttStruct.MESSAGE_READ_MOVED, MovedEvent{Kind: KindInbox}}) {
		t.Errorf("a read elsewhere told %+v; want one read.moved inbox, on u-ann's topic alone", got)
	}

	got = nil
	TellInboxMoved("u-ann", "2026-11-21T06:00:00Z", 3)
	if len(got) != 1 || got[0] != (told{"u-ann", mqttStruct.MESSAGE_READ_MOVED, MovedEvent{Kind: KindInbox, Unread: 3, Seen: "2026-11-21T06:00:00Z"}}) {
		t.Errorf("opening the Inbox told %+v; want its when and count, on u-ann's topic alone", got)
	}

	got = nil
	TellInboxMoved("", "", 0)
	if len(got) != 0 {
		t.Errorf("no one to tell told %+v", got)
	}
}
