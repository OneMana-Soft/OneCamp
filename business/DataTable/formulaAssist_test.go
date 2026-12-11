package business

// The AI's help in the formula editor (formulaAssist.go), without a database:
// what the prompt holds (field names and kinds, the registry's functions,
// never a row or the table's name), the model's JSON object read, a formula
// that doesn't check asked for again once with the reason, and a second
// miss said in words. Who may ask (managers only) runs against Postgres in
// formulaAssist_integration_test.go.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	formula "github.com/akashc777/OneCamp/business/Formula"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

// scriptedModel answers each chat with the next of its answers, and keeps
// what it was asked.
type scriptedModel struct {
	ai.LLMProvider
	answers []string
	asked   [][]ai.ChatMessage
}

func (m *scriptedModel) Chat(_ context.Context, msgs []ai.ChatMessage, _ ai.ChatOptions) (string, error) {
	m.asked = append(m.asked, msgs)
	a := m.answers[0]
	if len(m.answers) > 1 {
		m.answers = m.answers[1:]
	}
	return a, nil
}

// lastUser is the last thing the model was told as the user.
func (m *scriptedModel) lastUser() string {
	msgs := m.asked[len(m.asked)-1]
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}

func answerJSON(formulaText, why string) string {
	b, _ := json.Marshal(map[string]string{"formula": formulaText, "why": why})
	return string(b)
}

// assistInputs is a table's fields as a formula reads them: a vendor link
// with a linked table's fields, and the formula field being written.
func assistInputs(self uuid.UUID) []formula.Field {
	vendor := uuid.New()
	fields := []*model.Field{
		{Id: uuid.New(), Name: "Name", Type: model.FieldText},
		{Id: uuid.New(), Name: "Price", Type: model.FieldNumber},
		{Id: uuid.New(), Name: "Due", Type: model.FieldDate},
		{Id: uuid.New(), Name: "Won", Type: model.FieldCheckbox},
		{Id: vendor, Name: "Vendor", Type: model.FieldRelation},
		{Id: self, Name: "Being written", Type: model.FieldFormula, Config: `{"formula":"1"}`},
	}
	in := formulaInputs(fields)
	for i := range in {
		if in[i].ID == vendor.String() {
			in[i].Linked = formulaInputs([]*model.Field{{Id: uuid.New(), Name: "City", Type: model.FieldText}})
		}
	}
	return in
}

func TestFormulaAssistAsksWithFieldNamesAndKindsAndTheRegistry(t *testing.T) {
	self := uuid.New()
	m := &scriptedModel{answers: []string{answerJSON("{Price} / SUM(ALL({Price}))", "Each row's share of the total price")}}
	ans, err := writeFormula(context.Background(), m, nil, assistInputs(self), self.String(), "each row's share of the price", "", "")
	if err != nil || ans.Formula != "{Price} / SUM(ALL({Price}))" || ans.Why != "Each row's share of the total price" {
		t.Fatalf("answer: %+v, %v", ans, err)
	}
	if len(m.asked) != 1 {
		t.Fatalf("asked %d times", len(m.asked))
	}
	user := m.lastUser()
	for _, want := range []string{"{Name}: text", "{Price}: number", "{Due}: date", "{Won}: checkbox", "{Vendor}.{City}: a list of text", "What it should work out: each row's share of the price"} {
		if !strings.Contains(user, want) {
			t.Errorf("the ask has no %q:\n%s", want, user)
		}
	}
	// The field being written can't read itself, so it isn't offered.
	if strings.Contains(user, "Being written") {
		t.Errorf("the ask names the field being written:\n%s", user)
	}
	system := m.asked[0][0].Content
	sigs := formula.Signatures()
	if len(sigs) < 150 {
		t.Fatalf("the registry lists %d functions", len(sigs))
	}
	// Every function of the registry, as it takes and gives, and no other.
	for _, s := range sigs {
		if !strings.Contains(system, "\n"+s.Name+": "+s.Takes) {
			t.Errorf("the system prompt has no %s", s.Name)
		}
	}
	for _, want := range []string{"SUMIF: 2 to 3 values, gives number", "IF: 2 to 3 values, gives what its branches give", "TODAY: no values, gives date", `{"formula": "<the formula>"`} {
		if !strings.Contains(system, want) {
			t.Errorf("the system prompt has no %q", want)
		}
	}
}

func TestFormulaAssistFixSaysWhatsWrong(t *testing.T) {
	self := uuid.New()
	inputs := assistInputs(self)
	_, problem := formula.Check("SUM({Price}", inputs, self.String())
	if problem == nil {
		t.Fatal("SUM({Price} checks")
	}
	m := &scriptedModel{answers: []string{answerJSON("SUM({Price})", "Closes the bracket")}}
	ans, err := writeFormula(context.Background(), m, nil, inputs, self.String(), "", "SUM({Price}", problem.Error())
	if err != nil || ans.Formula != "SUM({Price})" {
		t.Fatalf("answer: %+v, %v", ans, err)
	}
	user := m.lastUser()
	for _, want := range []string{"The formula so far:\nSUM({Price}", "It doesn't work: " + problem.Error(), "Fix it, keeping what it means."} {
		if !strings.Contains(user, want) {
			t.Errorf("the ask has no %q:\n%s", want, user)
		}
	}
}

func TestFormulaAssistAsksAgainOnceWithTheReason(t *testing.T) {
	self := uuid.New()
	inputs := assistInputs(self)
	_, why := formula.Check("{Cost} * 2", inputs, self.String())
	if why == nil {
		t.Fatal("{Cost} * 2 checks")
	}
	m := &scriptedModel{answers: []string{answerJSON("{Cost} * 2", "Doubles it"), answerJSON("{Price} * 2", "Doubles the price")}}
	ans, err := writeFormula(context.Background(), m, nil, inputs, self.String(), "twice the price", "", "")
	if err != nil || ans.Formula != "{Price} * 2" {
		t.Fatalf("answer: %+v, %v", ans, err)
	}
	if len(m.asked) != 2 {
		t.Fatalf("asked %d times", len(m.asked))
	}
	if user := m.lastUser(); !strings.Contains(user, "Your formula: {Cost} * 2") || !strings.Contains(user, "That formula doesn't work here: "+why.Error()) {
		t.Errorf("the second ask doesn't say why:\n%s", user)
	}
}

func TestFormulaAssistSaysASecondMissInWords(t *testing.T) {
	self := uuid.New()
	inputs := assistInputs(self)
	m := &scriptedModel{answers: []string{answerJSON("{Cost} * 2", "Doubles it")}}
	_, err := writeFormula(context.Background(), m, nil, inputs, self.String(), "twice the cost", "", "")
	_, why := formula.Check("{Cost} * 2", inputs, self.String())
	if err == nil || err.Error() != "The AI's formula doesn't work here: "+why.Error() {
		t.Errorf("after two misses: %v", err)
	}
	if len(m.asked) != 2 {
		t.Errorf("asked %d times, not twice", len(m.asked))
	}
	// An answer that isn't the object asked for, after JSON mode's own retry: said so.
	m = &scriptedModel{answers: []string{`["SUM({Price})"]`}}
	if _, err := writeFormula(context.Background(), m, nil, inputs, self.String(), "the price", "", ""); err != errAssistUnread {
		t.Errorf("an array: %v", err)
	}
}

func TestParseFormulaAnswer(t *testing.T) {
	for raw, want := range map[string]string{
		`{"formula": "{Price} * 2", "why": "x"}`:                    "{Price} * 2",
		"```json\n{\"formula\": \"SUM({Price})\"}\n```":             "SUM({Price})",
		`Here it is: {"formula": "=ROUND({Price}, 2)", "why": "y"}`: "ROUND({Price}, 2)",
	} {
		if a, err := parseFormulaAnswer(raw); err != nil || a.Formula != want {
			t.Errorf("%q: %+v, %v", raw, a, err)
		}
	}
	for _, raw := range []string{`["{Price}"]`, `{"formula": ""}`, `{"formula": "  = "}`, "Use {Price} * 2", `{"why": "no formula"}`} {
		if a, err := parseFormulaAnswer(raw); err == nil {
			t.Errorf("%q read as %+v", raw, a)
		}
	}
}

func TestAssistFormulaNeedsAnAsk(t *testing.T) {
	// Refused before any read: nothing asked, nothing to fix.
	if _, err := AssistFormula(context.Background(), uuid.New(), uuid.Nil, "  ", "\n", Actor{UserID: uuid.New()}); err != errAssistNothingAsked {
		t.Errorf("an empty ask: %v", err)
	}
}
