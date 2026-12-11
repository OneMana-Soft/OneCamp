//go:build integration

package business

// The AI's help in the formula editor (formulaAssist.go) against Postgres 12
// with every migration: a member who can open the table but not manage it is
// refused before the model is asked; the manager's answer is checked and
// previewed on the first rows; and what the model was told names the fields
// and their kinds, never a row's value or the table's name.
// Run: go test -tags=integration ./business/DataTable/ -run 'TestAssistFormula' -v

import (
	"context"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestAssistFormula(t *testing.T) {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	owner, member := uuid.New(), uuid.New()
	for i, id := range []uuid.UUID{owner, member} {
		// username and display_name are columns of different types: one
		// parameter for both can't be given a type (SQLSTATE 42P08).
		handle := []string{"assistowner", "assistmember"}[i]
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
			INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, []string{"assist-owner@example.test", "assist-member@example.test"}[i], handle, handle); err != nil {
			t.Fatalf("seed user %d: %v", i, err)
		}
	}
	actor := Actor{UserID: owner}
	table, err := CreateTable(ctx, TableInput{Name: "Quarterly Zanzibar budget", Visibility: "workspace"}, actor)
	if err != nil {
		t.Fatalf("create table: %v", err)
	}
	name, err := CreateField(ctx, table.Id, FieldInput{Name: "Item", Type: "text"}, actor)
	if err != nil {
		t.Fatalf("Item: %v", err)
	}
	price, err := CreateField(ctx, table.Id, FieldInput{Name: "Price", Type: "number"}, actor)
	if err != nil {
		t.Fatalf("Price: %v", err)
	}
	for _, r := range []struct {
		item  string
		price float64
	}{{"Saffron-77", 100}, {"Clove-88", 300}} {
		if _, err := CreateRow(ctx, table.Id, RowInput{Values: map[string]interface{}{name.Id.String(): r.item, price.Id.String(): r.price}}, actor); err != nil {
			t.Fatalf("row %s: %v", r.item, err)
		}
	}

	m := &scriptedModel{answers: []string{answerJSON("{Cost} * 2", "x"), answerJSON("{Price} * 2", "Twice the price")}}
	was := formulaModel
	formulaModel = func(context.Context, string) (ai.LLMProvider, *ai.CircuitBreaker, error) { return m, nil, nil }
	defer func() { formulaModel = was }()

	// A member who can open the table, not manage it: refused, the model never asked.
	if _, err := AssistFormula(ctx, table.Id, uuid.Nil, "twice the price", "", Actor{UserID: member}); !IsForbidden(err) {
		t.Errorf("a member: %v", err)
	}
	if len(m.asked) != 0 {
		t.Fatalf("the model was asked for a member: %d", len(m.asked))
	}

	// The manager: a miss asked again with why, then checked and previewed.
	got, err := AssistFormula(ctx, table.Id, uuid.Nil, "twice the price", "", actor)
	if err != nil {
		t.Fatalf("assist: %v", err)
	}
	if got.Formula != "{Price} * 2" || got.Why != "Twice the price" || got.Preview == nil || got.Preview.Result != "number" || got.Preview.Error != "" {
		t.Fatalf("answer: %+v (preview %+v)", got, got.Preview)
	}
	if len(got.Preview.Values) != 2 || got.Preview.Values[0] != float64(200) || got.Preview.Values[1] != float64(600) {
		t.Errorf("preview values: %v", got.Preview.Values)
	}
	if len(m.asked) != 2 {
		t.Errorf("asked %d times", len(m.asked))
	}
	for _, msgs := range m.asked {
		for _, msg := range msgs {
			for _, never := range []string{"Saffron-77", "Clove-88", "Zanzibar"} {
				if strings.Contains(msg.Content, never) {
					t.Errorf("the model was told %q", never)
				}
			}
		}
	}
	if user := m.lastUser(); !strings.Contains(user, "{Item}: text") || !strings.Contains(user, "{Price}: number") {
		t.Errorf("the ask:\n%s", user)
	}

	// Fix: a formula that reads needs an ask; one that doesn't is sent with why.
	if _, err := AssistFormula(ctx, table.Id, uuid.Nil, "", "{Price} + 1", actor); err != errAssistNothingWrong {
		t.Errorf("fixing a formula that reads: %v", err)
	}
	m.answers = []string{answerJSON("{Price} + 1", "Closes the bracket")}
	fixed, err := AssistFormula(ctx, table.Id, uuid.Nil, "", "({Price} + 1", actor)
	if err != nil || fixed.Formula != "{Price} + 1" || len(fixed.Preview.Values) != 2 {
		t.Errorf("fix: %+v, %v", fixed, err)
	}
	if user := m.lastUser(); !strings.Contains(user, "It doesn't work: ") {
		t.Errorf("the fix's ask doesn't say what's wrong:\n%s", user)
	}
}
