package helpers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
)

// sseUnencodable is the frame a payload json can't represent goes as: one the
// client can parse beats one it drops.
const sseUnencodable = `{"error":"the reply could not be encoded"}`

// WriteSSEFrame writes payload to a stream as one Server-Sent Events data
// frame, "data: <json>\n\n", and flushes it. Every frame a stream sends goes
// through here, as every answer goes through WriteJSON:
//   - an empty list goes as [], never null (EmptyListsInResponse). V-1511: a
//     one-node AI diagram's "result" frame sent "edges":null, and the board
//     drew nothing;
//   - the JSON is json.Marshal's, never built by hand. The doc and Ask AI
//     streams once escaped only newlines and double quotes, so a backslash, a
//     tab or a control character made the frame invalid JSON and the web
//     skipped it without a word.
//
// A write error means the client went away, which the stream sees through its
// context. A caller that writes from more than one goroutine holds its own lock.
func WriteSSEFrame(w http.ResponseWriter, payload interface{}) {
	b, err := json.Marshal(EmptyListsInResponse(payload))
	if err != nil {
		LogErrorWithContext(context.Background(), "helpers/WriteSSEFrame could not encode a frame err: %+v", err)
		b = []byte(sseUnencodable)
	}
	_, _ = io.WriteString(w, "data: "+string(b)+"\n\n")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
