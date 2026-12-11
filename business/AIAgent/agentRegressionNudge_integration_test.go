//go:build integration

package business

// V-1283: an agent that started failing its tests never told its owner.
// notifyRegression writes a nudge of kind agent_regression, which
// workspace_nudges' kind check (migration 75) did not admit, so every insert
// failed (SQLSTATE 23514) and was only logged.
//
// Run: go test -tags=integration ./business/AIAgent/ -run 'TestARegressionNudgeReachesItsOwner' -v

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/AIAgent"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestARegressionNudgeReachesItsOwner(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	owner := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'owner@example.test', 'owner', 'owner', NOW(), NOW())`, owner); err != nil {
		t.Fatal(err)
	}

	// The eval watcher measured her agent at 3 of 10, down from 90%.
	agent := &model.AiAgent{Id: uuid.New(), Name: "Release notes", CreatedBy: owner}
	notifyRegression(ctx, agent, 0.9, 3, 10)

	var kind, source, status string
	if err := env.PG.QueryRow(`SELECT kind, source_type, status FROM workspace_nudges WHERE user_id = $1 AND dedup_key = $2`,
		owner, "agent_regression:"+agent.Id.String()).Scan(&kind, &source, &status); err != nil {
		t.Fatalf("the owner's regression nudge: %v; want it written, open", err)
	}
	if kind != "agent_regression" || source != "agent" || status != "open" {
		t.Errorf("the regression nudge is kind %q, source %q, %s; want agent_regression, agent, open", kind, source, status)
	}
}
