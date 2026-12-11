//go:build integration
// +build integration

package integration_test

// Every SQL statement the server writes out whole must be one Postgres can
// prepare without being told its parameters' types (V-705). Postgres types a
// parameter from where it first meets it; one first met where nothing types it
// ($4 IS NULL, CASE WHEN $4 IS NULL ... ELSE $4, jsonb_build_object('k', $1))
// fails at prepare with 42P08 or 42P18, at run time, on every call, and a
// caller that only logs the error hides it (UpdateTaskPRState did, for every
// pull request's state, checks and review). The parse order isn't the text's
// (an UPDATE reads its WHERE before its SET), so a grep can't tell: this asks
// the Postgres the server runs on (12, as the harness does), against the
// migrated schema.
//
// It reads every non-test Go file of the backend and prepares each string
// constant, or constant concatenation, that is a whole statement (SELECT,
// INSERT, UPDATE, DELETE or WITH) with a $n parameter. A concatenation that
// names its package's string constants (`UPDATE t SET name = $7 ` + where,
// where holding $1-$6) is prepared whole, as the server sends it: its first
// literal alone would leave $1-$6 untyped. An unexported constant that only
// other constants name is a piece of their statements, prepared within them,
// never sent by itself; a constant naming it counts only when its own text is
// a statement this prepares (an alias's or a fmt template's does not). A local
// variable that shadows a constant's name is read as the constant. A
// statement built at run time (fmt verbs,
// strings.Builder) isn't seen; one that fails for any other reason (a
// fragment, a temporary table) is counted, not judged.
//
// Run: PKGS=./tests/integration/ integ_rel.sh <tree> <log> '^TestEveryStatementsParametersHaveATypePostgresCanTell$'

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/akashc777/OneCamp/tests/integration"
)

func TestEveryStatementsParametersHaveATypePostgresCanTell(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	conn, err := pgconn.Connect(ctx, env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)

	statements := backendStatements(t)
	prepared, other, hits, sawPRState := 0, map[string]int{}, map[string]int{}, false
	for _, s := range statements {
		_, err := conn.Prepare(ctx, "", s.sql, nil)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			prepared++
			sawPRState = sawPRState || (strings.HasSuffix(s.at, "domain/Task/taskDomain.go") && strings.Contains(s.sql, "github_pr_is_draft"))
		case errors.As(err, &pgErr) && (pgErr.Code == "42P08" || pgErr.Code == "42P18"):
			t.Errorf("%s:%d: Postgres can't type a parameter (%s %s): %s", s.at, s.line, pgErr.Code, pgErr.Message, strings.Join(strings.Fields(s.sql), " "))
		case errors.As(err, &pgErr):
			other[pgErr.Code]++
			// A fragment is a syntax error (42601); any other refusal is a
			// failure unless notJudged names it.
			if key := s.at + " " + pgErr.Code; pgErr.Code != "42601" {
				if _, known := notJudged[key]; !known {
					t.Errorf("%s:%d: Postgres refused it (%s %s), and notJudged doesn't name it: %s", s.at, s.line, pgErr.Code, pgErr.Message, strings.Join(strings.Fields(s.sql), " "))
				}
				hits[key]++
			}
		default:
			t.Fatalf("%s:%d: %v", s.at, s.line, err)
		}
	}
	t.Logf("%d statements with parameters: %d prepared, others failed for reasons this doesn't judge %v", len(statements), prepared, other)
	// Each of notJudged's refusals is met once: none gone, none more behind it.
	for key, why := range notJudged {
		if hits[key] != 1 {
			t.Errorf("notJudged's %q (%s) was met %d times, want once", key, why, hits[key])
		}
	}
	// The walk found the backend: hundreds of statements, the pull request
	// state's write among them.
	if prepared < 500 || !sawPRState {
		t.Errorf("prepared %d statements (want 500 or more), UpdateTaskPRState's among them: %v", prepared, sawPRState)
	}
}

// notJudged is each refusal other than a syntax error that the walk meets and
// doesn't judge, by file and code, with why: a statement cut where a run-time
// argument goes on, whose real statements type every parameter.
var notJudged = map[string]string{
	"models/postgres/DataTable/viewTrash.go 42804": "viewsByIDs adds IS NULL or IS NOT NULL at run time; both statements type $1 and $2",
}

type backendStatement struct {
	at   string
	line int
	sql  string
}

var (
	statementStart = regexp.MustCompile(`(?is)^\s*(--[^\n]*\n\s*)*(SELECT|INSERT|UPDATE|DELETE|WITH)\b`)
	sqlParameter   = regexp.MustCompile(`\$[0-9]`)
	fmtVerb        = regexp.MustCompile(`%[-+# 0-9.*]*[sdvqTtxXfgw]`)
)

// backendStatements is every whole statement with a parameter that the
// backend's non-test Go files spell as a constant, by file (in lexical order)
// and line.
func backendStatements(t *testing.T) []backendStatement {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("the backend's root %s: %v", root, err)
	}
	type goFile struct {
		rel, pkg string
		file     *ast.File
	}
	var files []goFile
	named := map[string]*packageConsts{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); path != root && (name == "vendor" || name == "node_modules" || name == "tests" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		pkg := filepath.Dir(rel) + " " + file.Name.Name
		if named[pkg] == nil {
			named[pkg] = &packageConsts{values: map[string]ast.Expr{}, inConst: map[string]bool{}, inCode: map[string]bool{}}
		}
		named[pkg].add(file)
		files = append(files, goFile{rel: rel, pkg: pkg, file: file})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		named[f.pkg].use(f.file)
	}
	var out []backendStatement
	for _, f := range files {
		c := named[f.pkg]
		ast.Inspect(f.file, func(n ast.Node) bool {
			expr, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			// A constant's name alone is its declaration's statement, judged there.
			if _, bare := expr.(*ast.Ident); bare {
				return true
			}
			if c.piece(expr) {
				return false
			}
			s, whole := c.constantString(expr)
			if !whole {
				return true
			}
			if isStatement(s) {
				out = append(out, backendStatement{at: f.rel, line: fset.Position(expr.Pos()).Line, sql: s})
			}
			return false
		})
	}
	return out
}

// isStatement is whether s is a whole statement with a parameter, not a fmt
// template: what the walk prepares.
func isStatement(s string) bool {
	return statementStart.MatchString(s) && sqlParameter.MatchString(s) && !fmtVerb.MatchString(s)
}

// packageConsts are a package's top-level constants: each one's value (nil
// for a name declared twice, once per build tag, which isn't resolved), and
// whether it is named in another constant's value or anywhere else; pieces
// are the values piece reports, worked out once every file is used.
type packageConsts struct {
	values          map[string]ast.Expr
	inConst, inCode map[string]bool
	pieces          map[ast.Expr]bool
}

// add is file's top-level constants.
func (c *packageConsts) add(file *ast.File) {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					break
				}
				if _, twice := c.values[name.Name]; twice {
					c.values[name.Name] = nil
					continue
				}
				c.values[name.Name] = vs.Values[i]
			}
		}
	}
}

// use notes where file names the package's constants: in a top-level
// constant's value that is itself a statement this prepares, or anywhere
// else (an alias, a fmt template, code).
func (c *packageConsts) use(file *ast.File) {
	note := func(in map[string]bool) func(ast.Node) bool {
		return func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if _, known := c.values[id.Name]; known {
					in[id.Name] = true
				}
			}
			return true
		}
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			ast.Inspect(decl, note(c.inCode))
			continue
		}
		for _, spec := range gen.Specs {
			for _, v := range spec.(*ast.ValueSpec).Values {
				in := c.inCode
				_, alias := v.(*ast.Ident)
				if text, whole := c.constantString(v); whole && !alias && isStatement(text) {
					in = c.inConst
				}
				ast.Inspect(v, note(in))
			}
		}
	}
}

// piece is whether e is the value of an unexported constant, resolved whole,
// that only other constants' values resolved whole name: part of their
// statements, prepared within them, never sent by itself.
func (c *packageConsts) piece(e ast.Expr) bool {
	if c.pieces == nil {
		c.pieces = map[ast.Expr]bool{}
		for name, v := range c.values {
			if _, whole := c.constantString(v); whole && !ast.IsExported(name) && c.inConst[name] && !c.inCode[name] {
				c.pieces[v] = true
			}
		}
	}
	return c.pieces[e]
}

// constantString is a string literal's value, or a "+" of them and of the
// package's string constants, parenthesised or not; whole is false for
// anything else.
func (c *packageConsts) constantString(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.Ident:
		if v := c.values[e.Name]; v != nil {
			return c.constantString(v)
		}
	case *ast.ParenExpr:
		return c.constantString(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		l, ok := c.constantString(e.X)
		if !ok {
			return "", false
		}
		r, ok := c.constantString(e.Y)
		return l + r, ok
	}
	return "", false
}
