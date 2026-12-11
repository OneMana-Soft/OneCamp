package business

import (
	"context"
	"errors"
	"strings"
	"testing"

	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
)

// V-1286: a project rule may name only people in its project, in a condition
// (prepareProjectRule) or an action (checkTaskActionsIn). Someone who isn't
// in it is refused in today's words (errRuleNamesOutsider, a 400). A
// membership read that failed is ours: it still refuses (nothing is saved),
// in the same words, but is not that refusal, so the rules form answers it
// 500; its cause is logged at the check, never answered (the action's twin
// answered the graph's own text before).
func TestARuleNamingSomeoneOutsideItsProjectIsRefusedAndAFailedReadIsOurs(t *testing.T) {
	prev := memberOf
	t.Cleanup(func() { memberOf = prev })
	project, person := uuid.New(), uuid.NewString()
	inCondition := func() error {
		_, err := prepareProjectRule(context.Background(), project, &WorkflowInput{
			Name: "Rule", TriggerType: workflowModel.TriggerTaskCreated,
			Conditions: Conditions{Items: []Condition{{Field: "assignee", Op: "is", Value: person}}},
			Actions:    []WorkflowAction{{Type: ActionComment, Text: "Looked at."}},
		})
		return err
	}
	inAction := func() error {
		return checkTaskActionsIn(context.Background(), project.String(),
			[]WorkflowAction{{Type: ActionAssign, Assign: AssignPerson, UserIDs: []string{person}}})
	}
	const words = "everyone a rule names must be in the project"
	unreachable := errors.New("rpc error: code = Unavailable desc = dgraph-alpha:9080")

	for _, c := range []struct {
		name string
		save func() error
	}{{"a condition", inCondition}, {"an action", inAction}} {
		memberOf = func(context.Context, string, string) (bool, error) { return true, nil }
		if err := c.save(); err != nil {
			t.Errorf("%s naming someone in the project: %v", c.name, err)
		}

		memberOf = func(context.Context, string, string) (bool, error) { return false, nil }
		if err := c.save(); !errors.Is(err, errRuleNamesOutsider) || err.Error() != words {
			t.Errorf("%s naming someone outside: %v, want the refusal %q", c.name, err, words)
		}

		memberOf = func(context.Context, string, string) (bool, error) { return false, unreachable }
		logs := captureErrorLogs(t)
		err := c.save()
		switch {
		case err == nil:
			t.Errorf("%s: saved on a read that failed", c.name)
		case errors.Is(err, errRuleNamesOutsider):
			t.Errorf("%s: a failed read answered as the refusal, want a failure the form answers 500", c.name)
		case err.Error() != words:
			t.Errorf("%s: the form would read %q, want %q", c.name, err.Error(), words)
		}
		if line := logs.String(); !strings.Contains(line, "dgraph-alpha") || !strings.Contains(line, "rule people") {
			t.Errorf("%s: the cause isn't logged at the check: %q", c.name, line)
		}
	}
}
