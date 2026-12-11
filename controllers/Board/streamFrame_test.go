package boardController

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	aiBusiness "github.com/akashc777/OneCamp/business/AI"
	"github.com/akashc777/OneCamp/helpers"
)

// V-1511: a diagram with one node, or a mind map with only its central topic,
// has no edges, and layoutBoardGraph leaves them nil. The stream's "result"
// frame still sends them as [], a list the web reads (renderGraph's
// graph.edges.forEach threw on null and drew nothing).
func TestAOneNodeDiagramsFrameSendsItsEdgesAsAList(t *testing.T) {
	result := &aiBusiness.BoardGenerateResult{
		Title: "Launch",
		Type:  "mindmap",
		Nodes: []aiBusiness.BoardLaidNode{{ID: "n1", Label: "Launch", Shape: "ellipse", W: 160, H: 60}},
	}
	rec := httptest.NewRecorder()
	helpers.WriteSSEFrame(rec, map[string]interface{}{"result": result})

	frame := rec.Body.String()
	if !strings.HasPrefix(frame, "data: ") || !strings.HasSuffix(frame, "\n\n") || strings.Count(frame, "\n") != 2 {
		t.Fatalf("not one SSE data frame: %q", frame)
	}
	var got struct {
		Result struct {
			Nodes []json.RawMessage `json:"nodes"`
			Edges json.RawMessage   `json:"edges"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(frame, "data: ")), &got); err != nil {
		t.Fatalf("the frame isn't JSON (%v): %q", err, frame)
	}
	if len(got.Result.Nodes) != 1 {
		t.Errorf("the frame's nodes: %d, want 1", len(got.Result.Nodes))
	}
	if string(got.Result.Edges) != "[]" {
		t.Errorf("a one-node diagram's edges go as %s, want [] (the web reads null as no list and draws nothing)", got.Result.Edges)
	}
	if !rec.Flushed {
		t.Error("the frame was not flushed")
	}
	if result.Edges != nil {
		t.Error("sending the frame changed the result it sent")
	}
}
