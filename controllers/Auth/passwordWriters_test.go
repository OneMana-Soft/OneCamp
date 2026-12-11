package controllers

// Every function that writes a password signs the account out in the same
// function (business.SetNewPassword's signOut, or an End*Sessions call), and
// no error from a reset link or a sign-out is dropped. Read from the source,
// across the module, so a writer added anywhere is held to it.

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// passwordWritersThatSignNoOneOut write a password without ending sessions,
// each with the reason.
var passwordWritersThatSignNoOneOut = map[string]string{
	"controllers/Auth.SetPassword": "adds a first password to an account that has none: no credential is replaced, so no session becomes stale",
}

// signOutCalls end sessions.
var signOutCalls = map[string]bool{
	"signOut": true, "EndAllSessions": true, "EndOtherSessions": true,
	"endAllSessions": true, "endOtherSessions": true,
}

// errorKeptCalls return an error that must be read: the reset link's
// models and their seams, the sign-outs, and the password changes.
var errorKeptCalls = map[string]bool{
	"validResetToken": true, "mintResetToken": true,
	"SetNewPassword": true, "ResetPasswordWithLink": true,
}

// moduleFuncs parses every non-test Go file of the module that names one of
// words and returns its functions, keyed "<dir>.<name>".
func moduleFuncs(t *testing.T, words ...string) map[string]*ast.FuncDecl {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	funcs := map[string]*ast.FuncDecl{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		named := false
		for _, w := range words {
			named = named || bytes.Contains(src, []byte(w))
		}
		if !named {
			return nil
		}
		f, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		dir, _ := filepath.Rel(root, filepath.Dir(path))
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs[filepath.ToSlash(dir)+"."+fn.Name.Name] = fn
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return funcs
}

// calledName is the name a call calls: f(...) or x.f(...).
func calledName(call *ast.CallExpr) (pkg, name string) {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return "", fun.Name
	case *ast.SelectorExpr:
		if x, ok := fun.X.(*ast.Ident); ok {
			return x.Name, fun.Sel.Name
		}
		return "", fun.Sel.Name
	}
	return "", ""
}

func TestEveryPasswordWriteSignsTheAccountOut(t *testing.T) {
	writers := 0
	for name, fn := range moduleFuncs(t, "UpdatePasswordByUserID(") {
		writes, signsOut := false, false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				_, called := calledName(call)
				writes = writes || called == "UpdatePasswordByUserID"
				signsOut = signsOut || signOutCalls[called]
			}
			return true
		})
		if !writes {
			continue
		}
		writers++
		if why, named := passwordWritersThatSignNoOneOut[name]; named {
			if why == "" {
				t.Errorf("%s writes a password without signing anyone out and gives no reason", name)
			}
			continue
		}
		if !signsOut {
			t.Errorf("%s writes a password and doesn't sign the account out: write it with business.SetNewPassword", name)
		}
	}
	// SetNewPassword and SetPassword: fewer means the scan has gone blind.
	if writers < 2 {
		t.Errorf("found %d functions that write a password, want at least 2", writers)
	}
}

func TestNoResetLinkOrSignOutErrorIsDropped(t *testing.T) {
	watched := func(call *ast.CallExpr) bool {
		pkg, name := calledName(call)
		return pkg == "passwordResetModels" || signOutCalls[name] || errorKeptCalls[name]
	}
	checked := 0
	for name, fn := range moduleFuncs(t, "passwordResetModels.", "Sessions(", "signOut(", "validResetToken(", "mintResetToken(", "SetNewPassword(", "ResetPasswordWithLink(") {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			var dropped *ast.CallExpr
			switch s := n.(type) {
			case *ast.ExprStmt:
				if call, ok := s.X.(*ast.CallExpr); ok && watched(call) {
					dropped = call
				}
			case *ast.GoStmt:
				if watched(s.Call) {
					dropped = s.Call
				}
			case *ast.DeferStmt:
				if watched(s.Call) {
					dropped = s.Call
				}
			case *ast.AssignStmt:
				if call, ok := soleCall(s.Rhs); ok && watched(call) {
					checked++
					if blank(s.Lhs[len(s.Lhs)-1]) {
						dropped = call
					}
				}
			case *ast.ValueSpec:
				if call, ok := soleCall(s.Values); ok && watched(call) {
					checked++
					if blank(s.Names[len(s.Names)-1]) {
						dropped = call
					}
				}
			}
			if dropped != nil {
				_, called := calledName(dropped)
				t.Errorf("%s drops the error %s returns", name, called)
			}
			return true
		})
	}
	// The reset, the change, the SSO path, the forgotten-password mail and
	// the link check, at the least: fewer means the scan has gone blind.
	if checked < 6 {
		t.Errorf("checked %d calls, want at least 6", checked)
	}
}

func soleCall(exprs []ast.Expr) (*ast.CallExpr, bool) {
	if len(exprs) != 1 {
		return nil, false
	}
	call, ok := exprs[0].(*ast.CallExpr)
	return call, ok
}

func blank(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "_"
}
