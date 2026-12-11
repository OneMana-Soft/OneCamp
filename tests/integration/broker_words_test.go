//go:build integration
// +build integration

package integration

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"strconv"
	"testing"
)

// brokerWords are what a line about the broker says: its protocol, its
// client library, its name, its refusal.
var brokerWords = regexp.MustCompile(`(?i)mqtt|paho|broker|not connected`)

// TestNoTestFiltersTheLogByTheBrokersWords: a test that reads the server's
// log (errorLines, or a logger of its own in helpers.Logger) reads all of it.
// A stubbed broker says nothing there (TestAStubbedBrokerTakesEveryPublish),
// so a line about the broker is the code under test's, and a match on the
// broker's words in such a test is a filter that hides it: one dropped every
// line with "mqtt" in it, the stub's refusals and a writer's own errors alike.
// It reads this directory's test files only (testFiles), not the integration
// tests beside other packages. A test of the refusal itself, when one is
// written, adds an allowance (test func -> why) that the scan skips.
func TestNoTestFiltersTheLogByTheBrokersWords(t *testing.T) {
	fset, files := testFiles(t)
	var found []string
	for _, f := range files {
		if !readsTheLog(f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			se, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := se.X.(*ast.Ident)
			if !ok || (pkg.Name != "strings" && pkg.Name != "bytes" && pkg.Name != "regexp") {
				return true
			}
			for _, a := range call.Args {
				lit, ok := a.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				if s, err := strconv.Unquote(lit.Value); err == nil && brokerWords.MatchString(s) {
					found = append(found, fmt.Sprintf("%s: %s.%s(…, %s)", fset.Position(call.Pos()), pkg.Name, se.Sel.Name, lit.Value))
				}
			}
			return true
		})
	}
	if len(found) > 0 {
		t.Errorf("tests that read the log match it against the broker's words, hiding what the code under test logged about the broker (a stubbed broker logs nothing):\n%v", found)
	}
}

// readsTheLog is whether a test file reads the server's log: it keeps the
// error lines (errorLines) or puts a logger of its own in helpers.Logger.
func readsTheLog(f *ast.File) bool {
	reads := false
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if id, ok := x.Type.(*ast.Ident); ok && id.Name == "errorLines" {
				reads = true
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if se, ok := l.(*ast.SelectorExpr); ok && se.Sel.Name == "Logger" {
					if id, ok := se.X.(*ast.Ident); ok && id.Name == "helpers" {
						reads = true
					}
				}
			}
		}
		return !reads
	})
	return reads
}
