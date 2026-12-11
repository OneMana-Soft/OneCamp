package business

// Guard: a rule hears every event as its maker (asItsMaker). Whatever the
// writer's request carried (their session, an API token's mark, its id and
// agent, an agent's write, a second person, anything else) never reaches the
// reads and writes a rule makes; only the trace does, and the action the
// event is one of (helpers.WithOrigin), an id that carries no rights, so what
// the rule runs of one bulk change tell is told together (business/Task
// urgent.go).

import (
	"context"
	"encoding/json"
	"testing"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	taskWriter "github.com/akashc777/OneCamp/business/TaskWriter"
	"github.com/akashc777/OneCamp/helpers"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

// writersKey stands for anything else the writer's request carries.
type writersKey struct{}

// writersAction is the action the writer's change is one of.
const writersAction = "the writer's bulk change"

// writersContext is the context a write through an API token dispatches its
// event on: the writer's session, the token's mark, its id and agent, an
// agent's write, a second person, a value of the request's own, the action
// it is one of, and the request's trace.
func writersContext() (context.Context, trace.SpanContext) {
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1, 2, 3}, SpanID: trace.SpanID{4, 5}, TraceFlags: trace.FlagsSampled})
	ctx := trace.ContextWithSpanContext(context.Background(), sc)
	ctx = context.WithValue(ctx, helpers.UserInfoContextKey, userModels.UserInfo{})
	ctx = helpers.WithOrigin(ctx, writersAction)
	ctx = helpers.WithActsThroughToken(ctx)
	ctx = context.WithValue(ctx, helpers.ApiTokenIDContextKey, uuid.NewString())
	ctx = context.WithValue(ctx, helpers.ApiAgentIDContextKey, uuid.NewString())
	ctx = helpers.WithAgentWrite(ctx)
	ctx = dataTableBusiness.AlsoFor(ctx, dataTableBusiness.Actor{UserID: uuid.New()})
	ctx = context.WithValue(ctx, writersKey{}, "the writer's")
	return ctx, sc
}

// asTheMaker fails t when ctx carries anything of the writer's but the trace
// and the action, or has lost either.
func asTheMaker(t *testing.T, where string, ctx context.Context, sc trace.SpanContext) {
	t.Helper()
	if ctx.Value(helpers.UserInfoContextKey) != nil || helpers.ActsThroughToken(ctx) || helpers.GetApiTokenID(ctx) != "" ||
		helpers.GetApiAgentID(ctx) != "" || helpers.IsAgentWrite(ctx) || ctx.Value(writersKey{}) != nil {
		t.Errorf("%s heard the writer's request", where)
	}
	if got := trace.SpanContextFromContext(ctx); !got.Equal(sc) {
		t.Errorf("%s lost the trace: %v", where, got)
	}
	if got, _ := helpers.OriginOf(ctx); got != writersAction {
		t.Errorf("%s lost the action it is one of: %q", where, got)
	}
}

// A table's rule hears a row written through an API token as its maker:
// its reads and its write carry nothing of the writer's but the trace.
func TestATableRuleNeverHearsTheWritersRequest(t *testing.T) {
	w := newRowWorld(t)
	ctx, sc := writersContext()
	var heard []context.Context
	actor, read, patch := tableActor, rowAs, patchRow
	tableActor = func(ctx context.Context, owner uuid.UUID, kind rowLedger.ActorKind) (dataTableBusiness.Actor, error) {
		heard = append(heard, ctx)
		return actor(ctx, owner, kind)
	}
	rowAs = func(ctx context.Context, table, row uuid.UUID, a dataTableBusiness.Actor) (*dataTableModel.Row, string, error) {
		heard = append(heard, ctx)
		return read(ctx, table, row, a)
	}
	patchRow = func(ctx context.Context, table, row uuid.UUID, values map[string]interface{}, a dataTableBusiness.Actor) (*dataTableBusiness.Written, error) {
		heard = append(heard, ctx)
		return patch(ctx, table, row, values, a)
	}
	w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("New"), nil)
	made := w.row(nil)
	data, _ := json.Marshal(map[string]interface{}{"table_id": w.table, "change_set_id": "cs1", "source": "api", "created_row_ids": []string{made}})
	var wire map[string]interface{}
	_ = json.Unmarshal(data, &wire)

	handleEvent(ctx, rowsChangedEvent, wire)

	if len(heard) != 3 || len(w.writes) != 1 {
		t.Fatalf("heard %d, writes %v", len(heard), w.writes)
	}
	for i, c := range heard {
		asTheMaker(t, []string{"the maker's read", "the row's read", "the rule's write"}[i], c, sc)
	}
	if !helpers.IsWorkflowGenerated(heard[2]) {
		t.Error("the rule's write isn't marked as the rule's")
	}
}

// A project's rule hears a task an API token made as its owner, the same.
func TestAProjectRuleNeverHearsTheWritersRequest(t *testing.T) {
	f := newStore(t)
	ctx, sc := writersContext()
	var heard []context.Context
	actor, apply := loadActor, applyOps
	loadActor = func(ctx context.Context, id string) (*userModels.UserInfo, error) {
		heard = append(heard, ctx)
		return actor(ctx, id)
	}
	applyOps = func(ctx context.Context, who *userModels.UserInfo, task uuid.UUID, ops []taskWriter.Op) error {
		heard = append(heard, ctx)
		return apply(ctx, who, task, ops)
	}
	r := rule(Conditions{}, []WorkflowAction{{Type: ActionSetPriority, Priority: "high"}}, nil)
	r.projectID = f.task.Project.Uuid
	regMu.Lock()
	old := byTrigger
	byTrigger = map[string][]*compiledWorkflow{workflowModel.TriggerTaskCreated: {r}}
	regMu.Unlock()
	t.Cleanup(func() { regMu.Lock(); byTrigger = old; regMu.Unlock() })

	handleEvent(ctx, "task.created", map[string]interface{}{
		"event_id": uuid.NewString(), "task_id": f.task.Uuid, "project_id": f.task.Project.Uuid, "created_by": uuid.NewString(),
	})

	if len(heard) != 2 || len(f.ops) != 1 {
		t.Fatalf("heard %d, ops %v", len(heard), f.ops)
	}
	asTheMaker(t, "the owner's read", heard[0], sc)
	asTheMaker(t, "the rule's write", heard[1], sc)
}
