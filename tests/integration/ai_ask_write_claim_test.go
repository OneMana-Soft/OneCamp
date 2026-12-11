//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	aiController "github.com/akashc777/OneCamp/controllers/AI"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// claimingModel answers every chat with one scripted reply and counts the
// calls an answer makes: the streamed first answer and the corrective round
// (its last turn is ai.NoWriteCorrection). Embeddings and /api/show go to the
// ask-fit fake.
type claimingModel struct {
	fit *sizeCappedModel

	mu          sync.Mutex
	reply       string
	streamed    int
	corrections int
}

func (m *claimingModel) script(reply string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply, m.streamed, m.corrections = reply, 0, 0
}

func (m *claimingModel) calls() (streamed, corrections int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.streamed, m.corrections
}

func (m *claimingModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/chat" {
		m.fit.ServeHTTP(w, r)
		return
	}
	var in struct {
		Messages []struct{ Role, Content string } `json:"messages"`
		Stream   bool                             `json:"stream"`
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	m.mu.Lock()
	if in.Stream {
		m.streamed++
	}
	if n := len(in.Messages); n > 0 && in.Messages[n-1].Content == ai.NoWriteCorrection {
		m.corrections++
	}
	reply := m.reply
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"message": map[string]string{"role": "assistant", "content": reply},
		"done":    true,
	})
}

// sseFrames decodes the JSON frames of an ask stream's body.
func sseFrames(body string) []map[string]any {
	var frames []map[string]any
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(strings.TrimSpace(line), "data:")
		if !ok {
			continue
		}
		var f map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(data)), &f) == nil {
			frames = append(frames, f)
		}
	}
	return frames
}

// V-1697 on the whole ask, controller to saved session: the assistant never
// says "scheduled" for a booking nobody confirmed. A model that claims the
// booking with no tool call gets one corrective round and the honest line; a
// model that makes the create call gets the card, and nothing is written until
// the member confirms it (ExecuteAction).
func TestAskStreamFakeModelClaimsScheduledWithoutCreate(t *testing.T) {
	ctx := context.Background()
	model := &claimingModel{fit: &sizeCappedModel{limit: 1 << 30}}
	// The question's attendees are teammates in the workspace, so the card's
	// create finds them by name when the member confirms it.
	asker, call := askOnFakeModel(t, model, "Maya Chen", "Jonas Weber")
	id := asker.UserPostgresInfo.Id.String()
	const question = "Schedule a 30-minute meeting with Maya Chen and Jonas Weber on Wednesday at 10:00, titled rowwalk v1697 sync."

	ask := func(t *testing.T, reply string) (frames []map[string]any, session string) {
		t.Helper()
		model.script(reply)
		session, err := ai.CreateSession(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		code, body := call(t, aiController.AskAIStream, map[string]any{"question": question, "session_id": session})
		if code != http.StatusOK {
			t.Fatalf("the ask answered %d: %.300s", code, body)
		}
		return sseFrames(body), session
	}
	framesWith := func(frames []map[string]any, key string) []any {
		var vals []any
		for _, f := range frames {
			if v, ok := f[key]; ok {
				vals = append(vals, v)
			}
		}
		return vals
	}
	eventRows := func(t *testing.T) int {
		t.Helper()
		var n int
		if err := postgresInit.DBConn.SqlDB.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE title = 'rowwalk v1697 sync'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("a claim with no tool call is held after one corrective round", func(t *testing.T) {
		frames, session := ask(t, "I've scheduled a 30-minute meeting with Maya Chen and Jonas Weber, set for Wednesday at 10:00 AM. All three of you are invited.")
		replaces := framesWith(frames, "replace")
		if len(replaces) != 1 {
			t.Fatalf("want one replace frame, got %v", replaces)
		}
		if text, _ := replaces[0].(string); text == "" || strings.Contains(strings.ToLower(text), "scheduled") {
			t.Errorf("the replace frame still claims the booking: %q", text)
		}
		if acts := framesWith(frames, "actions"); len(acts) != 0 {
			t.Errorf("nothing was proposed, yet an actions frame went out: %v", acts)
		}
		if len(framesWith(frames, "done")) != 1 {
			t.Errorf("no done frame arrived")
		}
		if streamed, corrections := model.calls(); streamed != 1 || corrections != 1 {
			t.Errorf("want the model called twice (the answer and one corrective round), got %d streamed and %d corrective", streamed, corrections)
		}
		history, err := ai.GetSessionHistory(ctx, session, id)
		if err != nil || len(history) == 0 {
			t.Fatalf("the answer was not saved: %v (%d messages)", err, len(history))
		}
		if saved := history[len(history)-1]; saved.Role != "assistant" || strings.Contains(strings.ToLower(saved.Content), "scheduled") {
			t.Errorf("the saved answer claims the booking: %+v", saved)
		}
		if n := eventRows(t); n != 0 {
			t.Errorf("an event row was written with no confirm: %d", n)
		}
	})

	t.Run("a create call goes out as one card that writes nothing until the member confirms it", func(t *testing.T) {
		frames, _ := ask(t, "Here it is.\n<tool_call>\n{\"tool\": \"calendar_create_event\", \"params\": {\"title\": \"rowwalk v1697 sync\", \"start_time\": \"2026-12-02T10:00:00+05:30\", \"attendees\": \"Maya Chen, Jonas Weber\"}, \"description\": \"Book rowwalk v1697 sync\"}\n</tool_call>")
		acts := framesWith(frames, "actions")
		if len(acts) != 1 {
			t.Fatalf("want exactly one actions frame, got %v", acts)
		}
		list, _ := acts[0].([]any)
		if len(list) != 1 {
			t.Fatalf("want one proposed action, got %v", acts[0])
		}
		card, _ := list[0].(map[string]any)
		if card["tool_name"] != "calendar_create_event" {
			t.Errorf("the card is not the create: %v", list[0])
		}
		if _, corrections := model.calls(); corrections != 0 {
			t.Errorf("a proposed create needs no corrective round, got %d", corrections)
		}
		if len(framesWith(frames, "done")) != 1 {
			t.Errorf("no done frame arrived")
		}
		if n := eventRows(t); n != 0 {
			t.Errorf("the ask wrote an event row before the member confirmed: %d", n)
		}

		// The member confirms the card: the client posts the card's tool and
		// params, as they came in the actions frame, and that books the event.
		params := map[string]string{}
		cardParams, _ := card["params"].(map[string]any)
		for k, v := range cardParams {
			s, ok := v.(string)
			if !ok {
				t.Fatalf("the card's %q is not text: %v", k, v)
			}
			params[k] = s
		}
		code, body := call(t, aiController.ExecuteAction, map[string]any{"tool_name": card["tool_name"], "params": params})
		if code != http.StatusOK {
			t.Fatalf("confirming the card answered %d: %.300s", code, body)
		}
		// ExecuteAction answers 200 for a refused action too; data.success says
		// whether it ran.
		var confirmed struct {
			Data struct {
				Success bool `json:"success"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(body), &confirmed); err != nil || !confirmed.Data.Success {
			t.Errorf("confirming the card did not run the create: %.300s", body)
		}
		if n := eventRows(t); n != 1 {
			t.Errorf("confirming the card must book exactly one event, got %d row(s): %.300s", n, body)
		}
	})
}
