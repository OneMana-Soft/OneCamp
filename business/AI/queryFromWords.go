package business

// "Filter with AI" on the search page (jira-13, linear-31; the query
// contract's §4.9 [AI]): a person's plain words become query text in the one
// grammar (business/SearchQuery). Only text comes back: the page puts it in
// the field as chips, and the person sees and edits it before anything runs.
// The model is told the registry's fields and their values, never an index
// body or SQL, and its text is built as the asker in list mode, so a name the
// asker can't open is an issue, never a match: after one retry with the
// issues, the words themselves come back as the text (searched as words).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	"github.com/akashc777/OneCamp/helpers"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// maxFilterWords is the longest description read (a query is at most 1,000
// characters, contract §4.2).
const maxFilterWords = 500

// ErrNoFilterWords is a request with nothing to turn into a filter.
var ErrNoFilterWords = errors.New("say what to find")

// QueryFromWords is the query text for words, as the asker may run it, and
// whether the model's text was used (false: the words come back as they
// were). The errors are the AI's own (off, busy, rate-limited) or
// ErrNoFilterWords.
func QueryFromWords(ctx context.Context, who searchQuery.Asker, words string) (string, bool, error) {
	words = strings.TrimSpace(words)
	if words == "" {
		return "", false, ErrNoFilterWords
	}
	if r := []rune(words); len(r) > maxFilterWords {
		words = string(r[:maxFilterWords])
	}
	system := filterSystemPrompt(searchQuery.Fields.List())
	ask := "Words: " + words
	text, cant, err := tryFilterText(ctx, who, system, ask)
	if err != nil {
		return "", false, err
	}
	if text != "" && len(cant) == 0 {
		return text, true, nil
	}
	// Once more (two tries, never a loop of model calls), told what couldn't
	// be read: each issue as Build says it to the asker (a name they can't
	// open reads as one nothing matched).
	if text != "" {
		ask = fmt.Sprintf("Words: %s\nYour last answer was: %s\nIt can't run: %s\nAnswer again with only fields and values from the list, or plain words.", words, text, strings.Join(cant, "; "))
	}
	if text, cant, err = tryFilterText(ctx, who, system, ask); err != nil {
		return "", false, err
	}
	if text != "" && len(cant) == 0 {
		return text, true, nil
	}
	return words, false, nil
}

// tryFilterText asks the model once: its text ("" when it answered none),
// and what Build, as the asker in list mode, says stops it running.
func tryFilterText(ctx context.Context, who searchQuery.Asker, system, ask string) (string, []string, error) {
	out, err := askFilterModel(ctx, who.Subject.UserUUID, system, ask)
	if err != nil {
		return "", nil, err
	}
	text, ok := parseFilterText(out)
	if !ok || text == "" {
		return "", nil, nil
	}
	_, issues := searchQuery.Build(ctx, who, text, querySpec.Scope{Kind: querySpec.ScopeSearch}, searchQuery.ModeList)
	var cant []string
	for _, is := range issues {
		if is.Level == searchQuery.LevelError {
			cant = append(cant, is.Message)
		}
	}
	return text, cant, nil
}

// askFilterModel is the asker's own model, bound by its breaker and rate
// limit, answering JSON; a seam for tests (a fake model's answer).
var askFilterModel = func(ctx context.Context, userUUID, system, user string) (string, error) {
	svc := ai.GetService()
	if svc == nil || !svc.IsEnabled() {
		return "", ai.ErrAIDisabled
	}
	llm, cb := svc.ResolveUserModel(ctx, userUUID)
	if llm == nil {
		return "", ai.ErrAIDisabled
	}
	if err := cb.Allow(); err != nil {
		return "", err
	}
	if err := svc.Resiliency.CheckRateLimit(ctx, userUUID); err != nil {
		return "", err
	}
	out, err := ai.ChatJSONWithRetry(ctx, llm, cb, system, user,
		ai.ChatOptions{Temperature: 0.1, MaxTokens: 200},
		func(s string) bool { _, ok := parseFilterText(s); return ok })
	if err != nil {
		helpers.LogErrorWithContext(ctx, "QueryFromWords chat err: %v", err)
		return "", err
	}
	return out, nil
}

// parseFilterText reads the model's {"text": "…"}.
func parseFilterText(out string) (string, bool) {
	var answer struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &answer); err != nil || answer.Text == nil {
		return "", false
	}
	return strings.TrimSpace(*answer.Text), true
}

// filterValueForms says what each family's values look like, for fields
// without a fixed list.
var filterValueForms = map[searchQuery.Family]string{
	searchQuery.FamilyPeople: `@me, @handle or "Full Name"`,
	searchQuery.FamilyPlace:  `#channel, @person (a DM) or "a project or team's name"`,
	searchQuery.FamilyDate:   `today, yesterday, this_week, last_month, past_7_days, 2026-10-17, -7d; ranges a..b`,
	searchQuery.FamilyNumber: `a number; compare with < <= > >=`,
	searchQuery.FamilyText:   `words, or "a phrase"`,
}

// filterSystemPrompt is the grammar in brief and every registered field with
// its values (the registry's own words), nothing of any index or store.
func filterSystemPrompt(fields []searchQuery.Field) string {
	var b strings.Builder
	b.WriteString("You turn a person's description of what they want to find into a search query in OneCamp's query language.\n")
	b.WriteString(`Answer JSON only: {"text": "<the query>"}.` + "\n")
	b.WriteString("The language: field:value filters and plain words, side by side (all must match). ")
	b.WriteString(`A value with spaces goes in quotes: from:"Sam Lee". Either of two values: (status:todo OR status:in_progress). `)
	b.WriteString("Leave a word out with -: -from:@me. Ordered values compare: priority:>=high.\n")
	b.WriteString("Fields (name, other names, what it holds, values):\n")
	for _, f := range fields {
		b.WriteString("- ")
		b.WriteString(f.Name)
		if len(f.Aliases) > 0 {
			b.WriteString(" (also " + strings.Join(f.Aliases, ", ") + ")")
		}
		if f.Help != "" {
			b.WriteString(": " + f.Help)
		}
		switch {
		case len(f.Choices) > 0:
			values := make([]string, 0, len(f.Choices))
			for _, c := range f.Choices {
				values = append(values, c.Value)
			}
			b.WriteString(". Values: " + strings.Join(values, ", "))
		case filterValueForms[f.Family] != "":
			b.WriteString(". Values: " + filterValueForms[f.Family])
		}
		b.WriteString("\n")
	}
	b.WriteString("Rules: use only these fields. Write names of people, channels and projects exactly as the person wrote them; never invent a name, an id or a value. ")
	b.WriteString("Words that aren't a filter stay as words. Never write SQL, code or anything but the query.")
	return b.String()
}
