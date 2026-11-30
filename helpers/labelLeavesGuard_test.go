package helpers

// Content leaves the workspace through one check (business/Label MayLeave),
// and stays so: a guard over the code that reads a doc's words for an API
// token and the code that makes an item of another item's body, with no
// exceptions (a zero baseline). It fails on:
//
//   - any function of the code a token's call reaches (tokenReachableRoots,
//     opFiles) that reads a doc's words (docWordReaders, a doc's .Body) and
//     never asks labelBusiness MayLeave or the API's one read of a doc
//     (contentIOBusiness.ReadForAPI), itself or through a function of its own
//     package;
//   - a search's answer a token is handed (searchAnswers) that never asks
//     labelBusiness KeptEach for its hits' words;
//   - a point where content leaves as a file, through the API or to a guest
//     (leavePoints: the export pipeline, the API's read, a board's export, a
//     call board shown to guests) that never asks labelBusiness MayLeave,
//     itself or through a function of its own package;
//   - a function that makes a doc, a board or a template (itemMakers) of an
//     item it reads (itemSourceReaders) and never asks labelBusiness Inherit
//     or MayLeave, itself or through a function of its own package.
//
// A seam assigned from one of those (var readDocForAPI = ...ReadForAPI) asks
// as it does. Floors: every name it looks for is still declared, and it finds
// at least the readers and copies there are today, so a rename can't blind it.
//
// Without AI there is no MCP surface, no AI executor, no AI search and no
// remote brain: this edition reads the rest alone, and names its leave points
// one by one (the AI edition also reads the AI's executors against MCP's
// bridged tools, the AI's search and a remote brain's run, each with a floor).

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var (
	// docWordReaders read a doc's words (with a doc's .Body).
	docWordReaders = []string{"readLive"}
	// itemMakers make a doc, a board or a template.
	itemMakers = []string{"CreateDocNodes", "CreateDocInTree", "newPrivateDoc", "PublishDocTemplate", "CreateBoard"}
	// itemSourceReaders read the item a new one is made of.
	itemSourceReaders = []string{"GetDocsForCopy", "openDoc", "readStored", "readLive", "GetBasicBoardByUUID"}
	// apiDocReads are the API's one read of a doc's words: in this edition a
	// token reads a doc's words only through it (the public API's GET
	// /v1/docs/{id}), so the readers a token's call reaches are its callers.
	apiDocReads = []string{"ReadForAPI"}
	// leaveAsks are the one check, and the API's one read of a doc that asks it.
	leaveAsks = []string{"MayLeave", "ReadForAPI"}
	// searchAnswers are the functions a search's hits leave through to a
	// token (REST /v1/search), by package.
	searchAnswers = map[string]string{"../business/GlobalSearch": "Search"}
	// leavePoints are where content leaves as a file, through the API or to a
	// guest, by package: the export pipeline (export, RecordExport), the API's
	// read of a doc (ReadForAPI), a board's export (RecordBoardExport) and a
	// call board shown to a call's guests (BoardMeetsGuests).
	leavePoints = map[string][]string{
		"../business/ContentIO": {"export", "RecordExport", "ReadForAPI"},
		"../business/Board":     {"RecordBoardExport"},
		"../business/Guest":     {"BoardMeetsGuests"},
	}
	// copyAsks are the one check, and the label a copy carries from its source.
	copyAsks = []string{"MayLeave", "Inherit"}
)

// The readers, copies and leave points there are today: the public API's read of a doc (controllers/V1, through ReadForAPI);
// DuplicateDocs, Publish's Duplicate and SaveAsTemplate; the five leavePoints.
const (
	minDocWordReaders = 1
	minItemCopies     = 3
	minLeavePoints    = 5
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
	points := 0
	for _, names := range leavePoints {
		points += len(names)
	}
	if points < minLeavePoints {
		t.Fatalf("names %d leave points, want at least %d; this guard has gone stale", points, minLeavePoints)
	}
	for _, names := range [][]string{docWordReaders, itemMakers, itemSourceReaders, leaveAsks, copyAsks, answers} {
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
		if !leaveReaches(p, f, func(g *leaveFunc) bool {
			return g.readsBody || leaveCallsAny(p, g, docWordReaders) || leaveCallsAny(p, g, apiDocReads)
		}) {
			return
		}
		readers++
		if !leaveReaches(p, f, func(g *leaveFunc) bool { return leaveCallsAny(p, g, leaveAsks) }) {
			findings = append(findings, f.where+": "+f.name+" reads a doc's words where a token's call reaches it, and never asks MayLeave or ReadForAPI")
		}
	}

	// Every point where content leaves as a file, through the API or to a guest.
	for dir, names := range leavePoints {
		p := pkgs[filepath.Clean(dir)]
		for _, name := range names {
			if p == nil || p.funcs[name] == nil {
				t.Fatalf("%s no longer declares %s; this guard has gone stale", dir, name)
			}
			if !leaveReaches(p, p.funcs[name], func(g *leaveFunc) bool { return leaveCallsAny(p, g, []string{"MayLeave"}) }) {
				findings = append(findings, p.funcs[name].where+": "+name+" lets content leave, and never asks MayLeave")
			}
		}
	}
	// Every search's answer a token is handed.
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
		roots = append(roots, filepath.Clean(root))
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
