package business

import (
	"strings"
	"testing"
)

// calendarTriggerNote is what a calendar trigger has to do before it is added
// (V-1696). Workflow's half of this tripwire says the same
// (business/Workflow calendarTripwire_test.go).
const calendarTriggerNote = "a calendar trigger must mint a per-change dispatch id (DispatchDurable), " +
	"keep the outgoing data.event_id, and let listeners get the dispatch id through withTheEventID; " +
	"see V-1696 in verify-findings"

// TestNoAgentRunsOnACalendarChangeYet is the AI agents' half of Workflow's
// TestNoWorkflowRunsOnACalendarChangeYet (V-1696). A calendar event's dispatch
// carries the calendar event's own id as its "event_id" (business/Calendar
// webhooks.go), the same on every change to it, where the rules engine reads
// "event_id" as the one change's (business/Workflow eventKey). Agents read
// no "event_id" now, and no agent can be bound to a calendar
// kind today: agentEvents, the events an agent runs on, has no "event.*" one.
// The day one is added, this fails and says what has to come first.
func TestNoAgentRunsOnACalendarChangeYet(t *testing.T) {
	if len(agentEvents) == 0 {
		t.Fatal("agentEvents is empty; this test has gone stale")
	}
	for ev := range agentEvents {
		if strings.HasPrefix(ev, "event.") {
			t.Errorf("an agent can be bound to the calendar kind %q: %s", ev, calendarTriggerNote)
		}
	}
}
