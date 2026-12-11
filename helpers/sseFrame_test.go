package helpers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// sseFrameBody is the JSON of the one data frame rec holds.
func sseFrameBody(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	frame := rec.Body.String()
	if !strings.HasPrefix(frame, "data: ") || !strings.HasSuffix(frame, "\n\n") || strings.Count(frame, "\n") != 2 {
		t.Fatalf("not one SSE data frame: %q", frame)
	}
	if !rec.Flushed {
		t.Error("the frame was not flushed")
	}
	return strings.TrimSuffix(strings.TrimPrefix(frame, "data: "), "\n\n")
}

// Text a model really writes: a Windows path, a regex, a tab, quotes, a
// literal backslash-n in code, a control character, and text beyond ASCII.
// Each comes back from its frame exactly as it went in.
func TestWriteSSEFrameCarriesAnyText(t *testing.T) {
	for _, text := range []string{
		`C:\path\new`,
		"col1\tcol2",
		`she said "hi"`,
		`fmt.Println("a\nb")`,
		"line one\nline two\r\n",
		"bell\a and nul\x00",
		"naïve café — 日本語 😀",
		"\u2028\u2029",
		`\`,
	} {
		rec := httptest.NewRecorder()
		WriteSSEFrame(rec, map[string]string{"content": text})
		body := sseFrameBody(t, rec)
		var got struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Errorf("%q: the frame isn't JSON (%v): %s", text, err, body)
			continue
		}
		if got.Content != text {
			t.Errorf("round trip: got %q, want %q", got.Content, text)
		}
	}
}

// V-1511: a frame's lists go as the walk sends an answer's: an empty one as [],
// in a struct or an envelope, and the payload itself is never changed.
func TestWriteSSEFrameSendsAnEmptyListAsAList(t *testing.T) {
	type graph struct {
		Nodes []string `json:"nodes"`
		Edges []string `json:"edges"`
		Notes []string `json:"notes,omitempty"`
	}
	g := &graph{Nodes: []string{"n1"}}
	rec := httptest.NewRecorder()
	WriteSSEFrame(rec, map[string]interface{}{"result": g, "sources": []string(nil)})
	if got, want := sseFrameBody(t, rec), `{"result":{"nodes":["n1"],"edges":[]},"sources":[]}`; got != want {
		t.Errorf("frame %s, want %s", got, want)
	}
	if g.Edges != nil {
		t.Error("writing the frame changed the payload")
	}
}

// A payload json can't represent goes as an error frame the client can read,
// never as a broken or empty one.
func TestWriteSSEFrameSendsAnUnencodablePayloadAsAnError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteSSEFrame(rec, map[string]interface{}{"progress": make(chan int)})
	body := sseFrameBody(t, rec)
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil || got["error"] == "" {
		t.Errorf("frame %s, want an error frame (%v)", body, err)
	}
}
