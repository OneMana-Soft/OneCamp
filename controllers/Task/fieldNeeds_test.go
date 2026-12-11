package controller

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"sort"
	"strings"
	"testing"
)

// Each handler that changes one part of a task asks that part's need, so a
// project's field rule holds there (asana-14): no field handler is left on
// NeedEditTask, which no field rule narrows.
func TestHandlersAskTheirGroup(t *testing.T) {
	want := map[string]string{
		"UpdateTaskName": "NeedSetContent", "UpdateTaskDesc": "NeedSetContent",
		"AddAttachmentsToTask": "NeedSetContent", "RemoveAttachmentFromTask": "NeedSetContent",
		"UpdateTaskPriority": "NeedSetPlan", "UpdateTaskLabel": "NeedSetPlan", "UpdateTaskEstimate": "NeedSetPlan", "UpdateTaskPoints": "NeedSetPlan",
		"UpdateTaskDueDate": "NeedSetDates", "UpdateTaskStatus": "NeedSetStatus",
	}
	asksTheirGroup(t, "taskController.go", want)
	// The cycle is planning too, in its own handler.
	asksTheirGroup(t, "../Cycle/cycleController.go", map[string]string{"SetTaskCycle": "NeedSetPlan"})
	// So are its milestone and its releases (the release door is the cycle's
	// kin).
	asksTheirGroup(t, "../Milestone/milestoneController.go", map[string]string{"SetTaskMilestone": "NeedSetPlan"})
	asksTheirGroup(t, "../Release/releaseController.go", map[string]string{"SetTaskReleases": "NeedSetPlan"})
	// A repeat is its dates, and still a change to the task: the door asks
	// both, so the dates rule binds it and no one who may not change the
	// task (a commenter who is its assignee) sets one, as on LIVE.
	if got := needsIn(t, "taskRecurrenceController.go")["SetTaskRecurrence"]; strings.Join(got, " ") != "NeedEditTask NeedSetDates" {
		t.Errorf("SetTaskRecurrence asks %v, want NeedEditTask and NeedSetDates", got)
	}
}

// asksTheirGroup checks each handler named in want, in file, asks its group's
// need and never NeedEditTask.
func asksTheirGroup(t *testing.T, file string, want map[string]string) {
	t.Helper()
	asked := needsIn(t, file)
	for name, need := range want {
		got, ok := asked[name]
		if !ok {
			t.Errorf("%s: no handler %s", file, name)
			continue
		}
		if !slices.Contains(got, need) || slices.Contains(got, "NeedEditTask") {
			t.Errorf("%s asks %v, want %s and never NeedEditTask", name, got, need)
		}
	}
}

// needsIn is the needs each handler in file names, sorted, by its name.
func needsIn(t *testing.T, file string) map[string][]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		asked := map[string]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Need") {
				asked[sel.Sel.Name] = true
			}
			return true
		})
		got := []string{}
		for n := range asked {
			got = append(got, n)
		}
		sort.Strings(got)
		out[fn.Name.Name] = got
	}
	return out
}
