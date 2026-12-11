package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	ai "github.com/akashc777/OneCamp/services/AI"
)

// askWith points the board's AI model at m for one test (stubModel: translateLines_test.go).
func askWith(t *testing.T, m *stubModel) {
	t.Helper()
	prev := boardAIModel
	boardAIModel = func(context.Context, string) (ai.LLMProvider, *ai.CircuitBreaker, error) { return m, nil, nil }
	t.Cleanup(func() { boardAIModel = prev })
}

// aiOff switches board AI off for one test: the service is off, and so the person has no model.
func aiOff(t *testing.T) {
	t.Helper()
	prevOn, prevModel := boardAIOn, boardAIModel
	boardAIOn = func() bool { return false }
	boardAIModel = func(context.Context, string) (ai.LLMProvider, *ai.CircuitBreaker, error) {
		return nil, nil, errBoardAIOff
	}
	t.Cleanup(func() { boardAIOn, boardAIModel = prevOn, prevModel })
}

func answering(out ...string) *stubModel {
	return &stubModel{answer: func(n int, _ []string) string { return out[min(n, len(out))-1] }}
}

func notes(n int) []BoardClusterInput {
	out := make([]BoardClusterInput, 0, n)
	for i := range n {
		out = append(out, BoardClusterInput{ID: fmt.Sprintf("n%d", i), Text: fmt.Sprintf("note %d", i)})
	}
	return out
}

func TestAskBoardItems_AnswersFromTheItemsSentAndCitesOnlyThem(t *testing.T) {
	m := answering(`{"answer":"Two notes ask for a cheaper plan.","cites":["n0","n1","n0","elsewhere"]}`)
	askWith(t, m)
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "  What do people want?  ", notes(3), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Answer != "Two notes ask for a cheaper plan." || strings.Join(got.Cites, ",") != "n0,n1" || got.Steps != nil {
		t.Fatalf("answer %q cites %v steps %v", got.Answer, got.Cites, got.Steps)
	}
	user := m.sent[0][1].Content
	if !strings.Contains(user, "What do people want?") || !strings.Contains(user, "note 2") || strings.Contains(user, "elsewhere") {
		t.Fatalf("the model was sent %q", user)
	}
}

// A one-item answer keeps its one cite: the reply is an object at the top (JSON mode loses a lone top-level array).
func TestAskBoardItems_OneNoteOneCite(t *testing.T) {
	askWith(t, answering(`{"answer":"It says ship Friday.","cites":["n0"]}`))
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "When?", notes(1), nil)
	if err != nil || got.Answer != "It says ship Friday." || len(got.Cites) != 1 || got.Cites[0] != "n0" {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestAskBoardItems_MissingListsAtMostSixStepsBetweenTheItemsSent(t *testing.T) {
	steps := []string{`{"text":"Review the draft","after_id":"n0","before_id":"n1"}`, `{"text":"  ","after_id":"n0"}`, `{"text":"Sign off","after_id":"gone","before_id":"n2"}`}
	for i := range 8 {
		steps = append(steps, fmt.Sprintf(`{"text":"Extra %d"}`, i))
	}
	m := answering(`{"steps":[` + strings.Join(steps, ",") + `]}`)
	askWith(t, m)
	links := []BoardAskLink{{From: "n0", To: "n1"}, {From: "n1", To: "n2"}, {From: "n2", To: "outside"}, {From: "elsewhere", To: "n0"}}
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeMissing, "", notes(3), links)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != boardAskMaxSteps || got.Answer != "" || got.Cites != nil {
		t.Fatalf("got %+v", got)
	}
	if s := got.Steps[0]; s.Text != "Review the draft" || s.AfterID != "n0" || s.BeforeID != "n1" {
		t.Fatalf("first step %+v", s)
	}
	if s := got.Steps[1]; s.Text != "Sign off" || s.AfterID != "" || s.BeforeID != "n2" {
		t.Fatalf("a step's id the client didn't send is dropped: %+v", s)
	}
	user := m.sent[0][1].Content
	if !strings.Contains(user, "n1 -> n2") || strings.Contains(user, "outside") || strings.Contains(user, "elsewhere") {
		t.Fatalf("the model was sent %q", user)
	}
}

func TestAskBoardItems_CapsWhatItSends(t *testing.T) {
	m := answering(`{"answer":"ok","cites":["n0"]}`)
	askWith(t, m)
	items := notes(boardClusterMaxItems + 10)
	items[0].Text = strings.Repeat("x", boardMaxLabelLen+60)
	links := make([]BoardAskLink, 0, boardAskMaxLinks+20)
	for i := range boardAskMaxLinks + 20 {
		links = append(links, BoardAskLink{From: fmt.Sprintf("n%d", i%100), To: fmt.Sprintf("n%d", (i+1)%100)})
	}
	if _, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Sum up", items, nil); err != nil {
		t.Fatal(err)
	}
	user := m.sent[0][1].Content
	last := fmt.Sprintf("note %d", boardClusterMaxItems-1)
	if !strings.Contains(user, last) || strings.Contains(user, fmt.Sprintf("note %d", boardClusterMaxItems)) {
		t.Fatalf("items past %d reached the model", boardClusterMaxItems)
	}
	if strings.Contains(user, strings.Repeat("x", boardMaxLabelLen+1)) || !strings.Contains(user, strings.Repeat("x", boardMaxLabelLen-1)) {
		t.Fatal("an item's text is not capped at the cluster's length")
	}
	m2 := answering(`{"steps":[]}`)
	askWith(t, m2)
	if _, err := AskBoardItems(context.Background(), "u1", BoardAskModeMissing, "", items, links); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(m2.sent[0][1].Content, " -> "); n != boardAskMaxLinks {
		t.Fatalf("%d arrows reached the model, want %d", n, boardAskMaxLinks)
	}
	// CR-556: an item's id is at most 64 runes with no whitespace or control character in it, or the item is skipped
	// (in the shared reader, so Cluster skips it too); a 64-rune id is kept.
	ok64 := strings.Repeat("i", 64)
	odd := []BoardClusterInput{
		{ID: ok64, Text: "kept at 64"}, {ID: strings.Repeat("i", 65), Text: "a long id"}, {ID: "a b", Text: "a spaced id"},
		{ID: "a\nb", Text: "a newline id"}, {ID: "a\x07b", Text: "a bell id"}, {ID: "n9", Text: "a plain id"},
	}
	if clean, _ := cleanBoardItems(odd, boardClusterMaxItems); len(clean) != 2 || clean[0].ID != ok64 || clean[1].ID != "n9" {
		t.Fatalf("cleanBoardItems kept %+v", clean)
	}
	m3 := answering(`{"answer":"ok","cites":["n9"]}`)
	askWith(t, m3)
	if _, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Sum up", odd, nil); err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{"a long id", "a spaced id", "a newline id", "a bell id"} {
		if strings.Contains(m3.sent[0][1].Content, words) {
			t.Fatalf("%s reached the model", words)
		}
	}
}

func TestAskBoardItems_RefusesABadAskBeforeTheModel(t *testing.T) {
	m := answering(`{"answer":"never"}`)
	askWith(t, m)
	one := []BoardAskLink{{From: "n0", To: "n1"}}
	cases := []struct {
		name, mode, question string
		items                []BoardClusterInput
		links                []BoardAskLink
	}{
		{"a mode it doesn't know", "summarise", "q", notes(2), nil},
		{"an ask with no question", BoardAskModeAsk, "   ", notes(2), nil},
		{"a question past 500 characters", BoardAskModeAsk, strings.Repeat("q", boardAskQuestionLen+1), notes(2), nil},
		{"nothing to read", BoardAskModeAsk, "q", []BoardClusterInput{{ID: "n0", Text: "   "}}, nil},
		{"a flow with no arrow", BoardAskModeMissing, "", notes(3), nil},
		{"an arrow to an item it wasn't sent", BoardAskModeMissing, "", notes(1), one},
		{"an arrow from an item it wasn't sent", BoardAskModeMissing, "", notes(1), []BoardAskLink{{From: "n1", To: "n0"}}},
	}
	for _, c := range cases {
		if _, err := AskBoardItems(context.Background(), "u1", c.mode, c.question, c.items, c.links); err == nil {
			t.Errorf("%s: no error", c.name)
		}
	}
	if m.calls != 0 {
		t.Fatalf("the model was asked %d times for a bad ask", m.calls)
	}
}

// AI off or no model: the very refusal Cluster gives.
func TestAskBoardItems_AIOffIsClustersRefusal(t *testing.T) {
	aiOff(t)
	_, askErr := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "q", notes(3), nil)
	_, clusterErr := ClusterBoardItems(context.Background(), "u1", notes(3))
	if askErr == nil || clusterErr == nil || askErr.Error() != clusterErr.Error() {
		t.Fatalf("ask %v, cluster %v", askErr, clusterErr)
	}
	if !errors.Is(askErr, errBoardAIOff) {
		t.Fatalf("ask %v", askErr)
	}
}

func TestAskBoardItems_AnUnreadableReplyIsRetriedOnceThenRefused(t *testing.T) {
	m := answering("not json", "still not")
	askWith(t, m)
	if _, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "q", notes(2), nil); err == nil || m.calls != 2 {
		t.Fatalf("err %v after %d calls", err, m.calls)
	}
	m2 := answering("not json", `{"answer":"Second time.","cites":["n1"]}`)
	askWith(t, m2)
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "q", notes(2), nil)
	if err != nil || got.Answer != "Second time." {
		t.Fatalf("got %+v err %v", got, err)
	}
}

// CR-557 F1: with AI off, Cluster refuses with AI-off's words whatever it is sent, as it did before the ask; the
// count of notes is a question only once AI can run.
func TestClusterBoardItems_AIOffComesBeforeTheCount(t *testing.T) {
	aiOff(t)
	if _, err := ClusterBoardItems(context.Background(), "u1", notes(2)); !errors.Is(err, errBoardAIOff) {
		t.Fatalf("two notes with AI off: %v, want %q", err, errBoardAIOff)
	}
}

// CR-557 F2: each mode's reply keeps its lists on the wire when they are empty: a decline (V-1524: unrelated) that
// cites nothing is {answer, cites: [], checked: [the items read]} (V-1687), and a flow that misses nothing is
// {steps: []}, never {}.
func TestAskBoardItems_EmptyListsStayOnTheWire(t *testing.T) {
	for _, c := range []struct{ mode, question, reply, want string }{
		{BoardAskModeAsk, "Is anything late?", `{"answer":"None of these notes says when anything is due.","cites":[],"unrelated":true}`, `{"answer":"None of these notes says when anything is due.","cites":[],"checked":["n0","n1"]}`},
		{BoardAskModeMissing, "", `{"steps":[]}`, `{"steps":[]}`},
	} {
		askWith(t, answering(c.reply))
		got, err := AskBoardItems(context.Background(), "u1", c.mode, c.question, notes(2), []BoardAskLink{{From: "n0", To: "n1"}})
		if err != nil {
			t.Fatalf("%s: %v", c.mode, err)
		}
		if b, err := json.Marshal(got); err != nil || string(b) != c.want {
			t.Fatalf("%s: %s %v, want %s", c.mode, b, err, c.want)
		}
	}
}

// CR-557: a step's after or before id the client didn't send is dropped, each on its own.
func TestAskBoardItems_AStepsInventedIdsAreDropped(t *testing.T) {
	askWith(t, answering(`{"steps":[{"text":"Check stock","after_id":"n0","before_id":"phantom"},{"text":"Pack it","after_id":"ghost","before_id":"n1"}]}`))
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeMissing, "", notes(2), []BoardAskLink{{From: "n0", To: "n1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Steps) != 2 || got.Steps[0] != (BoardAskStep{Text: "Check stock", AfterID: "n0"}) || got.Steps[1] != (BoardAskStep{Text: "Pack it", BeforeID: "n1"}) {
		t.Fatalf("got %+v", got.Steps)
	}
}

// walkSelection is BOARD-WALK-199's three notes, as the client sends a selection of them: each note's words by the id
// of its text (V-1524).
func walkSelection() []BoardClusterInput {
	return []BoardClusterInput{{ID: "t1", Text: "Cheaper plan"}, {ID: "t2", Text: "Dark mode"}, {ID: "t3", Text: "Faster search"}}
}

// V-1524: a selection ask answers from the items sent and cites each one it used. A reply that cites none of them and
// doesn't say they are unrelated is no answer: it is asked again once, a cited retry stands, and a second uncited
// reply is refused rather than shown. Cites the client didn't send count for nothing, and at most boardAskMaxCites
// stand.
func TestAskBoardItems_ASelectionAskCitesWhatItUsed(t *testing.T) {
	ask := "which of these should we do first?"
	m := answering(
		`{"answer":"I'm sorry, but I don't have enough information to determine which of these should be done first.","cites":[]}`,
		`{"answer":"Start with faster search, then the cheaper plan, then dark mode.","cites":["t3","t1","t2","t9"]}`,
	)
	askWith(t, m)
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, ask, walkSelection(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.calls != 2 || got.Answer != "Start with faster search, then the cheaper plan, then dark mode." || strings.Join(got.Cites, ",") != "t3,t1,t2" {
		t.Fatalf("after %d calls: answer %q cites %v", m.calls, got.Answer, got.Cites)
	}

	m2 := answering(`{"answer":"Not enough information.","cites":[]}`)
	askWith(t, m2)
	if got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, ask, walkSelection(), nil); err == nil || m2.calls != 2 {
		t.Fatalf("an uncited decline on a selection that holds the answer stood: %+v after %d calls", got, m2.calls)
	}

	m3 := answering(`{"answer":"Do the cheaper plan first.","cites":["ghost"]}`, `{"answer":"Do the cheaper plan first.","cites":["t1"]}`)
	askWith(t, m3)
	got, err = AskBoardItems(context.Background(), "u1", BoardAskModeAsk, ask, walkSelection(), nil)
	if err != nil || m3.calls != 2 || strings.Join(got.Cites, ",") != "t1" {
		t.Fatalf("an invented cite stood for one: %+v after %d calls, err %v", got, m3.calls, err)
	}

	many := notes(boardAskMaxCites + 5)
	ids := make([]string, 0, len(many)+1)
	for _, it := range many {
		ids = append(ids, `"`+it.ID+`"`)
	}
	ids = append(ids, `"elsewhere"`)
	m4 := answering(`{"answer":"All of them.","cites":[` + strings.Join(ids, ",") + `]}`)
	askWith(t, m4)
	got, err = AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Which matter?", many, nil)
	if err != nil || m4.calls != 1 || len(got.Cites) != boardAskMaxCites || got.Cites[0] != "n0" {
		t.Fatalf("%d cites after %d calls, err %v", len(got.Cites), m4.calls, err)
	}
}

// V-1524: a decline stands only for a selection that holds nothing the question is about: the reply says so
// ("unrelated": true) and cites nothing it was sent. A reply that cites items is an answer whatever it says, and its
// cites stand. The flag never reaches the wire.
func TestAskBoardItems_ADeclineStandsOnlyForAnUnrelatedSelection(t *testing.T) {
	m := answering(`{"answer":"None of these notes is about the weather.","cites":[],"unrelated":true}`)
	askWith(t, m)
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Will it rain on Friday?", walkSelection(), nil)
	if err != nil || m.calls != 1 || got.Answer != "None of these notes is about the weather." || len(got.Cites) != 0 {
		t.Fatalf("an unrelated selection's decline: %+v after %d calls, err %v", got, m.calls, err)
	}
	if b, _ := json.Marshal(got); string(b) != `{"answer":"None of these notes is about the weather.","cites":[],"checked":["t1","t2","t3"]}` {
		t.Fatalf("on the wire: %s", b)
	}

	m2 := answering(`{"answer":"Dark mode is the one about looks.","cites":["t2"],"unrelated":true}`)
	askWith(t, m2)
	got, err = AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Which is about looks?", walkSelection(), nil)
	if err != nil || m2.calls != 1 || strings.Join(got.Cites, ",") != "t2" {
		t.Fatalf("a cited answer flagged unrelated: %+v after %d calls, err %v", got, m2.calls, err)
	}
}

// vendorSelection is ROWWALK-BOARDS03B's selection: a print vendor note, but nothing on what it costs (V-1687).
func vendorSelection() []BoardClusterInput {
	return []BoardClusterInput{{ID: "b1", Text: "Budget owner: Priya"}, {ID: "b2", Text: "Launch date: 14 March"}, {ID: "b3", Text: "Print vendor: Inkwell"}}
}

// V-1687 (claude-boards-03): a decline says which notes it read. A reply that stands with no cite left (unrelated)
// carries checked: the ids of the items the model was sent, in the order sent, after cleanBoardItems drops an empty
// item or a repeated id and caps the count, so the panel can show them on a decline.
func TestAskBoardItems_ADeclineSaysWhichNotesItRead(t *testing.T) {
	const decline = `{"answer":"The notes don't say what the print vendor costs.","cites":[],"unrelated":true}`
	const want = `{"answer":"The notes don't say what the print vendor costs.","cites":[],"checked":["b1","b2","b3"]}`
	withDropped := []BoardClusterInput{
		{ID: "b1", Text: "Budget owner: Priya"}, {ID: "e1", Text: " \n "}, {ID: "b2", Text: "Launch date: 14 March"},
		{ID: "b1", Text: "Budget owner again"}, {ID: "b3", Text: "Print vendor: Inkwell"},
	}
	for name, c := range map[string]struct {
		reply string
		items []BoardClusterInput
	}{
		"the walker's selection":                 {decline, vendorSelection()},
		"an empty item and a repeat are dropped": {decline, withDropped},
		"a decline whose only cite is invented":  {`{"answer":"The notes don't say what the print vendor costs.","cites":["ghost"],"unrelated":true}`, vendorSelection()},
	} {
		m := answering(c.reply)
		askWith(t, m)
		got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "How much is the print vendor?", c.items, nil)
		if err != nil || m.calls != 1 {
			t.Fatalf("%s: %+v after %d calls, err %v", name, got, m.calls, err)
		}
		if b, err := json.Marshal(got); err != nil || string(b) != want {
			t.Errorf("%s: on the wire %s %v, want %s", name, b, err, want)
		}
	}

	many := notes(boardClusterMaxItems + 5)
	askWith(t, answering(`{"answer":"None of these says.","cites":[],"unrelated":true}`))
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Who pays?", many, nil)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Checked []string `json:"checked"`
	}
	if b, err := json.Marshal(got); err != nil || json.Unmarshal(b, &wire) != nil || len(wire.Checked) != boardClusterMaxItems ||
		wire.Checked[0] != "n0" || wire.Checked[boardClusterMaxItems-1] != fmt.Sprintf("n%d", boardClusterMaxItems-1) {
		t.Fatalf("a decline over %d items checked %d of them (%v)", len(many), len(wire.Checked), err)
	}
}

// V-1687: only a decline carries what it read. An answer that cites (even one flagged unrelated) writes checked: []
// for old and new clients alike, and What's missing? writes its steps alone.
func TestAskBoardItems_OnlyADeclineCarriesChecked(t *testing.T) {
	for _, c := range []struct{ name, reply, want string }{
		{"a cited answer", `{"answer":"Inkwell is the print vendor; no note gives its price.","cites":["b3"]}`,
			`{"answer":"Inkwell is the print vendor; no note gives its price.","cites":["b3"],"checked":[]}`},
		{"a cited answer flagged unrelated", `{"answer":"Inkwell is the print vendor.","cites":["b3","ghost"],"unrelated":true}`,
			`{"answer":"Inkwell is the print vendor.","cites":["b3"],"checked":[]}`},
	} {
		askWith(t, answering(c.reply))
		got, err := AskBoardItems(context.Background(), "u1", BoardAskModeAsk, "Who prints it?", vendorSelection(), nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if b, err := json.Marshal(got); err != nil || string(b) != c.want {
			t.Errorf("%s: on the wire %s %v, want %s", c.name, b, err, c.want)
		}
	}

	askWith(t, answering(`{"steps":[{"text":"Get a quote","after_id":"b3"}]}`))
	got, err := AskBoardItems(context.Background(), "u1", BoardAskModeMissing, "", vendorSelection(), []BoardAskLink{{From: "b2", To: "b3"}})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(got); err != nil || string(b) != `{"steps":[{"text":"Get a quote","after_id":"b3"}]}` {
		t.Fatalf("What's missing? on the wire: %s %v", b, err)
	}
}

// V-1524: what the model is told. The items are what the person asks about, a question of judgement is answered by
// reasoning over them, every item used is cited, and a decline is only for items that have nothing to do with the
// question. The old rule ("say so when they don't hold the answer"), which declined a ranking, is gone.
func TestBoardAskPrompt_AnswersFromTheItemsAndDeclinesOnlyWhenUnrelated(t *testing.T) {
	system, user := boardAskPrompt(BoardAskModeAsk, "which of these should we do first?", walkSelection(), nil)
	for _, rule := range []string{
		`"these", "this" and "them" mean these items`,
		"rank, choose, compare or sum up",
		"cite the id of every item the answer uses",
		`"unrelated": true`,
		"only when no item has anything to do with the question",
		"never guess it",
		"cite the items you checked",
	} {
		if !strings.Contains(system, rule) {
			t.Errorf("the ask's rules lack %q", rule)
		}
	}
	if strings.Contains(system, "don't hold the answer") {
		t.Error("the ask still declines what the items don't state outright")
	}
	if !strings.Contains(user, "[t1] Cheaper plan\n") || !strings.Contains(user, "QUESTION: which of these should we do first?") {
		t.Fatalf("the model was sent %q", user)
	}
}
