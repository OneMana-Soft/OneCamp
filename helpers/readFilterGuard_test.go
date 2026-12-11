package helpers

import (
	"bytes"
	"fmt"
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

// A domain or models read here returns entries its reader may not see (a
// project they aren't in, a doc they can't open), and one business package
// drops those by a reader check before anyone shows them. Only that package
// calls the read; anywhere else a name it hands back can reach a person who
// may not see it (V-1659: a write-up read domain/EntityLink's reverse links
// and put a project's name in a refusal). A caller elsewhere goes through the
// wrapper, or takes a readFilterAllowed line saying why it never shows what
// the wrapper would drop.

// readFilterPair is a read (package dir and function) and the business package
// whose wrapper filters it by the reader.
type readFilterPair struct {
	Pkg, Func, Wrapper string
}

func (p readFilterPair) name() string { return p.Pkg + "." + p.Func }

var readFilterPairs = []readFilterPair{
	{"domain/EntityLink", "GetReverseLinksForRef", "business/EntityLink"},  // ReaderIsIn
	{"domain/EntityLink", "GetLinksForSource", "business/EntityLink"},      // access Filter, boardVisible
	{"domain/EntityLink", "DocChips", "business/EntityLink"},               // readDocs: access Filter
	{"domain/EntityLink", "TaskChips", "business/EntityLink"},              // readTasks: CanViewTask
	{"domain/EntityLink", "ProjectChips", "business/EntityLink"},           // readProjects: ReaderIsIn
	{"domain/EntityLink", "MessageChips", "business/EntityLink"},           // readMessages: channel level
	{"domain/EntityLink", "ChatChips", "business/EntityLink"},              // readChats: conversation level
	{"domain/EntityLink", "TeamChips", "business/EntityLink"},              // readTeams: member or admin
	{"domain/EntityLink", "CommentChips", "business/EntityLink"},           // readComments: parent's access
	{"domain/EntityLink", "MemoryChips", "business/EntityLink"},            // readMemory: the owner's own
	{"domain/AIAgent", "ListActiveTasksForEntity", "business/AIAgent"},     // ActiveWorkForEntity: canSeeWorkSurface
	{"models/openSearch/DocSearch", "SearchDocs", "business/DocHome"},      // SearchDocs: access Filter
	{"models/postgres/CallState", "CallsOfBoard", "business/CallState"},    // BoardCalls: MayReadAll
	{"models/postgres/Thread", "MineOf", "business/ChatThread"},            // Mine: readableRows
	{"models/postgres/Thread", "UnreadOf", "business/ChatThread"},          // Mine, unread count: readableRows
	{"domain/Board", "GetBoardsReadAccessFor", "business/Board"},           // CanRead
	{"domain/Doc", "GetDocsReadAccessFor", "business/Doc"},                 // CanRead
	{"domain/Doc", "GetRecentlyArchivedDocs", "business/Archive"},          // DocsCouldReadFor blanks the name
	{"domain/Task", "GetDgraphTaskInfoByUUID", "business/Task"},            // GetDgraphTaskInfo: CanViewTask
	{"domain/Task", "GetTasksReadAccessFor", "business/Task"},              // ReadableTasks
	{"domain/Task", "GetBlockTasksFor", "business/Task"},                   // ReadableBlockTasks
	{"domain/Chat", "GetDgraphChatByUUIDWithAllComments", "business/Chat"}, // MemberThread: ParticipantIsMember
	{"domain/Recording", "ReaderTranscript", "business/Recording"},         // ReadableTranscript
	{"domain/Channel", "LinkedTasks", "business/Calendar"},                 // taskEntries: access per task
	{"domain/Task", "TasksIn", "business/Calendar"},                        // taskEntries: access per task
}

// readFilterPairsFloor is how many pairs there are: one dropped fails here.
const readFilterPairsFloor = 25

// readFilterAllow lets one place outside the wrapper's package take a read:
// a file, the function (or "var name") it is in, the read, and why it never
// shows what the wrapper would drop. Gate, when set, is "pkg.Func" of the
// function the place is in, and Only the one package that may call it: the
// allowance holds only while every other caller decides first.
type readFilterAllow struct {
	File, Where, Read, Why string
	Gate, Only             string
}

var readFilterAllowed = []readFilterAllow{
	{File: "business/Team/access.go", Where: "var readTeamStandings", Read: "domain/EntityLink.TeamChips",
		Why: "the Access Resolver's team rule: DecideMany keeps member, admin and deletion, and its Decision carries no name"},
	{File: "business/WorkAccess/kinds.go", Where: "var readTasks", Read: "domain/Task.GetTasksReadAccessFor",
		Why: "the Access Resolver's task rule: decides each task from its project standing, and its Decision carries no name"},
	{File: "business/Milestone/milestone.go", Where: "func see", Read: "domain/Task.GetTasksReadAccessFor",
		Why: "keeps a task's status, project and dates only, counted only for projects the reader opens (shownIn)"},
	{File: "business/Guest/callThread.go", Where: "func GetCallThread", Read: "domain/Chat.GetDgraphChatByUUIDWithAllComments",
		Why:  "gated upstream by business/CallThread (ForMember / ForGuest)",
		Gate: "business/Guest.GetCallThread", Only: "business/CallThread"},
	{File: "business/AI/boardWriteUp.go", Where: "func writeUpPlace", Read: "domain/EntityLink.GetReverseLinksForRef",
		Why: "decide-only: the doc goes only to the asker's own enterable project (writeUpEnter, EnterSpace), and a refusal names only a project of theirs (writeUpNamed), else \"this board's project\"; the list never reaches the reply, the prompt or the doc"},
}

// readFilterRoots is where callers are looked for: production code, and the
// server's main.
var readFilterRoots = append(append([]string{}, productionGoRoots...), "../cmd")

const readFilterModule = "github.com/akashc777/OneCamp/"

func TestReadsFilteredByReaderAreCalledThroughTheirWrapper(t *testing.T) {
	if len(readFilterPairs) < readFilterPairsFloor {
		t.Fatalf("readFilterPairs lists %d reads, the floor is %d: a read whose wrapper filters by the reader stays listed", len(readFilterPairs), readFilterPairsFloor)
	}
	names := readFilterPackageNames(t, readFilterPairs)
	srcs := readFilterSources(t)
	inWrapper := map[string]int{}
	var hits []readFilterHit
	for rel, src := range srcs {
		got, err := readFilterScan(rel, src, readFilterPairs, names)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range got {
			if h.Pkg == h.Pair.Wrapper {
				inWrapper[h.Pair.name()]++
			}
		}
		hits = append(hits, got...)
	}
	for _, p := range readFilterPairs {
		if inWrapper[p.name()] == 0 {
			t.Errorf("%s is listed with its wrapper in %s, which no longer reads it: move the pair to the package that filters it now, or drop it with the floor", p.name(), p.Wrapper)
		}
	}
	bad, used := readFilterViolations(hits, readFilterAllowed)
	for i, a := range readFilterAllowed {
		if !used[i] {
			t.Errorf("readFilterAllowed: %s (%s) no longer reads %s: drop the line", a.File, a.Where, a.Read)
		}
	}
	if len(bad) > 0 {
		t.Errorf("%d reads that return what the reader may not see are called outside their wrapper: call the business wrapper, or add a readFilterAllowed line (file, function, reason) when the caller only decides and never shows a name:\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
	for _, msg := range readFilterGates(t, readFilterAllowed, srcs) {
		t.Error(msg)
	}
}

// TestReadFilterGuardCatchesABypass proves the scan on fixtures: a call
// outside the wrapper is caught, an allowed one is not, and a gate with a
// second caller fails.
func TestReadFilterGuardCatchesABypass(t *testing.T) {
	pairs := []readFilterPair{{"domain/EntityLink", "GetReverseLinksForRef", "business/EntityLink"}, {"domain/EntityLink", "TeamChips", "business/EntityLink"}}
	names := map[string]string{"domain/EntityLink": "entityLinkDomain"}
	fixture := []byte(`package fixture

import (
	"context"

	"github.com/akashc777/OneCamp/domain/EntityLink"
)

var standings = entityLinkDomain.TeamChips

func refuse(ctx context.Context) string {
	_, projects, _ := entityLinkDomain.GetReverseLinksForRef(ctx, "board", "b", "u")
	return projects[0].Name
}
`)
	hits, err := readFilterScan("business/Fixture/fixture.go", fixture, pairs, names)
	if err != nil {
		t.Fatal(err)
	}
	allowed := []readFilterAllow{{File: "business/Fixture/fixture.go", Where: "var standings", Read: "domain/EntityLink.TeamChips", Why: "decides only"}}
	bad, used := readFilterViolations(hits, allowed)
	if len(bad) != 1 || !strings.HasPrefix(bad[0], "business/Fixture/fixture.go:12 func refuse ") {
		t.Fatalf("the bypass in refuse should be the one caught, got %q", bad)
	}
	if !used[0] {
		t.Fatalf("the allowed seam should be matched, got hits %+v", hits)
	}
	inWrapper, err := readFilterScan("business/EntityLink/wrap.go", bytes.Replace(fixture, []byte("package fixture"), []byte("package business"), 1), pairs, names)
	if err != nil {
		t.Fatal(err)
	}
	if bad, _ := readFilterViolations(inWrapper, nil); len(bad) != 0 {
		t.Fatalf("the wrapper's own package may read it, got %q", bad)
	}

	gate := readFilterAllow{Gate: "business/Guest.GetCallThread", Only: "business/CallThread"}
	caller := []byte(`package business

import guestBusiness "github.com/akashc777/OneCamp/business/Guest"

var read = guestBusiness.GetCallThread
`)
	if msgs := readFilterGateCallers(gate, map[string][]byte{"business/CallThread/callThread.go": caller}, "business"); len(msgs) != 0 {
		t.Fatalf("the gate's own caller should pass, got %q", msgs)
	}
	if msgs := readFilterGateCallers(gate, map[string][]byte{"business/CallThread/callThread.go": caller, "business/Other/other.go": caller}, "business"); len(msgs) != 1 || !strings.Contains(msgs[0], "business/Other/other.go:5") {
		t.Fatalf("a second caller of the gate should fail, got %q", msgs)
	}
}

// readFilterHit is one reference to a listed read: where, in which function
// (or "var name"), from which package.
type readFilterHit struct {
	At, Where, Pkg string
	Pair           readFilterPair
}

// readFilterScan finds every reference (call or function value) to a listed
// read in one file. names is each listed package's own name, for an import
// without one.
func readFilterScan(rel string, src []byte, pairs []readFilterPair, names map[string]string) ([]readFilterHit, error) {
	listed := false
	for _, p := range pairs {
		if bytes.Contains(src, []byte(`"`+readFilterModule+p.Pkg+`"`)) {
			listed = true
			break
		}
	}
	if !listed {
		return nil, nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	pkg := filepath.ToSlash(filepath.Dir(rel))
	byAlias := map[string]string{}
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		dir := strings.TrimPrefix(path, readFilterModule)
		if dir == path {
			continue
		}
		alias := names[dir]
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if alias != "" && alias != "_" {
			byAlias[alias] = dir
		}
	}
	want := map[string]readFilterPair{}
	for _, p := range pairs {
		want[p.name()] = p
	}
	var out []readFilterHit
	visit := func(where string, n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			dir, ok := byAlias[id.Name]
			if !ok {
				return true
			}
			if p, ok := want[dir+"."+sel.Sel.Name]; ok {
				out = append(out, readFilterHit{At: fmt.Sprintf("%s:%d", rel, fset.Position(sel.Pos()).Line), Where: where, Pkg: pkg, Pair: p})
			}
			return true
		})
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			visit("func "+d.Name.Name, d)
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if vs, ok := s.(*ast.ValueSpec); ok {
					visit("var "+vs.Names[0].Name, vs)
				}
			}
		}
	}
	return out, nil
}

// readFilterViolations is every hit outside its wrapper's package that no
// allowed line names, and which allowed lines matched a hit.
func readFilterViolations(hits []readFilterHit, allowed []readFilterAllow) ([]string, map[int]bool) {
	used := map[int]bool{}
	var bad []string
	for _, h := range hits {
		if h.Pkg == h.Pair.Wrapper || h.Pkg == h.Pair.Pkg {
			continue
		}
		ok := false
		for i, a := range allowed {
			if a.File == strings.SplitN(h.At, ":", 2)[0] && a.Where == h.Where && a.Read == h.Pair.name() && strings.TrimSpace(a.Why) != "" {
				used[i], ok = true, true
			}
		}
		if !ok {
			bad = append(bad, fmt.Sprintf("%s %s reads %s (wrapper in %s)", h.At, h.Where, h.Pair.name(), h.Pair.Wrapper))
		}
	}
	sort.Strings(bad)
	return bad, used
}

// readFilterGates checks each allowed line's gate across the scanned tree.
func readFilterGates(t *testing.T, allowed []readFilterAllow, srcs map[string][]byte) []string {
	t.Helper()
	var msgs []string
	for _, a := range allowed {
		if a.Gate == "" {
			continue
		}
		i := strings.LastIndex(a.Gate, ".")
		if i < 0 || a.Only == "" {
			msgs = append(msgs, fmt.Sprintf("readFilterAllowed: %s has a gate %q without pkg.Func and Only", a.File, a.Gate))
			continue
		}
		pkg := a.Gate[:i]
		names := readFilterPackageNames(t, []readFilterPair{{Pkg: pkg}})
		msgs = append(msgs, readFilterGateCallers(a, srcs, names[pkg])...)
		if n := len(readFilterGateRefs(a, srcs, names[pkg], a.Only)); n == 0 {
			msgs = append(msgs, fmt.Sprintf("readFilterAllowed: %s is allowed because %s decides before calling %s, which no longer calls it: re-check the line", a.File, a.Only, a.Gate))
		}
	}
	return msgs
}

// readFilterGateCallers is every reference to a gate's function from outside
// the one package it allows (its own package included).
func readFilterGateCallers(a readFilterAllow, srcs map[string][]byte, pkgName string) []string {
	var msgs []string
	for _, at := range readFilterGateRefs(a, srcs, pkgName, "") {
		if !strings.HasPrefix(at, a.Only+"/") || strings.Contains(strings.TrimPrefix(at, a.Only+"/"), "/") {
			msgs = append(msgs, fmt.Sprintf("%s calls %s, whose read is allowed only because %s decides first (Why: %s): call it through %s", at, a.Gate, a.Only, a.Why, a.Only))
		}
	}
	sort.Strings(msgs)
	return msgs
}

// readFilterGateRefs is where gate's function is referenced, in files under
// under ("" for all).
func readFilterGateRefs(a readFilterAllow, srcs map[string][]byte, pkgName, under string) []string {
	i := strings.LastIndex(a.Gate, ".")
	pair := readFilterPair{Pkg: a.Gate[:i], Func: a.Gate[i+1:], Wrapper: a.Only}
	var at []string
	for rel, src := range srcs {
		if under != "" && !strings.HasPrefix(rel, under+"/") {
			continue
		}
		hits, err := readFilterScan(rel, src, []readFilterPair{pair}, map[string]string{pair.Pkg: pkgName})
		if err != nil {
			continue
		}
		for _, h := range hits {
			at = append(at, h.At)
		}
		if filepath.ToSlash(filepath.Dir(rel)) == pair.Pkg {
			at = append(at, readFilterSamePackage(rel, src, pair.Func)...)
		}
	}
	return at
}

// readFilterSamePackage is where a file calls fn of its own package by its
// bare name.
func readFilterSamePackage(rel string, src []byte, fn string) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	// Not a call: the declaration's own name, and a field or method of
	// the same name (x.fn).
	skip := map[token.Pos]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			skip[n.Name.Pos()] = true
		case *ast.SelectorExpr:
			skip[n.Sel.Pos()] = true
		}
		return true
	})
	var at []string
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == fn && !skip[id.Pos()] {
			at = append(at, fmt.Sprintf("%s:%d", rel, fset.Position(id.Pos()).Line))
		}
		return true
	})
	return at
}

// readFilterPackageNames is each listed package's own name (an import
// without a name goes by it), and fails when a listed read is gone.
func readFilterPackageNames(t *testing.T, pairs []readFilterPair) map[string]string {
	t.Helper()
	out := map[string]string{}
	funcs := map[string]map[string]bool{}
	for _, p := range pairs {
		if _, ok := out[p.Pkg]; ok {
			continue
		}
		files, err := filepath.Glob(filepath.Join("..", p.Pkg, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("listed package %s has no Go files: %v", p.Pkg, err)
		}
		funcs[p.Pkg] = map[string]bool{}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			out[p.Pkg] = f.Name.Name
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
					funcs[p.Pkg][fd.Name.Name] = true
				}
			}
		}
	}
	for _, p := range pairs {
		if p.Func != "" && !funcs[p.Pkg][p.Func] {
			t.Errorf("listed read %s is not declared there: rename the pair with the read", p.name())
		}
	}
	return out
}

// readFilterSources is every production Go file under readFilterRoots, by
// its path from the repository root.
func readFilterSources(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, root := range readFilterRoots {
		if _, err := os.Stat(root); err != nil {
			t.Fatalf("scan root %s missing, so this check would silently pass: %v", root, err)
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if name := d.Name(); name == "testdata" || name == "vendor" || name == "node_modules" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.HasSuffix(path, ".pb.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[strings.TrimPrefix(filepath.ToSlash(path), "../")] = src
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}
