package helpers

// Content leaves the workspace through one check (business/Label MayLeave),
// and stays so: a guard over the code that reads a doc's words for an API
// token and the code that makes an item of another item's body, with no
// exceptions (a zero baseline). It fails on:
//
//   - an executor MCP runs for a token (business/MCPServer's bridgedTools, as
//     business/AI registers them), or any function of the rest of the code a
//     token's call reaches (tokenReachableRoots, opFiles), that reads a doc's
//     words (docWordReaders, a doc's .Body) and never asks labelBusiness
//     MayLeave or the API's one read of a doc (contentIOBusiness.ReadForAPI),
//     itself or through a function of its own package;
//   - an executor a remote brain's run may be offered (every tool business/AI
//     registers) that reads a doc's words and never asks labelBusiness Kept
//     or KeptEach (the check for wherever ctx's reads leave), itself or
//     through a function of its own package;
//   - a search's answer a token or a remote brain is handed (searchAnswers)
//     that never asks labelBusiness KeptEach for its hits' words;
//   - a function that makes a doc, a board or a template (itemMakers) of an
//     item it reads (itemSourceReaders) and never asks labelBusiness Inherit
//     or MayLeave, itself or through a function of its own package.
//
// A seam assigned from one of those (var readDocForAPI = ...ReadForAPI) asks
// as it does. Floors: every name it looks for is still declared, and it finds
// at least the readers and copies there are today, so a rename can't blind it.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	// docWordReaders read a doc's words (with a doc's .Body).
	docWordReaders = []string{"liveDocHTML", "ReadLiveDocHTML", "DocMarkdown", "readLive"}
	// itemMakers make a doc, a board or a template.
	itemMakers = []string{"CreateDocNodes", "CreateDocInTree", "newPrivateDoc", "PublishDocTemplate", "CreateBoard"}
	// itemSourceReaders read the item a new one is made of.
	itemSourceReaders = []string{"GetDocsForCopy", "openDoc", "readStored", "readLive", "liveDocHTML", "GetBasicBoardByUUID"}
	// leaveAsks are the one check, and the API's one read of a doc that asks it.
	leaveAsks = []string{"MayLeave", "ReadForAPI"}
	// remoteAsks are the one check for wherever ctx's reads leave: a remote
	// brain's run included.
	remoteAsks = []string{"Kept", "KeptEach"}
	// searchAnswers are the functions a search's hits leave through to a
	// token (REST /v1/search, MCP) or a remote brain, by package.
	searchAnswers = map[string]string{"../business/GlobalSearch": "Search", "../business/AI": "UnifiedSearch"}
	// copyAsks are the one check, and the label a copy carries from its source.
	copyAsks = []string{"MayLeave", "Inherit"}
)

// The readers and copies there are today: executeReadDoc; DuplicateDocs,
// Publish's Duplicate and SaveAsTemplate.
const (
	minDocWordReaders = 1
	minItemCopies     = 3
	minBridgedReads   = 35
)

// leaveFunc is one function of a package as the guard reads it: what it calls
// (a selector by its name alone), and whether it reads a doc's .Body.
type leaveFunc struct {
	name, file, where string
	calls             map[string]bool
	readsBody         bool
}

// leavePkg is a package's functions by name, and its seams: a package-level
// var assigned a function of another package, by the name it is assigned.
type leavePkg struct {
	funcs map[string]*leaveFunc
	seams map[string]string
}

func TestContentLeavesOnlyThroughTheOneCheck(t *testing.T) {
	declared := map[string]bool{}
	pkgs := map[string]*leavePkg{}
	for _, root := range []string{"../business", "../controllers", "../domain", "../services"} {
		leaveParseTree(t, root, pkgs, declared)
	}
	var missing []string
	answers := make([]string, 0, len(searchAnswers))
	for _, name := range searchAnswers {
		answers = append(answers, name)
	}
	for _, names := range [][]string{docWordReaders, itemMakers, itemSourceReaders, leaveAsks, copyAsks, remoteAsks, answers} {
		for _, n := range names {
			if !declared[n] {
				missing = append(missing, n)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("no longer declared: %s; this guard would look for nothing (rename it here too)", strings.Join(missing, ", "))
	}

	var findings []string
	readers := 0
	check := func(p *leavePkg, f *leaveFunc) {
		if !leaveReaches(p, f, func(g *leaveFunc) bool { return g.readsBody || leaveCallsAny(p, g, docWordReaders) }) {
			return
		}
		readers++
		if !leaveReaches(p, f, func(g *leaveFunc) bool { return leaveCallsAny(p, g, leaveAsks) }) {
			findings = append(findings, f.where+": "+f.name+" reads a doc's words where a token's call reaches it, and never asks MayLeave or ReadForAPI")
		}
	}

	// The executors MCP runs for a token.
	ai := pkgs[filepath.Clean("../business/AI")]
	bridged := leaveBridgedTools(t)
	executors := leaveExecutors(t, "../business/AI")
	resolved := 0
	for _, tool := range bridged {
		name, ok := executors[tool]
		if !ok || ai == nil || ai.funcs[name] == nil {
			continue
		}
		resolved++
		check(ai, ai.funcs[name])
	}
	if resolved < minBridgedReads || executors["read_doc"] == "" {
		t.Fatalf("resolved %d of MCP's %d bridged tools to business/AI's executors (read_doc: %q), want at least %d; this guard has gone stale",
			resolved, len(bridged), executors["read_doc"], minBridgedReads)
	}
	// Every executor a remote brain's run may be offered.
	for _, name := range executors {
		f := ai.funcs[name]
		if f == nil || !leaveReaches(ai, f, func(g *leaveFunc) bool { return g.readsBody || leaveCallsAny(ai, g, docWordReaders) }) {
			continue
		}
		if !leaveReaches(ai, f, func(g *leaveFunc) bool { return leaveCallsAny(ai, g, remoteAsks) }) {
			findings = append(findings, f.where+": "+f.name+" reads a doc's words where a remote brain's run reaches it, and never asks Kept or KeptEach")
		}
	}
	// Every search's answer a token or a remote brain is handed.
	for dir, name := range searchAnswers {
		p := pkgs[filepath.Clean(dir)]
		if p == nil || p.funcs[name] == nil {
			t.Fatalf("%s no longer declares %s; this guard has gone stale", dir, name)
		}
		if !leaveReaches(p, p.funcs[name], func(g *leaveFunc) bool { return leaveCallsAny(p, g, []string{"KeptEach"}) }) {
			findings = append(findings, p.funcs[name].where+": "+name+" hands out a search's hits, and never asks KeptEach for their words")
		}
	}
	// Every function of the rest of the code a token's call reaches.
	reached := map[string]bool{}
	for _, f := range opFiles(t) {
		reached[filepath.Clean(f)] = true
	}
	var roots []string
	for _, root := range tokenReachableRoots {
		if filepath.Clean(root) != filepath.Clean("../business/AI") {
			roots = append(roots, filepath.Clean(root))
		}
	}
	for dir, p := range pkgs {
		for _, f := range p.funcs {
			in := reached[f.file]
			for _, root := range roots {
				in = in || dir == root || strings.HasPrefix(dir, root+string(filepath.Separator))
			}
			if in {
				check(p, f)
			}
		}
	}
	if readers < minDocWordReaders {
		t.Fatalf("found %d functions reading a doc's words for a token, want at least %d; this guard has gone stale", readers, minDocWordReaders)
	}

	// Every function that makes an item of another item's body.
	copies := 0
	for _, p := range pkgs {
		for _, f := range p.funcs {
			if !leaveCallsAny(p, f, itemMakers) || !leaveCallsAny(p, f, itemSourceReaders) {
				continue
			}
			copies++
			if !leaveReaches(p, f, func(g *leaveFunc) bool { return leaveCallsAny(p, g, copyAsks) }) {
				findings = append(findings, f.where+": "+f.name+" makes an item of another item's body, and never asks Inherit or MayLeave")
			}
		}
	}
	if copies < minItemCopies {
		t.Fatalf("found %d functions making an item of another's body, want at least %d; this guard has gone stale", copies, minItemCopies)
	}

	sort.Strings(findings)
	for _, f := range findings {
		t.Error(f)
	}
}

// leaveParseTree reads every package under root (tests left out) into pkgs,
// by directory, and every function and package-level var it declares into
// declared.
func leaveParseTree(t *testing.T, root string, pkgs map[string]*leavePkg, declared map[string]bool) {
	t.Helper()
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("%s is missing; this guard would pass by reading nothing: %v", root, err)
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		fset := token.NewFileSet()
		file, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		dir := filepath.Dir(filepath.Clean(path))
		p := pkgs[dir]
		if p == nil {
			p = &leavePkg{funcs: map[string]*leaveFunc{}, seams: map[string]string{}}
			pkgs[dir] = p
		}
		add := func(name string, body ast.Node, pos token.Pos) {
			declared[name] = true
			if body == nil {
				return
			}
			f := &leaveFunc{name: name, file: filepath.Clean(path), where: filepath.Clean(path) + ":" + strconv.Itoa(fset.Position(pos).Line), calls: map[string]bool{}}
			leaveWalk(body, f)
			p.funcs[name] = f
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				var body ast.Node
				if d.Body != nil {
					body = d.Body
				}
				add(d.Name.Name, body, d.Pos())
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range vs.Names {
						if i >= len(vs.Values) {
							declared[n.Name] = true
							continue
						}
						switch v := vs.Values[i].(type) {
						case *ast.FuncLit:
							add(n.Name, v.Body, n.Pos())
						case *ast.SelectorExpr:
							declared[n.Name] = true
							p.seams[n.Name] = v.Sel.Name
						case *ast.Ident:
							declared[n.Name] = true
							p.seams[n.Name] = v.Name
						default:
							declared[n.Name] = true
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// leaveWalk notes in f every call body makes (a selector by its name alone)
// and every read of a doc's .Body (x.Body, x named for a doc).
func leaveWalk(body ast.Node, f *leaveFunc) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			switch fn := e.Fun.(type) {
			case *ast.Ident:
				f.calls[fn.Name] = true
			case *ast.SelectorExpr:
				f.calls[fn.Sel.Name] = true
			}
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok && e.Sel.Name == "Body" && strings.Contains(strings.ToLower(x.Name), "doc") {
				f.readsBody = true
			}
		}
		return true
	})
}

// leaveCallsAny is whether f calls one of names, itself or through a seam of
// its package assigned one of them.
func leaveCallsAny(p *leavePkg, f *leaveFunc, names []string) bool {
	for c := range f.calls {
		target := c
		if s, ok := p.seams[c]; ok {
			target = s
		}
		for _, n := range names {
			if c == n || target == n {
				return true
			}
		}
	}
	return false
}

// leaveReaches is whether ok holds for f or a function of its package it
// calls, however deep.
func leaveReaches(p *leavePkg, f *leaveFunc, ok func(*leaveFunc) bool) bool {
	seen := map[string]bool{}
	var walk func(g *leaveFunc) bool
	walk = func(g *leaveFunc) bool {
		if seen[g.name] {
			return false
		}
		seen[g.name] = true
		if ok(g) {
			return true
		}
		for c := range g.calls {
			if next := p.funcs[c]; next != nil && walk(next) {
				return true
			}
		}
		return false
	}
	return walk(f)
}

// leaveBridgedTools is every tool MCP governs per object (business/MCPServer
// bridgedTools), by name.
func leaveBridgedTools(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("../business/MCPServer/bridge.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range regexp.MustCompile(`\{Tool: "([a-z_]+)"`).FindAllStringSubmatch(string(src), -1) {
		out = append(out, m[1])
	}
	if len(out) == 0 {
		t.Fatal("found no bridged tool in business/MCPServer/bridge.go; this guard has gone stale")
	}
	return out
}

// leaveExecutors is each tool's executor as dir registers it
// (ai.RegisterExecutor("tool", fn)), by tool.
func leaveExecutors(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, perr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if perr != nil {
			return perr
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "RegisterExecutor" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			fn, ok2 := call.Args[1].(*ast.Ident)
			if ok && ok2 {
				out[strings.Trim(lit.Value, `"`)] = fn.Name
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
