package business

// The AI writes and fixes a formula in the table's formula editor
// (claude-sheets-03 item 3, gsheets-ai-01): POST /tables/{id}/formula/assist.
// A manager asks in words ("each row's share of the total price"), or asks
// for a formula that doesn't read to be fixed; the model answers one formula,
// which is checked against the table's fields (formula.Check, as a save is)
// and previewed on the first rows (previewOn, as the editor's preview is)
// before it's offered. Nothing is saved: the editor offers it, and the
// manager applies it and saves the field as with a formula they typed.
//
// What the model reads: the table's field NAMES and the kinds a formula reads
// them as (and a linked table's, after {Link}.), the function catalogue from
// the evaluator's own registry (formula.Signatures), and what the manager
// typed: their ask, their formula and why it doesn't read. Never a row's
// value, and never the table's name.
//
// A formula that doesn't check is asked for again ONCE, with the reason;
// still wrong, the endpoint says so in words. The edition without AI has no
// such file: its controller answers 501, as /tables/generate's does
// (tableDraft.go).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	formula "github.com/akashc777/OneCamp/business/Formula"
	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

// FormulaAssist is the AI's formula, why it works, and its preview on the
// first rows.
type FormulaAssist struct {
	Formula string          `json:"formula"`
	Why     string          `json:"why"`
	Preview *FormulaPreview `json:"preview"`
}

// formulaAnswer is the model's structured output: a JSON object (JSON mode
// can't return a bare value).
type formulaAnswer struct {
	Formula string `json:"formula"`
	Why     string `json:"why"`
	// miss is why Formula doesn't check against the table's fields (nil
	// when it does): never the model's to say.
	miss error
}

const (
	// maxAskLen and maxAssistFormulaLen bound what a manager's request
	// puts in a prompt, in characters.
	maxAskLen           = 1000
	maxAssistFormulaLen = 4000
	// maxAssistFields bounds the fields a prompt names, a linked table's
	// counted with the rest: a wide table still asks in a bounded prompt.
	maxAssistFields = 200
)

var (
	//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
	errAssistNothingAsked = fmt.Errorf("Say what the formula should work out")
	//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
	errAssistNothingWrong = fmt.Errorf("This formula reads as it is; say what it should work out instead")
	//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
	errAssistUnread = fmt.Errorf("The AI's answer couldn't be read; try asking differently")
	errAIOff        = fmt.Errorf("AI is not enabled for this workspace")
)

// formulaModel is the asker's model, once their breaker and AI rate limit let
// a call through: a var, so a test asks a stand-in.
var formulaModel = func(ctx context.Context, userUUID string) (ai.LLMProvider, *ai.CircuitBreaker, error) {
	svc := ai.GetService()
	if svc == nil || !svc.IsEnabled() {
		return nil, nil, errAIOff
	}
	llm, cb := svc.ResolveUserModel(ctx, userUUID)
	if llm == nil {
		return nil, nil, errAIOff
	}
	if err := cb.Allow(); err != nil {
		return nil, nil, err
	}
	if err := svc.Resiliency.CheckRateLimit(ctx, userUUID); err != nil {
		return nil, nil, err
	}
	return llm, cb, nil
}

// AssistFormula writes a formula for a field (uuid.Nil for a new one) on a
// table the actor may manage, from ask, or fixes src when it doesn't read.
// Either may be empty, not both; with no ask, src must have something wrong.
func AssistFormula(ctx context.Context, tableID, fieldID uuid.UUID, ask, src string, actor Actor) (*FormulaAssist, error) {
	ask = clipRunes(strings.TrimSpace(ask), maxAskLen)
	src = clipRunes(strings.TrimSpace(src), maxAssistFormulaLen)
	if ask == "" && src == "" {
		return nil, errAssistNothingAsked
	}
	if _, err := loadManageable(ctx, tableID, actor); err != nil {
		return nil, err
	}
	fields, err := model.ListFields(ctx, tableID)
	if err != nil {
		return nil, storeFailed("failed to load fields")
	}
	if err := roomForFormula(fields, fieldID); err != nil {
		return nil, err
	}
	inputs := withLinked(formulaInputs(fields), fields, linkedFieldsFor(ctx, actor))
	self := draftID(fieldID)
	problem := ""
	if src != "" {
		if _, cerr := formula.Check(src, inputs, self); cerr != nil {
			problem = cerr.Error()
		}
	}
	if ask == "" && problem == "" {
		return nil, errAssistNothingWrong
	}
	llm, cb, err := formulaModel(ctx, actor.UserID.String())
	if err != nil {
		return nil, err
	}
	ans, err := writeFormula(ctx, llm, cb, inputs, self, ask, src, problem)
	if err != nil {
		return nil, err
	}
	preview, err := previewOn(ctx, tableID, fieldID, ans.Formula, actor, fields, inputs)
	if err != nil {
		return nil, err
	}
	return &FormulaAssist{Formula: ans.Formula, Why: ans.Why, Preview: preview}, nil
}

// writeFormula asks the model for a formula and checks it against inputs; one
// that doesn't check is asked for again with the reason, once.
func writeFormula(ctx context.Context, llm ai.LLMProvider, cb *ai.CircuitBreaker, inputs []formula.Field, self, ask, src, problem string) (*formulaAnswer, error) {
	user := formulaAsk(inputs, self, ask, src, problem)
	ans, err := askFormula(ctx, llm, cb, inputs, self, user)
	if err != nil || ans.miss == nil {
		return ans, err
	}
	user += fmt.Sprintf("\n\nYour formula: %s\n\nThat formula doesn't work here: %s\nWrite one that does.", ans.Formula, ans.miss)
	ans, err = askFormula(ctx, llm, cb, inputs, self, user)
	if err != nil {
		return nil, err
	}
	if ans.miss != nil {
		//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
		return nil, fmt.Errorf("The AI's formula doesn't work here: %s", ans.miss)
	}
	return ans, nil
}

// askFormula is one ask: the model's formula, with why it doesn't check
// against inputs.
func askFormula(ctx context.Context, llm ai.LLMProvider, cb *ai.CircuitBreaker, inputs []formula.Field, self, user string) (*formulaAnswer, error) {
	out, err := ai.ChatJSONWithRetry(ctx, llm, cb, formulaSystemPrompt, user,
		ai.ChatOptions{Temperature: 0.1, MaxTokens: 600},
		func(s string) bool { _, e := parseFormulaAnswer(s); return e == nil })
	if err != nil {
		helpers.LogErrorWithContext(ctx, "AssistFormula chat err: %v", err)
		//lint:ignore ST1005 the person reads this error as a sentence, so it starts with a capital
		return nil, fmt.Errorf("The AI couldn't write a formula just now; try again")
	}
	ans, perr := parseFormulaAnswer(out)
	if perr != nil {
		helpers.LogErrorWithContext(ctx, "AssistFormula parse err: %v (raw=%.300s)", perr, out)
		return nil, errAssistUnread
	}
	_, ans.miss = formula.Check(ans.Formula, inputs, self)
	return ans, nil
}

// parseFormulaAnswer reads the model's {"formula": ..., "why": ...}.
func parseFormulaAnswer(raw string) (*formulaAnswer, error) {
	js := helpers.ExtractJSON(raw, '{')
	if js == "" {
		return nil, fmt.Errorf("no JSON object found")
	}
	var a formulaAnswer
	if err := json.Unmarshal([]byte(js), &a); err != nil {
		return nil, err
	}
	a.Formula = strings.TrimSpace(a.Formula)
	// A formula is one expression; "=" is how a spreadsheet starts one.
	a.Formula = strings.TrimSpace(strings.TrimPrefix(a.Formula, "="))
	a.Why = clipRunes(strings.TrimSpace(a.Why), 400)
	if a.Formula == "" {
		return nil, fmt.Errorf("no formula")
	}
	return &a, nil
}

// formulaAsk is the user's turn: the fields the formula may read, by name and
// kind, and what the manager typed. Fields only, never rows.
func formulaAsk(inputs []formula.Field, self, ask, src, problem string) string {
	var b strings.Builder
	b.WriteString("The table's fields, as a formula reads them:\n")
	n := 0
	for _, f := range inputs {
		if f.ID == self {
			continue
		}
		if n >= maxAssistFields {
			break
		}
		n++
		fmt.Fprintf(&b, "{%s}: %s\n", f.Name, f.Kind.Name())
		for _, l := range f.Linked {
			if n >= maxAssistFields {
				break
			}
			n++
			fmt.Fprintf(&b, "{%s}.{%s}: a list of %s, from the rows {%s} links to\n", f.Name, l.Name, l.Kind.Name(), f.Name)
		}
	}
	if n == 0 {
		b.WriteString("(none)\n")
	}
	if src != "" {
		b.WriteString("\nThe formula so far:\n" + src + "\n")
		if problem != "" {
			b.WriteString("It doesn't work: " + problem + "\n")
		}
	}
	if ask != "" {
		b.WriteString("\nWhat it should work out: " + ask + "\n")
	} else {
		b.WriteString("\nFix it, keeping what it means.\n")
	}
	return b.String()
}

// formulaSystemPrompt is the instructions and every function the evaluator
// knows, from its registry: worked out once.
var formulaSystemPrompt = func() string {
	var b strings.Builder
	b.WriteString(strings.Join([]string{
		"You write one formula for a column of a table. Each row works it out from its own cells.",
		`Output ONLY a JSON object: {"formula": "<the formula>", "why": "<one short sentence on what it works out>"}. No prose, no code fences.`,
		"Rules:",
		"- Name fields in braces, exactly as listed: {Price}. A linked table's field: {Link}.{Field}, a list of the linked rows' values.",
		`- Text goes in double quotes; join text with &; + - * / for numbers; comparisons = != < > <= >=. No "=" before the formula.`,
		"- Use only the functions listed below, with the number of values each takes.",
		"- Other rows: ALL({Field}) is a whole column, and only these take one: SUM, AVERAGE, MEDIAN, MIN, MAX, COUNT, COUNTA, COUNTALL of ALL({Field});",
		`  SUMIF(ALL({Status}), "Done", ALL({Price})); AVERAGEIF the same; COUNTIF(ALL({Status}), "Done"); LOOKUP("Acme", ALL({Name}), ALL({Price})) with a key written in the formula.`,
		"  {Price} / SUM(ALL({Price})) is a row's share of the column. A formula can't total its own column.",
		"- Read only the fields listed. If the ask can't be done with them, write the closest formula and say so in why.",
		"",
		"Functions (name: how many values it takes, what it gives):",
	}, "\n"))
	b.WriteString("\n")
	for _, s := range formula.Signatures() {
		b.WriteString(s.Name + ": " + s.Takes)
		if s.Gives != "" {
			b.WriteString(", gives " + s.Gives)
		}
		b.WriteString("\n")
	}
	return b.String()
}()

// clipRunes cuts s to at most n characters, never inside a letter.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
