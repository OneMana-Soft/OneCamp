package controller

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The move preview (GET /task/{task_uuid}/impact, TaskImpact) answers as the
// move does (P1-AW, CR-581 NB-1): it asks the need planMove asks of the task
// being moved, so whoever may move a task (its commenter assignee among them,
// P1-A) may first see what the move would push along. The tasks it pushes keep
// their own need (business/WorkAccess TestVerdictsAreTheTaskRule). What each
// asker gets is pinned end to end by TestP1AWTheAssigneePreviewsHerOwnMove.
func TestTheMovePreviewAsksWhatTheMoveAsks(t *testing.T) {
	move := needsAsked(t, "../../business/Task/taskDependency.go", "planMove", ".CheckTaskOn", 1)
	preview := needsAsked(t, "criticalPathController.go", "TaskImpact", "projectaccess.AllowTask", 3)
	if len(move) != 1 || len(preview) != 1 {
		t.Fatalf("planMove asks %v of the moved task and TaskImpact asks %v: want one need each", move, preview)
	}
	if preview[0] != move[0] {
		t.Errorf("TaskImpact asks %s, the move it previews asks %s", preview[0], move[0])
	}
}

// needsAsked is the need (argument i, needOf) of each call in fn of file that
// callName names call, or, for call ".Method", a method of that name on any value.
func needsAsked(t *testing.T, file, fn, call string, i int) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var needs []string
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn && fd.Body != nil {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, isSel := c.Fun.(*ast.SelectorExpr)
				if callName(c) == call || (isSel && "."+sel.Sel.Name == call) {
					needs = append(needs, needOf(c, i))
				}
				return true
			})
		}
	}
	return needs
}
