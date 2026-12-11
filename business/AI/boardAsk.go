package business

// Ask about this and What's missing? on a board (claude-boards-03): the client sends the notes and shapes in scope
// (a selection, a frame's children or the whole board, as the board may leave the tab, so private notes are already
// out), and the model reads only those. Ask answers a question and cites the items it used; What's missing? reads a
// flow (the items plus the arrows between them) and suggests steps the client lists as drafts to keep or drop.
// Nothing is stored and the board is never written here; the controller lets on editors and owners only, as Cluster.
//
// Both replies are a JSON object at the top (JSON mode loses a single-item top-level array), item ids are held to
// the set the client sent, and every count and length is capped here whatever the client sent.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/akashc777/OneCamp/helpers"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// The two modes of POST /board/aiAsk.
const (
	BoardAskModeAsk     = "ask"
	BoardAskModeMissing = "missing"
)

const (
	boardAskQuestionLen = 500
	boardAskMaxLinks    = 240
	boardAskMaxSteps    = 6
	boardAskMaxCites    = 40
)

// BoardAskLink is an arrow from one item sent to another (What's missing? reads a flow).
type BoardAskLink struct {
	From string
	To   string
}

// BoardAskStep is one suggested step: its words, and the items it goes after and before when the model names them.
type BoardAskStep struct {
	Text     string `json:"text"`
	AfterID  string `json:"after_id,omitempty"`
	BeforeID string `json:"before_id,omitempty"`
}

// BoardAskResult is an ask's answer and cites (mode ask), or What's missing?'s steps (mode missing). On the wire it
// is its mode's reply alone (MarshalJSON), every list in it present when empty.
// Checked is what a decline that cites nothing read: the ids of the items sent to the model, in order (V-1687).
type BoardAskResult struct {
	Mode    string
	Answer  string
	Cites   []string
	Checked []string
	Steps   []BoardAskStep
}

// boardAskAnswer and boardAskSteps are the two replies on the wire, one per mode: {answer, cites, checked} and {steps}.
type boardAskAnswer struct {
	Answer  string   `json:"answer"`
	Cites   []string `json:"cites"`
	Checked []string `json:"checked"`
}

type boardAskSteps struct {
	Steps []BoardAskStep `json:"steps"`
}

// MarshalJSON writes the result as its mode's reply: an answer that cites nothing is {answer, cites: []}, and a flow
// that misses nothing is {steps: []}.
// An ask's checked is always a list: the items a decline read, or [] beside an answer that cites (V-1687).
func (r BoardAskResult) MarshalJSON() ([]byte, error) {
	if r.Mode == BoardAskModeMissing {
		return json.Marshal(boardAskSteps{Steps: append([]BoardAskStep{}, r.Steps...)})
	}
	return json.Marshal(boardAskAnswer{Answer: r.Answer, Cites: append([]string{}, r.Cites...), Checked: append([]string{}, r.Checked...)})
}

// boardAskRaw is the object the model must reply with, in either mode. Unrelated is an ask's decline: no item sent
// has anything to do with the question (V-1524). It never reaches the wire.
type boardAskRaw struct {
	Answer    string         `json:"answer"`
	Cites     []string       `json:"cites"`
	Unrelated bool           `json:"unrelated"`
	Steps     []BoardAskStep `json:"steps"`
}

// AskBoardItems answers a question about the items sent (mode ask) or suggests the steps a flow is missing (mode
// missing). A bad ask is refused before the model is asked; the caller (controller) enforces board edit access.
func AskBoardItems(ctx context.Context, userUUID, mode, question string, items []BoardClusterInput, links []BoardAskLink) (*BoardAskResult, error) {
	if mode != BoardAskModeAsk && mode != BoardAskModeMissing {
		return nil, fmt.Errorf("ask about the board, or ask what a flow is missing")
	}
	question = sanitizeSynthesis(question)
	if mode == BoardAskModeAsk && question == "" {
		return nil, fmt.Errorf("type a question about the notes first")
	}
	if len([]rune(question)) > boardAskQuestionLen {
		return nil, fmt.Errorf("keep the question under %d characters", boardAskQuestionLen)
	}
	clean, textByID := cleanBoardItems(items, boardClusterMaxItems)
	if len(clean) == 0 {
		return nil, fmt.Errorf("there's nothing in scope to read: select some notes or shapes first")
	}
	arrows := make([]BoardAskLink, 0, min(len(links), boardAskMaxLinks))
	if mode == BoardAskModeMissing {
		for _, l := range links {
			from, to := strings.TrimSpace(l.From), strings.TrimSpace(l.To)
			if textByID[from] == "" || textByID[to] == "" || from == to {
				continue
			}
			arrows = append(arrows, BoardAskLink{From: from, To: to})
			if len(arrows) >= boardAskMaxLinks {
				break
			}
		}
		if len(arrows) == 0 {
			return nil, fmt.Errorf("draw an arrow between two steps first, so there's a flow to read")
		}
	}

	llm, cb, err := boardAIModel(ctx, userUUID)
	if err != nil {
		return nil, err
	}
	system, user := boardAskPrompt(mode, question, clean, arrows)
	// An ask's reply stands when it cites an item sent, or declines them all as unrelated (V-1524): an uncited answer
	// that doesn't say so is asked again once, and refused if it stays uncited.
	parse := func(out string) (boardAskRaw, bool) {
		var raw boardAskRaw
		js := helpers.ExtractJSON(out, '{')
		if js == "" || json.Unmarshal([]byte(js), &raw) != nil {
			return raw, false
		}
		if mode != BoardAskModeAsk {
			return raw, true
		}
		got := boardAskResult(mode, raw, textByID)
		return raw, got.Answer != "" && (len(got.Cites) > 0 || raw.Unrelated)
	}
	out, err := ai.ChatJSONWithRetry(ctx, llm, cb, system, user, ai.ChatOptions{Temperature: 0.2, MaxTokens: 1200}, func(out string) bool {
		_, ok := parse(out)
		return ok
	})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/AskBoardItems %s failed: %+v", mode, err)
	}
	raw, ok := parse(out)
	if err != nil || !ok {
		return nil, fmt.Errorf("the AI couldn't read these notes right now, please try again")
	}
	got := boardAskResult(mode, raw, textByID)
	// V-1687: a decline that cites nothing says which items it read: those sent to the model (clean), in that order.
	if mode == BoardAskModeAsk && raw.Unrelated && len(got.Cites) == 0 {
		got.Checked = make([]string, 0, len(clean))
		for _, it := range clean {
			got.Checked = append(got.Checked, it.ID)
		}
	}
	return got, nil
}

// boardAskResult keeps what the reply may carry: an answer and the ids it cites among the items sent (a reply that
// cites one is an answer whatever its unrelated says), or at most boardAskMaxSteps steps whose after/before ids are
// among them.
func boardAskResult(mode string, raw boardAskRaw, textByID map[string]string) *BoardAskResult {
	if mode == BoardAskModeAsk {
		out := &BoardAskResult{Mode: mode, Answer: sanitizeSynthesis(raw.Answer), Cites: []string{}}
		seen := map[string]bool{}
		for _, id := range raw.Cites {
			id = strings.TrimSpace(id)
			if textByID[id] != "" && !seen[id] && len(out.Cites) < boardAskMaxCites {
				seen[id] = true
				out.Cites = append(out.Cites, id)
			}
		}
		return out
	}
	out := &BoardAskResult{Mode: mode, Steps: []BoardAskStep{}}
	known := func(id string) string {
		if id = strings.TrimSpace(id); textByID[id] != "" {
			return id
		}
		return ""
	}
	for _, s := range raw.Steps {
		text := sanitizeLabel(s.Text)
		if text == "" {
			continue
		}
		out.Steps = append(out.Steps, BoardAskStep{Text: text, AfterID: known(s.AfterID), BeforeID: known(s.BeforeID)})
		if len(out.Steps) >= boardAskMaxSteps {
			break
		}
	}
	return out
}

// boardAskPrompt is each mode's instructions and the items (and arrows) it reads, one per line.
func boardAskPrompt(mode, question string, items []BoardClusterInput, arrows []BoardAskLink) (string, string) {
	var b strings.Builder
	b.WriteString("ITEMS ([id] text):\n")
	b.WriteString(boardItemLines(items))
	if mode == BoardAskModeAsk {
		b.WriteString("\nQUESTION: ")
		b.WriteString(question)
		return `You answer a question about notes and shapes on a whiteboard. The items given are what the person is ` +
			`asking about: "these", "this" and "them" mean these items. Read ONLY the items; never use anything else. ` +
			`Answer from them even when they don't state the answer outright: when the question asks you to rank, ` +
			`choose, compare or sum up, reason over the items and say why. When it asks for a fact the items don't give ` +
			`(a date, an owner, a number), say so plainly, never guess it, and cite the items you checked. ` +
			`Always cite the id of every item the answer ` +
			`uses. Reply with ONLY a JSON object: {"answer": "two to five plain sentences", "cites": ["an item's id"], ` +
			`"unrelated": false}. Set "unrelated": true, with "cites": [] and an answer that says so, only when no ` +
			`item has anything to do with the question. Cite only ids from the list. No prose outside the JSON, no ` +
			`code fences.`, b.String()
	}
	b.WriteString("\nARROWS (the id it starts from, then the id it points to):\n")
	for _, a := range arrows {
		b.WriteString(a.From + " -> " + a.To + "\n")
	}
	return fmt.Sprintf(`You review a flow drawn on a whiteboard: the items are its steps and the arrows its order. `+
		`Suggest the steps it is missing (at most %d), each a short label of a few words. Reply with ONLY a JSON `+
		`object: {"steps": [{"text": "the step", "after_id": "the id it follows", "before_id": "the id it leads to"}]}. `+
		`after_id and before_id are ids from the list, or left out. An empty list when nothing is missing. No prose `+
		`outside the JSON, no code fences.`, boardAskMaxSteps), b.String()
}
