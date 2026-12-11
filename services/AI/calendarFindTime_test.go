package ai

import (
	"strings"
	"testing"
)

// calendar_find_time suggests and never makes: it is read-only, beside
// calendar_list_events, and says the event is made by calendar_create_event
// once the user confirms. It is offered when someone asks when a group can
// meet, and for moving a meeting some guests can't make.
func TestCalendarFindTimeIsAReadOnlyCalendarTool(t *testing.T) {
	if !IsReadOnlyTool("calendar_find_time") {
		t.Fatal("calendar_find_time isn't read-only")
	}
	var def *ToolDef
	for i := range ToolRegistry {
		if ToolRegistry[i].Name == "calendar_find_time" {
			def = &ToolRegistry[i]
		}
	}
	if def == nil {
		t.Fatal("calendar_find_time isn't registered")
	}
	if def.ExternalEffect {
		t.Error("calendar_find_time writes nothing: it has no external effect")
	}
	for _, says := range []string{"calendar_create_event", "confirm", "guests"} {
		if !strings.Contains(def.Description, says) {
			t.Errorf("description doesn't say %q: %s", says, def.Description)
		}
	}
	params := map[string]bool{}
	for _, p := range def.Parameters {
		params[p.Name] = p.Required
	}
	for name, required := range map[string]bool{"participants": true, "duration_minutes": true, "from": false, "to": false, "days": false} {
		if got, ok := params[name]; !ok || got != required {
			t.Errorf("parameter %s: present %v required %v, want required %v", name, ok, got, required)
		}
	}
	for _, q := range []string{"when can Maya and Jonas meet", "find a time for me and Ana next week", "is the team free on Thursday"} {
		if !ShouldIncludeTools(q) {
			t.Errorf("%q: no tools offered", q)
		}
		tools := selectToolsForQuery(q)
		if !hasTool(tools, "calendar_find_time") || !hasTool(tools, "calendar_create_event") {
			t.Errorf("%q: offered %v, want calendar_find_time and calendar_create_event", q, toolNames(tools))
		}
		if len(tools) >= len(ToolRegistry) {
			t.Errorf("%q: the whole catalogue, not the calendar group", q)
		}
	}
}

// calendarGroupTools is the calendar group's tools, as toolGroups has them.
func calendarGroupTools(t *testing.T) map[string]bool {
	t.Helper()
	for _, g := range toolGroups {
		for _, name := range g.tools {
			if name == "calendar_find_time" {
				out := map[string]bool{}
				for _, n := range g.tools {
					out[n] = true
				}
				return out
			}
		}
	}
	t.Fatal("no tool group offers calendar_find_time")
	return nil
}

// Group routing is exclusive, so a bare "free" or "when can" would send a
// question about something else only the calendar tools. One case per
// phrase.
func TestAFreeOrWhenCanQuestionIsntOnlyACalendarOne(t *testing.T) {
	calendar := calendarGroupTools(t)
	for _, q := range []string{
		"What does the free plan include?",
		"When can we ship Atlas?",
	} {
		t.Run(q, func(t *testing.T) {
			tools := selectToolsForQuery(q)
			for _, tool := range tools {
				if !calendar[tool.Name] {
					return
				}
			}
			t.Errorf("%q: offered only the calendar tools %v", q, toolNames(tools))
		})
	}
}

// A question about when people can meet still finds the calendar tools.
func TestWhenCanPeopleMeetOffersFindTime(t *testing.T) {
	q := "When can Maya and Jonas meet?"
	if !ShouldIncludeTools(q) {
		t.Fatalf("%q: no tools offered", q)
	}
	if tools := selectToolsForQuery(q); !hasTool(tools, "calendar_find_time") || len(tools) >= len(ToolRegistry) {
		t.Errorf("%q: offered %v, want the calendar group with calendar_find_time", q, toolNames(tools))
	}
}
