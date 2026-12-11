package helpers

import "net/http"

// ReadAheadHeader is the header the web app sends on a read it makes ahead of
// an open (hovering a conversation, or at idle the likeliest next ones), so
// the open finds its answer waiting. The open itself marks the conversation
// seen (POST /ch/markSeen, /dm/seen, /groupChat/seen), so a read made ahead
// must never: it would move an unread count, or show a sender "Seen", for a
// message nobody opened.
const ReadAheadHeader = "X-Read-Ahead"

// IsReadAhead says r was made ahead of an open (ReadAheadHeader is "1"): the
// GET answers exactly as it would, its access checks unchanged, and only
// leaves out a last-seen or read-receipt write. It grants nothing: it only
// skips a write the person's own client could always skip by not asking.
func IsReadAhead(r *http.Request) bool {
	return r.Header.Get(ReadAheadHeader) == "1"
}
