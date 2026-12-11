package business

import (
	"strconv"
	"time"
)

// CallRingID names a conversation call's ring for the notification router
// (business/Notify Event.ID): a channel's call as channel_call:<channel>:<session>,
// a DM's or a group's as chat_call:<grouping id>:<session>. One name a call,
// so the ring's recorded deliveries are who the call rang (business/Huddle
// reads them when it ends, to tell those who never came), and a rerun of the
// ring's sink rings nobody twice. A ring with no session (none today) is
// named by when it rang, as every ring was before.
func CallRingID(resourceKind, resourceUUID, session string) string {
	prefix := "chat_call"
	if resourceKind == "channel" {
		prefix = "channel_call"
	}
	if session == "" {
		session = strconv.FormatInt(time.Now().UnixMilli(), 10)
	}
	return prefix + ":" + resourceUUID + ":" + session
}
