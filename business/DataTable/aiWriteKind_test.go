package business

import (
	"context"
	"testing"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	"github.com/akashc777/OneCamp/helpers"
	ai "github.com/akashc777/OneCamp/services/AI"
)

// How a write the AI makes is recorded (claude-sheets-02): from the context
// alone. OneCamp's AI in the app for the person who asked is "ai"; a token's
// call (MCP, the API), an agent's run, and a run someone asked an agent for
// are an agent's.
func TestAIWriteKind(t *testing.T) {
	bg := context.Background()
	for _, c := range []struct {
		name string
		ctx  context.Context
		want rowLedger.ActorKind
	}{
		{"an answer's action in the app", bg, rowLedger.ActorAI},
		{"a token's call (MCP, the API)", helpers.WithActsThroughToken(bg), rowLedger.ActorAgent},
		{"an agent's run a timer started", auditBusiness.WithInitiator(bg, auditBusiness.InitiatorSchedule), rowLedger.ActorAgent},
		{"an agent's run a person started", auditBusiness.WithInitiator(bg, auditBusiness.InitiatorPerson), rowLedger.ActorAgent},
		{"a run someone asked an agent for", ai.WithRunRequester(bg, "asker", "sponsor"), rowLedger.ActorAgent},
	} {
		if got := AIWriteKind(c.ctx); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The AI's own kind keeps the rules an agent's write had before it had one:
// its new rows give every required field, the audit log says an agent acted,
// and a table marks what it changed.
func TestAIKindKeepsAgentRules(t *testing.T) {
	a := Actor{Kind: rowLedger.ActorAI}
	if !completeWrite(a) {
		t.Error("the AI's new rows may leave required fields out")
	}
	if got := auditKind(a); got != auditBusiness.ActorAgent {
		t.Errorf("the audit log records the AI as %q, want %q", got, auditBusiness.ActorAgent)
	}
	marked := map[rowLedger.ActorKind]bool{}
	for _, k := range rowLedger.MarkedKinds {
		marked[k] = true
	}
	for _, k := range []rowLedger.ActorKind{rowLedger.ActorAI, rowLedger.ActorAgent, rowLedger.ActorAutomation} {
		if !marked[k] {
			t.Errorf("%q isn't marked", k)
		}
	}
	for _, k := range []rowLedger.ActorKind{rowLedger.ActorPerson, rowLedger.ActorImport, rowLedger.ActorAPI, rowLedger.ActorForm, rowLedger.ActorSystem} {
		if marked[k] {
			t.Errorf("%q is marked: a person's own doing isn't", k)
		}
	}
}
