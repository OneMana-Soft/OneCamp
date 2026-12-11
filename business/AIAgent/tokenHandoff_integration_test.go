//go:build integration

package business

import (
	"context"
	"testing"
	"time"

	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	model "github.com/akashc777/OneCamp/models/postgres/AIAgent"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// A task given to an AI teammate through an API token is work a token asked
// for, so the teammate's run is held to a member's powers (askedForJob). In
// one process the listener hears the request's own context and keeps that;
// on a server split into an api and workers (SERVICE_ROLE=api) the event
// crossed to a worker without the token's mark, and the work was queued as
// if a member had asked for it in the app, with their admin powers
// (HANDOFF-MARK, CR 4888). Against real Redis and Postgres: the api hands the
// event over, a worker's listener queues the work, and the job keeps "asked
// through a token"; a task given in the app keeps nothing of the kind.
//
// The worker's listener is HandOffAssignment past its lookup of the
// assignee (AgentForBotPrincipal, which needs the AI service and the graph):
// queueTaskWork, where the token's mark is read.
//
// Run: go test -tags=integration ./business/AIAgent/ -run TestATaskGivenThroughATokenIsHeldToAMemberOnTheWorkers -v
func TestATaskGivenThroughATokenIsHeldToAMemberOnTheWorkers(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)

	sponsor, owner := uuid.New(), uuid.New()
	for _, u := range []uuid.UUID{sponsor, owner} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id) VALUES ($1, $2)`, u, u.String()[:8]+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}
	agent := &model.AiAgent{Id: uuid.New(), Name: "Triage Bot", CreatedBy: sponsor, IsActive: true}
	if _, err := env.PG.Exec(`INSERT INTO ai_agents (id, name, created_by, trigger_type, dm_able, ambient)
		VALUES ($1, $2, $3, 'mention', true, false)`, agent.Id, agent.Name, sponsor); err != nil {
		t.Fatal(err)
	}

	marker := uuid.NewString()
	queued := make(chan uuid.UUID, 4)
	// The worker's listener: an agent's assignment sees restricted tasks too,
	// as handleTaskAssignedForAgent does.
	webhookBusiness.RegisterEventListenerSeeingRestricted(func(c context.Context, kind string, data map[string]interface{}) {
		if kind != "task.assigned" || data["marker"] != marker {
			return
		}
		task, _ := data["task_id"].(string)
		id, _, err := queueTaskWork(c, agent, task, synthAssignmentPrompt(data), &owner)
		if err != nil {
			t.Errorf("queue the work: %v", err)
			return
		}
		queued <- id
	})

	undo := webhookBusiness.HandEventsToWorkers()
	defer undo()
	drainCtx, stopDrain := context.WithCancel(ctx)
	defer stopDrain()
	webhookBusiness.StartEventDrain(drainCtx)

	// assign gives a new task to the teammate through ctx, and returns the
	// job a worker queued for it.
	assign := func(t *testing.T, ctx context.Context) *model.AgentTask {
		t.Helper()
		webhookBusiness.DispatchEvent(ctx, "task.assigned", map[string]interface{}{
			"marker": marker, "task_id": uuid.NewString(), "name": "Fix the crash",
			"assignee_id": uuid.NewString(), "assigned_by": owner.String(),
		})
		select {
		case id := <-queued:
			job, err := model.GetAgentTaskByID(ctx, id)
			if err != nil || job == nil {
				t.Fatalf("read job %s: %v", id, err)
			}
			return job
		case <-time.After(30 * time.Second):
			t.Fatal("no worker queued the teammate's work")
		}
		return nil
	}

	t.Run("a task given through a token is held to a member", func(t *testing.T) {
		// What the API token middleware puts on a token's request.
		viaToken := context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString())
		job := assign(t, viaToken)
		if !DecodeSurface(job.Surface).AskedThroughToken {
			t.Errorf("the job a token's assignment queued on a worker forgot the token (surface %q), so its run keeps its asker's admin powers", job.Surface)
		}
		if !helpers.ActsThroughToken(askedForJob(context.Background(), job)) {
			t.Error("the worker runs the token's job with more than a member's powers")
		}
	})

	t.Run("a task given in the app is not", func(t *testing.T) {
		job := assign(t, ctx)
		if DecodeSurface(job.Surface).AskedThroughToken || helpers.ActsThroughToken(askedForJob(context.Background(), job)) {
			t.Errorf("an assignment made in the app was taken for a token's (surface %q)", job.Surface)
		}
	})
}
