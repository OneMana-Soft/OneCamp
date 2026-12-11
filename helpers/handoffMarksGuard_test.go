package helpers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Every mark this package keeps on a context crosses a hand-off between
// processes (Marks).
//
// WHY. A server run as SERVICE_ROLE=api hands each event to the workers, and
// their listeners heard it with only the marks business/Webhook's hand-off
// chose to carry: where its words came from and the action it was one of.
// The API token's mark was not among them, so an AI teammate given a task
// through a token was queued on a worker without the member's cap it keeps in
// one process (HANDOFF-MARK, CR 4888). Which marks a listener reads can't be
// listed by hand: through the writes it makes, almost every listener reaches
// almost every mark (a name-resolved reach from the nine listeners touched
// 15 to 20 of them from seven). So every one crosses, and this test finds the
// marks in the code: each key a function here reads from a context it is
// handed (ctx.Value of a key declared in this package) must be read by
// MarksOf and put back by Marks.Context, through the functions they call.
//
// Every read counts (CODE-REVIEWER-884 item 4): each X.Value(K) of this
// package's code, whatever X is (a parameter, r.Context(), a local alias), in
// a function or in a package-level func value (var IsX = func(ctx ...)), with
// K named as a key declared here, a value of a key type (quietKey{}) or a
// conversion (ContextKey("x"): the constant of that value, when there is one,
// is the same key). A read whose key the scan can't name fails, unless it is
// on notMarks with why it is no mark: so are the request's own values read
// for log fields (DefaultContextKeys, read through a loop's variable), the
// demo-privacy wrapper's note on the request it serves (r.Context()), and a
// markdown segment's bytes (not a context at all).
//
// A grant is the opposite: a key that lets the work past an access check
// never crosses (grantsNeverCross), and the test fails when MarksOf reads one
// or Marks.Context puts one back.
func TestEveryContextMarkCrossesAHandOff(t *testing.T) {
	pkg := parseHelpers(t)
	readers, listed, unnamed := pkg.contextReads(notMarks)
	found := make([]string, 0, len(readers))
	for key := range readers {
		found = append(found, key)
	}
	sort.Strings(found)
	t.Logf("%d context keys read here (marks, and grants: %d): %s", len(found), len(grantsNeverCross), strings.Join(found, " "))
	if len(readers) < 15 {
		t.Fatalf("found only %d context keys read here (%v): the scan is broken", len(readers), readers)
	}
	for _, need := range []string{"MarksOf", "Marks.Context"} {
		if pkg.bodies[need] == nil {
			t.Fatalf("no %s: the hand-off's marks have no reader or writer", need)
		}
	}
	read := pkg.reach("MarksOf", func(c *ast.CallExpr) (string, bool) {
		if c, ok := valueCall(c); ok {
			return pkg.key(c.Args[0])
		}
		return "", false
	})
	written := pkg.reach("Marks.Context", func(c *ast.CallExpr) (string, bool) {
		if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "WithValue" && len(c.Args) == 3 {
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "context" {
				return pkg.key(c.Args[1])
			}
		}
		return "", false
	})
	var bad []string
	for _, site := range unnamed {
		bad = append(bad, site+": a context read whose key this test can't name, so it can't tell whether it crosses: "+
			"read a key declared here (a constant or a key type), or, if it is no mark, list the read on notMarks with why")
	}
	for site := range notMarks {
		if !listed[site] {
			bad = append(bad, site+": listed on notMarks, and no such read is here: take its line off")
		}
	}
	for key, why := range grantsNeverCross {
		switch {
		case readers[key] == nil:
			bad = append(bad, key+": listed as a grant that never crosses, and nothing here reads it: take its line off grantsNeverCross")
		case read[key]:
			bad = append(bad, key+": a grant ("+why+"), and MarksOf reads it, so it rides the hand-off: it must not")
		case written[key]:
			bad = append(bad, key+": a grant ("+why+"), and Marks.Context puts it back on the far side: it must not")
		}
	}
	for key, where := range readers {
		sort.Strings(where)
		switch {
		case grantsNeverCross[key] != "":
		case !read[key]:
			bad = append(bad, key+": MarksOf never reads it (read by "+strings.Join(where, ", ")+")")
		case !written[key]:
			bad = append(bad, key+": Marks.Context never puts it back (read by "+strings.Join(where, ", ")+")")
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		t.Errorf("%d context read(s) don't cross a hand-off as they must, so work a SERVICE_ROLE=api server hands the workers "+
			"is done there without them (as an agent given a task through an API token lost the member's cap), or with a grant. "+
			"Add each mark to Marks, read it in MarksOf and put it back in Context (helpers/handoffMarks.go); never a grant:\n  %s",
			len(bad), strings.Join(bad, "\n  "))
	}
}

// grantsNeverCross is the keys here that GRANT, each with why it never
// crosses a hand-off: a context holding one gets past an access check. The
// server's own read (WithSystemRead) is a read site's word that it reads with
// no one's access, said where background work reads; never a fact of the
// work, so never carried on a durable entry that is replayed for hours, where
// it would lift the checks a listener's gates make on every worker and retry
// (CODE-REVIEWER-884 item 1). The in-process dispatch masks it too
// (business/Webhook notifyEventListeners), so no listener hears it on any
// path. A new grant is a new line here, which a reviewer reads.
var grantsNeverCross = map[string]string{
	"SystemReadContextKey": "the server's own read: a read site's word, never the work's",
}

// notMarks is the reads here that are no mark, each with why, by the reader
// and the read's own text ("Reader: x.Value(k)", as the failure prints it).
// Every other read is a mark or a grant. A new line here is a read a reviewer
// reads.
var notMarks = map[string]string{
	"LogWithContext: ctx.Value(key)": "the request's own values (DefaultContextKeys: the user and the device), " +
		"read for a log line's fields; the far side's lines name their own",
	"ServeHidingEmails: r.Context().Value(hidingEmails{})": "the demo-privacy wrapper's note on the request it serves, " +
		"read at the HTTP edge before any work: no event is dispatched under it",
	"markdownWork.add: seg.Value(src)": "a markdown text segment's bytes (goldmark text.Segment), not a context",
}

// The scan counts every read of a context's value, wherever it is and
// however its key is written, and names the keys as the code declares them:
// a read it would miss is a mark that could stop crossing unseen
// (CODE-REVIEWER-884 item 4: a key built by conversion and a reader in a
// package-level func value were missed).
func TestTheMarksScanCountsEveryRead(t *testing.T) {
	src := `package helpers

import (
	"context"
	"net/http"
)

type ContextKey string

type probeKey struct{}

const namedKey ContextKey = "named"

func plain(ctx context.Context) bool { v, _ := ctx.Value(probeKey{}).(bool); return v }

func converted(ctx context.Context) bool { v, _ := ctx.Value(ContextKey("named")).(bool); return v }

func convertedNew(ctx context.Context) bool { v, _ := ctx.Value(ContextKey("other")).(bool); return v }

var asValue = func(ctx context.Context) bool { v, _ := ctx.Value(namedKey).(bool); return v }

func aliased(ctx context.Context) bool { c := ctx; v, _ := (c).Value((probeKey{})).(bool); return v }

func fromRequest(r *http.Request) bool { return r.Context().Value(namedKey) != nil }

func nested(ctx context.Context) bool {
	f := func() bool { return ctx.Value(ContextKey(` + "`raw`" + `)) != nil }
	return f()
}

func loop(ctx context.Context, keys []ContextKey) {
	for _, k := range keys {
		_ = ctx.Value(k)
	}
}

func listed(ctx context.Context, k any) any { return ctx.Value(k) }
`
	p := newHelpersSource()
	f, err := parser.ParseFile(p.fset, "probe.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	p.add(f)
	readers, listed, unnamed := p.contextReads(map[string]string{"listed: ctx.Value(k)": "a test's"})
	got := map[string][]string{}
	for key, where := range readers {
		for _, w := range where {
			got[key] = append(got[key], strings.Fields(w)[0])
		}
		sort.Strings(got[key])
	}
	want := map[string][]string{
		"probeKey{}":          {"aliased", "plain"},
		"namedKey":            {"asValue", "converted", "fromRequest"},
		`ContextKey("other")`: {"convertedNew"},
		`ContextKey("raw")`:   {"nested"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the scan read keys %v, want %v", got, want)
	}
	if len(unnamed) != 1 || !strings.HasPrefix(unnamed[0], "loop: ctx.Value(k)") {
		t.Errorf("the reads it can't name are %v, want the loop's alone", unnamed)
	}
	if !listed["listed: ctx.Value(k)"] || len(listed) != 1 {
		t.Errorf("the listed reads it matched are %v", listed)
	}
	if p.bodies["asValue"] == nil {
		t.Error("a package-level func value has no body to walk from MarksOf")
	}
}

// helpersSource is this package's own code, parsed.
type helpersSource struct {
	fset *token.FileSet
	// bodies is each function's body by its Name (Recv.Name for a method),
	// and each package-level func value's (var IsX = func(...) {...}).
	bodies map[string]*ast.BlockStmt
	// readers is every top-level declaration that can read a context: each
	// function, and each package-level var's value, by its name.
	readers []namedNode
	decls   map[string]bool   // package-level consts, vars and types
	types   map[string]bool   // package-level types
	consts  map[string]string // `T("v")` -> the constant of type T and value "v"
}

type namedNode struct {
	name string
	node ast.Node
}

func newHelpersSource() *helpersSource {
	return &helpersSource{fset: token.NewFileSet(), bodies: map[string]*ast.BlockStmt{}, decls: map[string]bool{},
		types: map[string]bool{}, consts: map[string]string{}}
}

func parseHelpers(t *testing.T) *helpersSource {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	p := newHelpersSource()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(p.fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "helpers" {
			continue
		}
		p.add(f)
	}
	return p
}

// add is f's declarations: each function's body and each package-level
// value (each a reader, by its name), and the names it declares.
func (p *helpersSource) add(f *ast.File) {
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				name = baseTypeName(d.Recv.List[0].Type) + "." + name
			}
			p.bodies[name] = d.Body
			p.readers = append(p.readers, namedNode{name, d.Body})
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.ValueSpec:
					for i, n := range s.Names {
						p.decls[n.Name] = true
						if i >= len(s.Values) {
							continue
						}
						p.readers = append(p.readers, namedNode{n.Name, s.Values[i]})
						if lit, ok := s.Values[i].(*ast.FuncLit); ok {
							p.bodies[n.Name] = lit.Body
						}
						if typ, ok := s.Type.(*ast.Ident); ok && d.Tok == token.CONST {
							if v, ok := stringLit(s.Values[i]); ok {
								p.consts[keyConversion(typ.Name, v)] = n.Name
							}
						}
					}
				case *ast.TypeSpec:
					p.decls[s.Name.Name] = true
					p.types[s.Name.Name] = true
				}
			}
		}
	}
}

// contextReads is every read of a context's value in p's code (x.Value(k),
// whatever x is), by the key it names, with where it is; the lines of listed
// it matched (listed: reads that are no mark, by "Reader: x.Value(k)"); and
// the reads whose key it can't name.
func (p *helpersSource) contextReads(listed map[string]string) (readers map[string][]string, matched map[string]bool, unnamed []string) {
	readers, matched = map[string][]string{}, map[string]bool{}
	for _, r := range p.readers {
		ast.Inspect(r.node, func(n ast.Node) bool {
			c, ok := valueCall(n)
			if !ok {
				return true
			}
			pos := p.fset.Position(c.Pos())
			where := " (" + filepath.Base(pos.Filename) + ":" + strconv.Itoa(pos.Line) + ")"
			site := r.name + ": " + types.ExprString(c)
			if listed[site] != "" {
				matched[site] = true
				return true
			}
			key, ok := p.key(c.Args[0])
			if !ok {
				unnamed = append(unnamed, site+where)
				return true
			}
			readers[key] = append(readers[key], r.name+where)
			return true
		})
	}
	return readers, matched, unnamed
}

// key is the context key e names when it is one declared in this package: a
// constant or variable, a value of a type, such as quietKey{}, or a
// conversion to a type of this package, such as ContextKey("x"), which is the
// constant of that value when one is declared (the same key), else itself.
func (p *helpersSource) key(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return p.key(e.X)
	case *ast.Ident:
		return e.Name, p.decls[e.Name]
	case *ast.CompositeLit:
		if id, ok := e.Type.(*ast.Ident); ok && len(e.Elts) == 0 {
			return id.Name + "{}", p.decls[id.Name]
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && p.types[id.Name] && len(e.Args) == 1 {
			if v, ok := stringLit(e.Args[0]); ok {
				conv := keyConversion(id.Name, v)
				if name, ok := p.consts[conv]; ok {
					return name, true
				}
				return conv, true
			}
		}
	}
	return "", false
}

// valueCall is n when it is a read of a context's value: x.Value(k), with one
// argument, whatever x is.
func valueCall(n ast.Node) (*ast.CallExpr, bool) {
	c, ok := n.(*ast.CallExpr)
	if !ok || len(c.Args) != 1 {
		return nil, false
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return c, ok && sel.Sel.Name == "Value"
}

// stringLit is e's value when it is a string literal.
func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	return v, err == nil
}

// keyConversion is how the scan names the key T("v").
func keyConversion(typ, v string) string { return typ + "(" + strconv.Quote(v) + ")" }

// reach is the keys found by found in from's body and in the bodies of the
// functions of this package it calls, and so on.
func (p *helpersSource) reach(from string, found func(*ast.CallExpr) (string, bool)) map[string]bool {
	keys, seen := map[string]bool{}, map[string]bool{}
	var walk func(name string)
	walk = func(name string) {
		body := p.bodies[name]
		if body == nil || seen[name] {
			return
		}
		seen[name] = true
		ast.Inspect(body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if key, ok := found(c); ok {
				keys[key] = true
			}
			if id, ok := c.Fun.(*ast.Ident); ok {
				walk(id.Name)
			}
			return true
		})
	}
	walk(from)
	return keys
}

func baseTypeName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.StarExpr:
		return baseTypeName(e.X)
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return baseTypeName(e.X)
	}
	return ""
}
