package business

// Natural-language table authoring: turn a plain-English description into a
// real, ready-to-use table (header + typed columns + a few seed rows). Unlike
// the workflow draft (which only pre-fills a form), generating a table is
// cheap, non-destructive, and immediately useful, so we create it directly AS
// the requesting user and return it for them to refine. The model never sees
// or invents ids; row values are keyed by column name and mapped to field ids
// server-side after the columns exist.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/akashc777/OneCamp/helpers"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// generatedTable is the model's structured output.
type generatedTable struct {
	Name        string `json:"name"`
	Icon        string `json:"icon"`
	Description string `json:"description"`
	Fields      []struct {
		Name    string   `json:"name"`
		Type    string   `json:"type"`
		Options []string `json:"options"`
	} `json:"fields"`
	Rows []map[string]interface{} `json:"rows"`
}

const maxGeneratedRows = 25

// GenerateTable creates a table from a natural-language prompt and returns it.
// workspaceContext, when non-empty, is the same RAG context the AI assistant
// uses (content the caller can access); it lets the model ground columns and
// seed rows in real workspace data. Runs as the actor (rate/breaker bound);
// friendly errors when AI is off or the output cannot be understood.
// Best-effort on seed rows: a bad row is skipped, never failing the whole
// generation.
func GenerateTable(ctx context.Context, actor Actor, prompt string, workspaceContext string) (*model.DataTable, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("describe the table you want")
	}
	if len(prompt) > 2000 {
		prompt = prompt[:2000]
	}

	out, err := askDraft(ctx, actor, draftAsk{
		what: "the table", system: tableGenSystemPrompt(), ask: "Describe the table:\n" + prompt,
		workspaceContext: workspaceContext, maxTokens: 1500,
		valid: func(s string) bool { _, e := parseGeneratedTable(s); return e == nil },
	})
	if err != nil {
		return nil, err
	}

	gen, perr := parseGeneratedTable(out)
	if perr != nil {
		helpers.LogErrorWithContext(ctx, "GenerateTable parse err: %v (raw=%.300s)", perr, out)
		return nil, fmt.Errorf("could not understand that; try describing it differently")
	}

	tableIn, fields, err := draftInputs(gen)
	if err != nil {
		return nil, err
	}
	tbl, err := CreateTableFromTemplate(ctx, tableIn, fields, nil, actor)
	if err != nil {
		return nil, err
	}

	// Map column name -> field id (case-insensitive) so generated rows, which
	// are keyed by column name, can be written by id.
	created, lerr := model.ListFields(ctx, tbl.Id)
	if lerr == nil && len(gen.Rows) > 0 {
		byName := make(map[string]string, len(created))
		for _, cf := range created {
			byName[strings.ToLower(strings.TrimSpace(cf.Name))] = cf.Id.String()
		}
		rowCount := 0
		// The rows are the AI's, made for the asker.
		drafted := actor
		drafted.Kind = AIWriteKind(ctx)
		for _, raw := range gen.Rows {
			if rowCount >= maxGeneratedRows {
				break
			}
			values := map[string]interface{}{}
			for k, v := range raw {
				if fid, ok := byName[strings.ToLower(strings.TrimSpace(k))]; ok {
					values[fid] = v
				}
			}
			if len(values) == 0 {
				continue
			}
			if _, rerr := CreateRow(ctx, tbl.Id, RowInput{Values: values}, drafted); rerr != nil {
				helpers.LogErrorWithContext(ctx, "GenerateTable seed row err: %v", rerr)
				continue
			}
			rowCount++
		}
	}
	return tbl, nil
}

// draftInputs is the table a model's draft makes, and its columns. The table
// is private to the person who asked: the draft can quote what only they can
// read (their DMs, private channels and docs, from the workspace context), and
// it was made visible to the whole workspace at once (TAB-BUG-6). Showing it
// to the workspace is theirs to choose.
func draftInputs(gen *generatedTable) (TableInput, []FieldInput, error) {
	tableIn := TableInput{
		Name:        gen.Name,
		Description: gen.Description,
		Icon:        gen.Icon,
		Visibility:  model.VisibilityPrivate,
	}
	fields := make([]FieldInput, 0, len(gen.Fields))
	for i, f := range gen.Fields {
		if in, ok := draftField(f.Name, f.Type, f.Options, i); ok {
			fields = append(fields, in)
		}
	}
	if len(fields) == 0 {
		return TableInput{}, nil, fmt.Errorf("could not derive any columns; try describing it differently")
	}
	return tableIn, fields, nil
}

// The AI edition's drafting answers a base from a sentence (baseDraft.go).
func init() { askModel = askDraft }

// askDraft asks the asker's model for a draft, one JSON object, as every
// drafting does (a table, GenerateTable; a base, DraftBase): the AI on, their
// model, its breaker and their rate, then the workspace context (what they
// can read: their chats, channels, docs and tasks), bounded, ahead of what
// they asked. Its refusals are the person's words; the model's failure is
// logged and said as "could not generate".
func askDraft(ctx context.Context, actor Actor, d draftAsk) (string, error) {
	userUUID := actor.UserID.String()
	svc := ai.GetService()
	if svc == nil || !svc.IsEnabled() {
		return "", errAIOff
	}
	llm, cb := svc.ResolveUserModel(ctx, userUUID)
	if llm == nil {
		return "", errAIOff
	}
	if err := cb.Allow(); err != nil {
		return "", err
	}
	if err := svc.Resiliency.CheckRateLimit(ctx, userUUID); err != nil {
		return "", err
	}
	userMsg := d.ask
	if c := strings.TrimSpace(d.workspaceContext); c != "" {
		// Bound the injected context so the prompt stays within the model window.
		if len(c) > 6000 {
			c = c[:6000]
		}
		userMsg = "Relevant context from the user's workspace (their chats, channels, docs, tasks). Use it to pick the right columns and to seed real example rows when the description refers to existing work; ignore it if it isn't relevant:\n" +
			c + "\n\n" + userMsg
	}
	out, err := ai.ChatJSONWithRetry(ctx, llm, cb, d.system, userMsg,
		ai.ChatOptions{Temperature: 0.2, MaxTokens: d.maxTokens}, d.valid)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "draft %s: chat err: %v", d.what, err)
		return "", fmt.Errorf("could not generate %s", d.what)
	}
	return out, nil
}

func parseGeneratedTable(raw string) (*generatedTable, error) {
	js := helpers.ExtractJSON(raw, '{')
	if js == "" {
		return nil, fmt.Errorf("no JSON object found")
	}
	var g generatedTable
	if err := json.Unmarshal([]byte(js), &g); err != nil {
		return nil, err
	}
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		g.Name = "Untitled table"
	}
	// Cut by characters: a cut by bytes split a letter, and the table couldn't be stored.
	if r := []rune(g.Name); len(r) > maxNameLen {
		g.Name = string(r[:maxNameLen])
	}
	return &g, nil
}

func tableGenSystemPrompt() string {
	return strings.Join([]string{
		"You design a structured data table from a plain-English description. Output ONLY a single JSON object, no prose.",
		"",
		"Schema:",
		"{",
		"  \"name\": short table title,",
		"  \"icon\": a single emoji that fits the table,",
		"  \"description\": one short sentence,",
		"  \"fields\": array of columns, each {\"name\": string, \"type\": one of text|long_text|number|select|multi_select|status|date|checkbox|url|email|phone|person|rating, \"options\": array of strings (ONLY for select/multi_select/status)},",
		"  \"rows\": array of up to 8 example rows; each row is an object keyed by COLUMN NAME with a sensible value",
		"}",
		"",
		"RULES:",
		"1. The first column should be a human-readable 'Name'/'Title' text column.",
		"2. Pick 3-7 useful columns with the most appropriate types. Use select/multi_select (with options) for categorical fields, status (with options from not started to done) for a stage of work, date for dates (YYYY-MM-DD), checkbox for yes/no, number for quantities, rating for a score from 1 to 5, long_text for notes of more than one line, phone for phone numbers.",
		"3. Row values must match their column type: number -> a number, checkbox -> true/false, date -> \"YYYY-MM-DD\", select and status -> one of its options, multi_select -> array of its options, rating -> a whole number from 1 to 5.",
		"4. If workspace context is provided and the description refers to existing work (e.g. 'action items from #engineering', 'leads we discussed'), derive the seed rows from that real content. If the context is not relevant, ignore it and use plausible examples.",
		"5. Do NOT invent ids or reference external systems. Output a single valid JSON object and nothing else.",
	}, "\n")
}
