package business

import (
	"maps"
	"net/http"

	"github.com/akashc777/OneCamp/helpers"
)

// The API's one refusal, on every /v1 route: a caller is told only what they
// may know. One who can't see a thing is told nothing is there, in the same
// words as for an id that names nothing, so no answer tells which things
// exist (404). One who can see it but may not do what they asked is told so
// (403), with the route's reason as the hint: they can see the thing, so its
// rule tells them nothing new. A route works out which from the reach answer
// (can this caller see it?), never from which error came back first.

// Sight is what a refused caller may know of the thing they asked about.
type Sight int

const (
	// Unseen: the thing isn't there, or the caller can't see it.
	Unseen Sight = iota + 1
	// Seen: the caller can see the thing, but may not do this to it.
	Seen
)

// The words of each refusal, the same on every route.
const (
	unseenCode  = "not_found"
	unseenWords = "there is nothing here, or you can't see it"
	seenCode    = "forbidden"
	seenWords   = "you can see this, but you may not do that"
)

// SightOf is Seen when sees, else Unseen: a route's reach answer as a Sight.
func SightOf(sees bool) Sight {
	if sees {
		return Seen
	}
	return Unseen
}

// Refuse is the refusal for a caller with that sight: 404 for Unseen, with
// no hint (a hint could name the thing), 403 for Seen, with why as its hint.
func Refuse(s Sight, why string) *Error {
	if s == Seen {
		return &Error{Status: http.StatusForbidden, Code: seenCode, Message: seenWords, Hint: why}
	}
	return &Error{Status: http.StatusNotFound, Code: unseenCode, Message: unseenWords}
}

// WriteRefusal answers a refusal (Refuse's) from a route that writes its own
// answer (a Legacy one): the one error body, its words also as "msg", where a
// legacy answer's words always went, and the route's other legacy keys
// (extra: a table's "read_only"), so a legacy reader keeps every key it read.
func WriteRefusal(w http.ResponseWriter, e *Error, extra map[string]any) {
	body := maps.Clone(extra)
	if body == nil {
		body = map[string]any{}
	}
	body["msg"] = e.Message
	body["error"] = errorBody{Code: e.Code, Message: e.Message, Hint: e.Hint}
	helpers.WriteJSON(w, e.Status, body)
}
