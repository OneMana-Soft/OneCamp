package business

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
)

// calendarTriggerNote is what a calendar trigger has to do before it is added
// (V-1696). The AI agents' half of this tripwire says the same
// (business/AIAgent calendarTripwire_test.go).
const calendarTriggerNote = "a calendar trigger must mint a per-change dispatch id (DispatchDurable), " +
	"keep the outgoing data.event_id, and let listeners get the dispatch id through withTheEventID; " +
	"see V-1696 in verify-findings"

// TestNoWorkflowRunsOnACalendarChangeYet is a tripwire (V-1696). A calendar
// event's dispatch carries the calendar event's own id as its "event_id"
// (business/Calendar webhooks.go), the same on every change to it, and a run
// is one run per "event_id" (eventKey): a workflow on calendar changes would
// run on an event's first change and skip every later one. None can be made
// today: no trigger type takes a kind the Calendar sink dispatches, and
// handleEvent hears no "event.*" kind. The day one is added, this fails and
// says what has to come first.
//
// handleEvent has no list to ask and no seam to watch, so its switch is read
// from the source, each case's value read from its constant; a case this
// can't read fails as stale rather than passing.
func TestNoWorkflowRunsOnACalendarChangeYet(t *testing.T) {
	kinds := calendarSinkKinds(t)
	if len(kinds) == 0 {
		t.Fatal("read no kinds from the Calendar sink's webhookKinds; this test has gone stale")
	}
	for _, k := range kinds {
		if !strings.HasPrefix(k, "event.") {
			t.Fatalf("the Calendar sink dispatches %q, which isn't event.*; this test has gone stale", k)
		}
		if workflowModel.ValidTriggerType(k) {
			t.Errorf("ValidTriggerType takes the calendar kind %q: %s", k, calendarTriggerNote)
		}
	}
	handled := handledEventTypes(t)
	if len(handled) == 0 {
		t.Fatal("read no cases from handleEvent's switch; this test has gone stale")
	}
	for _, k := range handled {
		if strings.HasPrefix(k, "event.") {
			t.Errorf("handleEvent runs workflows on the calendar kind %q: %s", k, calendarTriggerNote)
		}
	}
}

// calendarSinkKinds is the keys of the Calendar sink's webhookKinds, the kinds
// it dispatches (business/Calendar webhooks.go), read from the source.
func calendarSinkKinds(t *testing.T) []string {
	t.Helper()
	const path = "../Calendar/webhooks.go"
	f := parseGo(t, path)
	var kinds []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			if len(v.Names) != 1 || v.Names[0].Name != "webhookKinds" || len(v.Values) != 1 {
				continue
			}
			lit, ok := v.Values[0].(*ast.CompositeLit)
			if !ok {
				t.Fatalf("webhookKinds in %s isn't a literal; this test has gone stale", path)
			}
			for _, e := range lit.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					t.Fatalf("webhookKinds in %s has an entry that isn't key: value; this test has gone stale", path)
				}
				kinds = append(kinds, constValue(t, f, filepath.Dir(path), kv.Key))
			}
		}
	}
	return kinds
}

// handledEventTypes is every case of handleEvent's switch, by value.
func handledEventTypes(t *testing.T) []string {
	t.Helper()
	f := parseGo(t, "workflowBusiness.go")
	var types []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "handleEvent" || fn.Recv != nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CaseClause); ok {
				for _, e := range c.List {
					types = append(types, constValue(t, f, ".", e))
				}
			}
			return true
		})
	}
	return types
}

// constValue is the string e names in f, a file of the package in dir: a
// string literal, or a constant of that package or of one it imports from
// this module, set to a string literal. Anything else fails as stale.
func constValue(t *testing.T, f *ast.File, dir string, e ast.Expr) string {
	t.Helper()
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			if err == nil {
				return s
			}
		}
	case *ast.Ident:
		return constIn(t, dir, x.Name)
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			return constIn(t, importedDir(t, f, dir, pkg.Name), x.Sel.Name)
		}
	}
	t.Fatalf("can't read the case %T at %s as a string; this test has gone stale", e, dir)
	return ""
}

// moduleRoot is this module's root, from this package (business/Workflow).
const moduleRoot = "../.."

// importedDir is the directory of the package f, in dir, imports as name: one
// of this module's.
func importedDir(t *testing.T, f *ast.File, dir, name string) string {
	t.Helper()
	root := moduleRoot
	mod := modulePath(t, root)
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		rel, ok := strings.CutPrefix(p, mod+"/")
		if !ok {
			continue
		}
		d := filepath.Join(root, filepath.FromSlash(rel))
		if imp.Name != nil {
			if imp.Name.Name == name {
				return d
			}
			continue
		}
		if packageName(t, d) == name {
			return d
		}
	}
	t.Fatalf("can't find this module's package %s imports as %s; this test has gone stale", dir, name)
	return ""
}

// constIn is the string literal the constant name is set to in dir's package.
func constIn(t *testing.T, dir, name string) string {
	t.Helper()
	for _, path := range goFiles(t, dir) {
		for _, d := range parseGo(t, path).Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				for i, n := range v.Names {
					if n.Name != name || i >= len(v.Values) {
						continue
					}
					if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							return s
						}
					}
				}
			}
		}
	}
	t.Fatalf("can't read the constant %s in %s as a string literal; this test has gone stale", name, dir)
	return ""
}

func packageName(t *testing.T, dir string) string {
	t.Helper()
	files := goFiles(t, dir)
	if len(files) == 0 {
		return ""
	}
	f, err := parser.ParseFile(token.NewFileSet(), files[0], nil, parser.PackageClauseOnly)
	if err != nil {
		t.Fatal(err)
	}
	return f.Name.Name
}

func modulePath(t *testing.T, root string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(m)
		}
	}
	t.Fatal("go.mod names no module; this test has gone stale")
	return ""
}

// goFiles is dir's package files, its tests left out.
func goFiles(t *testing.T, dir string) []string {
	t.Helper()
	all, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range all {
		if !strings.HasSuffix(p, "_test.go") {
			out = append(out, p)
		}
	}
	return out
}

func parseGo(t *testing.T, path string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
