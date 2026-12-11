package helpers

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// ERRCODES-1 (DESIGN-REVIEWER-10): a handler never answers its own server's
// fault as the asker's mistake. When a read or a write of the stores (the
// graph, Postgres, search) fails, nothing in the request is wrong, but a 4xx
// told the app it was: it showed the server's words as the person's to act on
// ("That didn't work · Failed to update task name in dgraph"), and a 4xx is
// never retried. The one answer is the package's own: WriteReadFailure (404
// for nothing by that id, 503 otherwise), WriteWriteFailure (409 for a clash,
// 400 for a helpers.Refused, 503 otherwise) or WriteDocReadFailure, which the
// app says in its words for a server problem.
//
// The guard walks the handlers and fails on an err branch that:
//   - tests `<err> != nil` (alone or ||'d with a missing check) with no
//     one-cause check in it (errors.Is/As, ErrNoRows, ...);
//   - where the err was set, in the if's init or the six statements before
//     it, by a call into business, models, domain, pgexec, dgexec or the
//     driver that is given the request's context as its first argument (a
//     store call takes one; a pure parse or check, such as a URL's or a
//     template's, takes none);
//   - and whose body, nested one-cause checks and func literals apart,
//     answers 400, 401, 403, 404, 409, 410 or 422 (a status handed to any
//     call; WriteBadRequest, WriteNotFound, WriteDocNotFound,
//     WriteSecretAwareBadRequest; a wrapper of the handler's own package that
//     answers a 4xx whatever it is given, such as controllers/Doc's
//     badRequest; or one of the helpers above handed something other than
//     the err, such as helpers.ErrNotFound, which answers a fault as nothing
//     by that id).
//
// A cause that is the asker's (nothing by that id, a value refused) is named
// before the branch (if errors.Is(err, X) { 4xx }) or made a helpers.Refused,
// helpers.NotFound or helpers.Refusal the helpers above answer as one; then
// the branch's own answer is the fault's.
//
// storeFaultCleanTrees are the handler trees held at zero. The class had 364
// sites in 51 controller files at f07d0da24; ERRCODES-1 cleared Task, Project
// and Doc, and lists the rest (go test ./helpers -run StoreFault -v with
// SF_TALLY=<file> writes them) for the follow-up, which adds its trees here.
var storeFaultCleanTrees = []string{
	"controllers/Doc/",
	"controllers/Project/",
	"controllers/Task/",
}

// sfSite is one err branch in a handler that answers a 4xx for an err a store
// call set.
type sfSite struct {
	File, Func     string
	Line           int
	Callee, Kind   string
	Answer, Status string
}

var (
	sfClientStatus = regexp.MustCompile(`^http\.Status(BadRequest|Unauthorized|Forbidden|NotFound|Conflict|Gone|UnprocessableEntity)$|^(400|401|403|404|409|410|422)$`)
	sfClientFn     = regexp.MustCompile(`^(WriteBadRequest|WriteNotFound|WriteDocNotFound|WriteSecretAwareBadRequest)$`)
	// sfFaultFn are the helpers that answer an err by its cause; handed
	// anything but the err (their third argument), they answer what they
	// were handed, not the fault.
	sfNegatedCause = regexp.MustCompile(`!\s*errors\.(Is|As)\(`)
	sfFaultFn      = regexp.MustCompile(`^(WriteReadFailure|WriteDocReadFailure|WriteWriteFailure|WriteFailedRead)$`)
	sfStoreKind    = map[string]bool{"pgexec": true, "dgexec": true, "models": true, "driver": true, "domain": true, "business": true}
	sfContextArg   = regexp.MustCompile(`(?i)ctx|context\(\)`)
)

// sfScan is what an err branch's answer is read with: the package's own 4xx
// wrappers (sfLocalWrappers) and the err the branch tests.
type sfScan struct {
	local   map[string]bool
	errName string
}

// sfMentions says whether e refers to the identifier name.
func sfMentions(e ast.Expr, name string) (found bool) {
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
		}
		return !found
	})
	return found
}

// sfLocalWrappers are the funcs of one package (its files) that answer a 4xx
// whatever they are given: no if, switch or loop at their top, and a body
// that answers one (controllers/Doc's badRequest). A handler that calls one
// answers that 4xx.
func sfLocalWrappers(files []*ast.File) map[string]bool {
	local := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Body == nil || len(fd.Body.List) == 0 {
				continue
			}
			plain := true
			for _, st := range fd.Body.List {
				switch st.(type) {
				case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt, *ast.ForStmt, *ast.RangeStmt:
					plain = false
				}
			}
			var answer, status string
			if plain {
				sfScan{}.body(fd.Body, &answer, &status)
			}
			if answer != "" {
				local[fd.Name.Name] = true
			}
		}
	}
	return local
}

// body finds the 4xx an err branch answers, skipping nested one-cause
// checks (only their else stays ours) and func literals.
func (sc sfScan) body(body ast.Node, answer, status *string) {
	ast.Inspect(body, func(n ast.Node) bool {
		if *answer != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			if rrGuard.MatchString(rrStr(x.Cond)) {
				if x.Else != nil {
					sc.body(x.Else, answer, status)
				}
				return false
			}
		case *ast.CaseClause:
			for _, c := range x.List {
				if rrGuard.MatchString(rrStr(c)) {
					return false
				}
			}
		case *ast.CallExpr:
			ln := rrLastName(x.Fun)
			if _, plain := x.Fun.(*ast.Ident); sfClientFn.MatchString(ln) || (plain && sc.local[ln]) {
				*answer, *status = rrStr(x.Fun), ln
				return false
			}
			if sc.errName != "" && sfFaultFn.MatchString(ln) && len(x.Args) > 2 && !sfMentions(x.Args[2], sc.errName) {
				*answer, *status = rrStr(x.Fun), ln+"("+rrStr(x.Args[2])+")"
				return false
			}
			for _, a := range x.Args {
				if sfClientStatus.MatchString(rrStr(a)) {
					*answer, *status = rrStr(x.Fun), rrStr(a)
					return false
				}
			}
		}
		return true
	})
}

// sfErrSource is the call that last set errName: in the if's init, or one of
// the six statements before it; nil when it isn't a call.
func sfErrSource(list []ast.Stmt, i int, init ast.Stmt, errName string) *ast.CallExpr {
	try := func(s ast.Stmt) (*ast.CallExpr, bool) {
		as, ok := s.(*ast.AssignStmt)
		if !ok || !rrHasArg(as.Lhs, errName) {
			return nil, false
		}
		if len(as.Rhs) == 1 {
			c, _ := as.Rhs[0].(*ast.CallExpr)
			return c, true
		}
		return nil, true
	}
	if init != nil {
		if c, ok := try(init); ok {
			return c
		}
	}
	for j := i - 1; j >= 0 && j >= i-6; j-- {
		if c, ok := try(list[j]); ok {
			return c
		}
	}
	return nil
}

// sfScanFile finds the handler branches of one file that answer a 4xx for an
// err a store call set.
func sfScanFile(module, rel string, fset *token.FileSet, f *ast.File, local map[string]bool) (sites []sfSite) {
	imports := map[string]string{}
	for _, im := range f.Imports {
		p := strings.Trim(im.Path.Value, `"`)
		alias := p[strings.LastIndex(p, "/")+1:]
		if im.Name != nil {
			alias = im.Name.Name
		}
		imports[alias] = p
	}
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		fname := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) > 0 {
			fname = strings.TrimPrefix(rrStr(fd.Recv.List[0].Type), "*") + "." + fname
		}
		walk := func(list []ast.Stmt) {
			for i, st := range list {
				is, ok := st.(*ast.IfStmt)
				if !ok {
					continue
				}
				cond := rrStr(is.Cond)
				// A one-cause check is the asker's branch; one that is
				// negated (err != nil && !errors.Is(err, X)) is everything
				// else, the faults, and stays a branch to read.
				if rrGuard.MatchString(cond) && !strings.Contains(cond, "||") && !sfNegatedCause.MatchString(cond) {
					continue
				}
				en, _ := rrCondErr(is.Cond)
				if en == "" {
					continue
				}
				call := sfErrSource(list, i, is.Init, en)
				if call == nil || len(call.Args) == 0 || !sfContextArg.MatchString(rrStr(call.Args[0])) {
					continue
				}
				callee, kind := rrCallee(module, imports, call)
				if !sfStoreKind[kind] {
					continue
				}
				var answer, status string
				sfScan{local: local, errName: en}.body(is.Body, &answer, &status)
				if answer == "" {
					continue
				}
				sites = append(sites, sfSite{File: rel, Func: fname, Line: fset.Position(is.Pos()).Line,
					Callee: callee, Kind: kind, Answer: answer, Status: status})
			}
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BlockStmt:
				walk(x.List)
			case *ast.CaseClause:
				walk(x.Body)
			case *ast.CommClause:
				walk(x.Body)
			}
			return true
		})
	}
	return sites
}

// sfWalk scans the non-test Go files under root (a path from helpers/), each
// with its package's own 4xx wrappers.
func sfWalk(t *testing.T, root string) (sites []sfSite) {
	t.Helper()
	module := goModulePath(t, "../go.mod")
	fset := token.NewFileSet()
	type parsed struct {
		rel string
		f   *ast.File
	}
	byDir := map[string][]parsed{}
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := filepath.Dir(p)
		if byDir[dir] == nil {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], parsed{strings.TrimPrefix(filepath.ToSlash(p), "../"), f})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	for _, dir := range dirs {
		var files []*ast.File
		for _, pf := range byDir[dir] {
			files = append(files, pf.f)
		}
		local := sfLocalWrappers(files)
		for _, pf := range byDir[dir] {
			sites = append(sites, sfScanFile(module, pf.rel, fset, pf.f, local)...)
		}
	}
	return sites
}

func TestNoHandlerAnswersAStoreFaultAsTheAskersMistake(t *testing.T) {
	sites := sfWalk(t, "../controllers")
	per := map[string]int{}
	var lines []string
	for _, s := range sites {
		per[s.File]++
		line := fmt.Sprintf("%s:%d\t%s\t%s\t%s\t%s", s.File, s.Line, s.Func, s.Callee, s.Kind, s.Status)
		lines = append(lines, line)
		for _, tree := range storeFaultCleanTrees {
			if strings.HasPrefix(s.File, tree) {
				t.Errorf("%s:%d %s answers %s (%s) for an err from %s, a store call: the asker did nothing wrong. "+
					"Name the asker's causes first (errors.Is), then answer the rest with helpers.WriteReadFailure or WriteWriteFailure.",
					s.File, s.Line, s.Func, s.Status, s.Answer, s.Callee)
			}
		}
	}
	t.Logf("%d sites in %d controller files outside %v (the follow-up's)", len(sites), len(per), storeFaultCleanTrees)
	if out := os.Getenv("SF_TALLY"); out != "" {
		var files []string
		for f, n := range per {
			files = append(files, fmt.Sprintf("%4d %s", n, f))
		}
		sort.Strings(files)
		body := fmt.Sprintf("TOTAL %d sites in %d files\n%s\n\n%s\n", len(sites), len(per), strings.Join(files, "\n"), strings.Join(lines, "\n"))
		if err := os.WriteFile(out, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// sfFixture is the matcher's own proof: each func says, in its name, whether
// it is a site (Hit) or not (Miss).
const sfFixture = `package controller

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	business "github.com/akashc777/OneCamp/business/Task"
	githubBusiness "github.com/akashc777/OneCamp/business/GitHub"
	"github.com/akashc777/OneCamp/helpers"
)

func HitRenameWriteAnswered400(w http.ResponseWriter, r *http.Request) {
	err := business.UpdateTaskNameByTaskUUID(r.Context(), id, name, nil, nil)
	if err != nil {
		helpers.LogErrorWithContext(r.Context(), "x %v", err)
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Couldn't rename the task. Try again."})
		return
	}
}

func HitReadOrMissingAnswered404(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	task, err := business.GetDgraphBasicTaskInfo(ctx, id, uid)
	if err != nil || task == nil {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Task not found"})
		return
	}
}

func HitErrTextAfterOneCause(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, err := githubBusiness.CreatePullRequestForTask(ctx, id, "", "", "b")
	if err != nil {
		if errors.Is(err, business.ErrTaskDeleted) {
			helpers.WriteNotFound(w, "gone")
			return
		}
		helpers.WriteBadRequest(w, err.Error())
		return
	}
}

func MissFaultAnsweredByTheHelper(w http.ResponseWriter, r *http.Request) {
	err := business.UpdateTaskNameByTaskUUID(r.Context(), id, name, nil, nil)
	if errors.Is(err, business.ErrTaskDeleted) {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "That task was deleted."})
		return
	}
	if err != nil {
		helpers.WriteWriteFailure(w, r, err, "Couldn't rename the task.", "controllers/Rename")
		return
	}
}

func MissPureCheckTakesNoContext(w http.ResponseWriter, r *http.Request) {
	owner, repo, n, err := githubBusiness.ExtractGitHubIssueInfo(url)
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "Invalid GitHub URL"})
		return
	}
}

func MissStdParse(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil {
		helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": "n is a number"})
		return
	}
}

func badRequest(w http.ResponseWriter, msg string) {
	helpers.WriteJSON(w, http.StatusBadRequest, helpers.Envolope{"msg": msg})
}

func HitFaultThroughThePackagesOwnWrapper(w http.ResponseWriter, r *http.Request) {
	a, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if err != nil || a == nil {
		badRequest(w, "That image isn't one of this doc's files. Upload it again.")
		return
	}
}

func HitFaultForcedToNothingByThatID(w http.ResponseWriter, r *http.Request) {
	task, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, helpers.ErrNotFound, "task", "controllers/Get")
		return
	}
}

func MissFaultWrappedForTheHelper(w http.ResponseWriter, r *http.Request) {
	task, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if err != nil {
		helpers.WriteReadFailure(w, r, fmt.Errorf("read %s: %w", id, err), "task", "controllers/Get")
		return
	}
}

func HitFaultsPastTheAskersCauseAnswered400(w http.ResponseWriter, r *http.Request) {
	a, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if err != nil && !errors.Is(err, helpers.ErrNotFound) {
		badRequest(w, "That image isn't one of this doc's files. Upload it again.")
		return
	}
}

func MissFaultsPastTheAskersCauseAnsweredByTheHelper(w http.ResponseWriter, r *http.Request) {
	a, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if err != nil && !errors.Is(err, helpers.ErrNotFound) {
		helpers.WriteReadFailure(w, r, err, "file", "controllers/SetDocLook")
		return
	}
}

func HitFaultAnsweredAsRefused(w http.ResponseWriter, r *http.Request) {
	_, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if err != nil {
		helpers.WriteJSON(w, http.StatusForbidden, helpers.Envolope{"msg": "You can't see this task."})
		return
	}
}

func HitErrSetThreeStatementsBefore(w http.ResponseWriter, r *http.Request) {
	task, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	_ = name
	if err != nil {
		helpers.WriteBadRequest(w, "Couldn't read the task.")
		return
	}
}

func MissErrSetSevenStatementsBefore(w http.ResponseWriter, r *http.Request) {
	task, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	a := 1
	b := 2
	c := 3
	d := 4
	e := 5
	_ = a + b + c + d + e
	if err != nil {
		helpers.WriteBadRequest(w, "Couldn't read the task.")
		return
	}
}

func MissOneCauseOnly(w http.ResponseWriter, r *http.Request) {
	_, err := business.GetDgraphBasicTaskInfo(r.Context(), id, uid)
	if errors.Is(err, helpers.ErrNotFound) {
		helpers.WriteJSON(w, http.StatusNotFound, helpers.Envolope{"msg": "Task not found"})
		return
	}
}
`

func TestStoreFaultMatcherFlagsExactlyThePositives(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "fixture.go", sfFixture, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range sfScanFile(goModulePath(t, "../go.mod"), "controllers/Fixture/fixture.go", fset, f, sfLocalWrappers([]*ast.File{f})) {
		got[s.Func] = true
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if want := strings.HasPrefix(fd.Name.Name, "Hit"); got[fd.Name.Name] != want {
			t.Errorf("%s: flagged %v, want %v", fd.Name.Name, got[fd.Name.Name], want)
		}
	}
}
