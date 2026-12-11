package helpers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Class C28 (V-1679): a read that failed is never answered as a refusal. When
// a store, Dgraph or another module read fails, the person was not refused:
// the server failed. Answering "not found", "no access" or a 401/403/404/409/410
// for it hides the failure (nothing is logged, nobody hears of it) and tells
// the person something untrue. The one fix: the refusal only when the read
// said no (err == nil and missing, or errors.Is(err, helpers.ErrNotFound) and
// the like), and every other err goes to the failure path the package already
// has (WriteReadFailure, a %w-wrapped return, LogReadFailure before a false).
//
// The guard walks business/, controllers/ and middleware/ for the shapes the
// class's sweep found. A hit needs all of:
//   - an if whose condition holds `<err> != nil` (alone or ||'d with a missing
//     check), with no errors.Is/As or other one-cause check in it;
//   - the err set, within the six statements before the if or in its init, by
//     a module read: a call into models, domain or business, dgexec, pgexec or
//     the driver, or a func or method whose name reads (get, find, load, read,
//     is, has, may, can, resolve, lookup, ...Of, ...For). A std or external
//     call, and a parse, decode, unmarshal or verify, is not a read;
//   - a body (nested one-cause checks and func literals skipped) that answers a
//     refusal: a refusing Err* sentinel, a *Refusal-like type, refusal words in
//     fmt.Errorf/errors.New with no %w, a refusing call (refuse, WriteForbidden,
//     NotFound, ...) or a 401/403/404/409/410 handed to any call or assigned;
//   - and a body that neither logs the err nor hands it on: no LogErrorWithContext,
//     LogWarnWithContext, LogReadFailure, WriteReadFailure, WriteFailedRead,
//     WriteDocReadFailure, ClientError or ClientWords, and the refusal is not a
//     converter given the err (refuse(w, r, err), notFound(err)): a converter
//     is checked where it is defined.
// Two more shapes: `x, _ := <read>` followed by an if that refuses, and a
// bool-only may/can/is/has/... func that returns false on a read's err with no
// log.
//
// readFailureRefusals is the class's known sites at LIVE, each keyed
// "file:Func" and tagged with the package (P1-P6) that fixes it. It only
// shrinks: an unlisted hit fails, and a listed key with no hit fails as stale,
// so a package's fix removes its own keys.

var (
	rrLogged      = regexp.MustCompile(`^(LogErrorWithContext|LogWarnWithContext|LogReadFailure|WriteReadFailure|WriteFailedRead|WriteDocReadFailure|ClientError|ClientWords)$`)
	rrLoggedWide  = regexp.MustCompile(`(?i)log|warn|^couldnt|WriteReadFailure|WriteFailedRead|WriteWriteFailure|RecordError|reportFail`)
	rrGuard       = regexp.MustCompile(`errors\.Is|errors\.As|ErrNoRows|NotFound|IsNotFound|IsForbidden|IsConflict|ErrConflict|isNotFound|notFound|context\.Canceled|DeadlineExceeded|ClientWentAway`)
	rrStatusWide  = regexp.MustCompile(`^http\.Status(Forbidden|NotFound|Conflict|Unauthorized|Gone|PreconditionFailed)$|^(401|403|404|409|410|412)$`)
	rrStatus      = regexp.MustCompile(`^http\.Status(Forbidden|NotFound|Conflict|Unauthorized|Gone)$|^(401|403|404|409|410)$`)
	rrRefuseFn    = regexp.MustCompile(`(?i)^(refuse\w*|forbid\w*|notfound|deny\w*|unauthori\w*|write(forbidden|notfound|conflict|denied|refus\w*)|NotFound|Conflict)$`)
	rrSentinelAny = regexp.MustCompile(`^Err[A-Z0-9]`)
	rrSentinel    = regexp.MustCompile(`^Err\w*?(No[A-Z]|NotFound|Forbidden|Unauthori|NotIn|NotMember|Unassigned|Denied|NotAllowed|Gone|NotOpen|NotYour|NeedPrivileges|RouteNotAllowed)`)
	rrRefusalType = regexp.MustCompile(`(?i)forbid|notfound|denied|refus`)
	rrWords       = regexp.MustCompile(`(?i)not found|isn't|is not a|not a member|not authori|unauthori|no access|don't have access|do not have access|forbidden|not allowed|denied|no such|can't|cannot|not permitted|permission|not in this|not open|already|no longer|doesn't exist|does not exist|not exist`)
	rrReadName    = regexp.MustCompile(`(?i)^(get|find|load|read|fetch|query|list|lookup|is|has|may|can|check|count|exist|resolve|search|select|member|owner|role|access|who|which|scan|first|one|require|ensure|verify|authori|allow|visible|see|view)`)
	rrReadSuffix  = regexp.MustCompile(`[a-z](Of|For)$`)
	rrNotRead     = regexp.MustCompile(`(?i)^(parse|decode|unmarshal|verify)`)
	rrAccessFn    = regexp.MustCompile(`(?i)^(may|can|is|has|check|require|ensure|authori|allow|verify|visible|see)`)
	rrReason      = regexp.MustCompile(`^(C28 P[1-6]|not C28): \S.{10,}`)
)

// rrSite is one err branch (or discarded err) whose body answers something:
// what it answers, where the err came from, and whether it is logged.
type rrSite struct {
	Key, Shape, Callee, Kind string
	Line                     int
	Or                       bool
	Refusal                  string // a sentinel, words, a type, a refusing call or a status
	Sentinel                 string // the Err* name when the refusal is a sentinel
	Status                   string // the status when the refusal is one
	ReadPlan, ReadScan       bool   // the err comes from a module read (the guard's rule; the sweep's)
	Logged, LoggedWide       bool
	Converter                bool // the err is handed to the refusal
}

// hit: the site answers a failed module read as a refusal, unlogged.
func (s rrSite) hit() bool {
	if !s.ReadPlan || s.Logged || s.Converter {
		return false
	}
	switch s.Shape {
	case "ret", "http", "discard":
	case "boolno":
		return true
	default:
		return false
	}
	switch {
	case s.Sentinel != "":
		return rrSentinel.MatchString(s.Sentinel)
	case s.Status != "":
		return rrStatus.MatchString(s.Status)
	}
	return s.Refusal != ""
}

func rrStr(e ast.Expr) string { return types.ExprString(e) }

func rrLastName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.IndexExpr:
		return rrLastName(x.X)
	case *ast.IndexListExpr:
		return rrLastName(x.X)
	}
	return ""
}

func rrHasArg(args []ast.Expr, name string) bool {
	for _, a := range args {
		if id, ok := a.(*ast.Ident); ok && name != "" && id.Name == name {
			return true
		}
	}
	return false
}

func rrIsErrName(n string) bool {
	l := strings.ToLower(n)
	return l == "err" || l == "e" || strings.HasSuffix(l, "err")
}

// rrCondErr: the name of the err the condition tests `!= nil`, and whether it is ||'d.
func rrCondErr(cond ast.Expr) (string, bool) {
	name := ""
	ast.Inspect(cond, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && b.Op == token.NEQ {
			if id, ok := b.X.(*ast.Ident); ok && rrIsErrName(id.Name) {
				if y, ok := b.Y.(*ast.Ident); ok && y.Name == "nil" {
					name = id.Name
				}
			}
		}
		return name == ""
	})
	return name, name != "" && strings.Contains(rrStr(cond), "||")
}

// rrRefusalIn: the refusal a returned expression carries, its sentinel, and
// whether the err rides along (a converter given err).
func rrRefusalIn(e ast.Expr, errName string) (ref, sentinel string, wraps bool) {
	switch x := e.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		if n := rrLastName(x); rrSentinelAny.MatchString(n) {
			return rrStr(x), n, false
		}
	case *ast.CallExpr:
		fn, ln := rrStr(x.Fun), rrLastName(x.Fun)
		if (fn == "fmt.Errorf" || fn == "errors.New") && len(x.Args) > 0 {
			if lit, ok := x.Args[0].(*ast.BasicLit); ok && !strings.Contains(lit.Value, "%w") && rrWords.MatchString(lit.Value) {
				return "text:" + lit.Value, "", rrHasArg(x.Args[1:], errName)
			}
		}
		if fn == "fmt.Errorf" || fn == "errors.Join" {
			for i, a := range x.Args {
				if i == 0 && fn == "fmt.Errorf" {
					continue
				}
				if r, s, _ := rrRefusalIn(a, errName); r != "" {
					return fn + "(" + r + ")", s, rrHasArg(x.Args, errName)
				}
			}
			return "", "", false
		}
		if rrRefuseFn.MatchString(ln) {
			return fn + "()", "", rrHasArg(x.Args, errName)
		}
	case *ast.UnaryExpr:
		return rrRefusalIn(x.X, errName)
	case *ast.CompositeLit:
		if tn := rrLastName(x.Type); rrRefusalType.MatchString(tn) {
			return tn + "{}", "", false
		}
	}
	return "", "", false
}

// rrBody is what an err branch's body answers.
type rrBody struct {
	ref, sentinel, http, status string
	wraps, httpWraps            bool
	logged, loggedWide          bool
}

// rrScanBody walks the statements an err branch governs, skipping nested
// one-cause checks (only their else stays ours) and func literals.
func rrScanBody(body ast.Node, errName string, out *rrBody) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			if rrGuard.MatchString(rrStr(x.Cond)) {
				if x.Else != nil {
					rrScanBody(x.Else, errName, out)
				}
				return false
			}
		case *ast.CaseClause:
			for _, c := range x.List {
				if rrGuard.MatchString(rrStr(c)) {
					return false
				}
			}
		case *ast.ReturnStmt:
			for _, r := range x.Results {
				if ref, s, w := rrRefusalIn(r, errName); ref != "" && out.ref == "" {
					out.ref, out.sentinel, out.wraps = ref, s, w
				}
			}
		case *ast.CallExpr:
			ln := rrLastName(x.Fun)
			out.logged = out.logged || rrLogged.MatchString(ln)
			out.loggedWide = out.loggedWide || rrLoggedWide.MatchString(ln)
			if out.http == "" && rrRefuseFn.MatchString(ln) && rrHasArg(x.Args, "w") {
				out.http, out.httpWraps = rrStr(x.Fun)+"()", rrHasArg(x.Args, errName)
			}
			for _, a := range x.Args {
				if out.http == "" && rrStatusWide.MatchString(rrStr(a)) {
					out.http, out.status, out.httpWraps = rrStr(x.Fun)+"("+rrStr(a)+")", rrStr(a), rrHasArg(x.Args, errName)
				}
			}
		case *ast.AssignStmt:
			for _, r := range x.Rhs {
				if out.http == "" && rrStatusWide.MatchString(rrStr(r)) {
					out.http, out.status = "status="+rrStr(r), rrStr(r)
				}
			}
		}
		return true
	})
}

// rrCallee names a call and its kind: which module layer it reads from.
func rrCallee(module string, imports map[string]string, call *ast.CallExpr) (string, string) {
	text := rrStr(call.Fun)
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return text, "local"
	}
	if id, ok := sel.X.(*ast.Ident); ok {
		if p, ok := imports[id.Name]; ok {
			switch {
			case strings.HasSuffix(p, "/pgexec"):
				return text, "pgexec"
			case strings.HasSuffix(p, "/dgexec"):
				return text, "dgexec"
			case strings.HasPrefix(p, module+"/models/"):
				return text, "models"
			case strings.HasPrefix(p, module+"/business/"):
				return text, "business"
			case strings.HasPrefix(p, module+"/domain/"):
				return text, "domain"
			case strings.HasPrefix(p, module+"/helpers"):
				return text, "helpers"
			case strings.HasPrefix(p, module+"/"):
				return text, "internal"
			case strings.Contains(p, "pgx") || strings.Contains(p, "dgo"):
				return text, "driver"
			}
			return text, "ext"
		}
	}
	if strings.Contains(text, "QueryRow") || strings.Contains(text, ".Scan") || strings.Contains(text, "Txn") || strings.Contains(text, ".Query") {
		return text, "driver"
	}
	return text, "method"
}

// rrRead: does a call of this name and kind read (the guard's rule), and did
// the sweep count it as one.
func rrRead(callee, kind string) (plan, scan bool) {
	n := callee
	if i := strings.LastIndex(n, "."); i >= 0 {
		n = n[i+1:]
	}
	named := rrReadName.MatchString(n)
	switch kind {
	case "pgexec", "dgexec", "models", "driver", "domain":
		scan = true
	default:
		scan = named
	}
	switch kind {
	case "pgexec", "dgexec", "models", "driver", "domain", "business":
		plan = true
	case "ext", "unknown", "nocall":
		plan = false
	default:
		plan = named || rrReadSuffix.MatchString(n)
	}
	return plan && !rrNotRead.MatchString(n), scan
}

// rrErrSource finds the call that last set errName: the if's init, or one of
// the six statements before it.
func rrErrSource(module string, imports map[string]string, list []ast.Stmt, i int, init ast.Stmt, errName string) (string, string) {
	try := func(s ast.Stmt) (string, string, bool) {
		as, ok := s.(*ast.AssignStmt)
		if !ok || !rrHasArg(as.Lhs, errName) {
			return "", "", false
		}
		if len(as.Rhs) == 1 {
			if c, ok := as.Rhs[0].(*ast.CallExpr); ok {
				t, k := rrCallee(module, imports, c)
				return t, k, true
			}
		}
		return "?", "nocall", true
	}
	if init != nil {
		if t, k, ok := try(init); ok {
			return t, k
		}
	}
	for j := i - 1; j >= 0 && j >= i-6; j-- {
		if t, k, ok := try(list[j]); ok {
			return t, k
		}
	}
	return "?", "unknown"
}

// rrScanFile finds the err branches of one file that answer something, and
// counts the `err != nil` branches it inspected.
func rrScanFile(module, rel string, fset *token.FileSet, f *ast.File) (sites []rrSite, branches int) {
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
		key := rel + ":" + fname
		var results []string
		if fd.Type.Results != nil {
			for _, r := range fd.Type.Results.List {
				for k := 0; k < max(1, len(r.Names)); k++ {
					results = append(results, rrStr(r.Type))
				}
			}
		}
		boolOnly := len(results) == 1 && results[0] == "bool"
		errOnly := len(results) == 1 && results[0] == "error"
		site := func(shape string, pos token.Pos, callee, kind string, b rrBody) rrSite {
			s := rrSite{Key: key, Shape: shape, Line: fset.Position(pos).Line, Callee: callee, Kind: kind,
				Logged: b.logged, LoggedWide: b.loggedWide}
			s.ReadPlan, s.ReadScan = rrRead(callee, kind)
			switch {
			case b.ref != "":
				s.Refusal, s.Sentinel, s.Converter = b.ref, b.sentinel, b.wraps
			case b.http != "":
				s.Refusal, s.Status, s.Converter = b.http, b.status, b.httpWraps
			}
			return s
		}
		walk := func(list []ast.Stmt) {
			for i, st := range list {
				is, ok := st.(*ast.IfStmt)
				if !ok {
					// x, _ := read(); if x == nil { refuse }
					as, ok := st.(*ast.AssignStmt)
					if !ok || len(as.Lhs) < 2 || len(as.Rhs) != 1 || i+1 >= len(list) || !rrHasArg(as.Lhs[len(as.Lhs)-1:], "_") {
						continue
					}
					c, ok := as.Rhs[0].(*ast.CallExpr)
					nx, ok2 := list[i+1].(*ast.IfStmt)
					if !ok || !ok2 {
						continue
					}
					var b rrBody
					rrScanBody(nx.Body, "", &b)
					if b.ref != "" || b.http != "" {
						t, k := rrCallee(module, imports, c)
						sites = append(sites, site("discard", as.Pos(), t, k, b))
					}
					continue
				}
				cond := rrStr(is.Cond)
				if rrGuard.MatchString(cond) && !strings.Contains(cond, "||") {
					continue
				}
				en, or := rrCondErr(is.Cond)
				if en == "" {
					continue
				}
				branches++
				callee, kind := rrErrSource(module, imports, list, i, is.Init, en)
				var b rrBody
				rrScanBody(is.Body, en, &b)
				if b.ref != "" || b.http != "" {
					s := site("ret", is.Pos(), callee, kind, b)
					if b.ref == "" {
						s.Shape = "http"
					}
					s.Or = or
					sites = append(sites, s)
					continue
				}
				if b.loggedWide {
					continue
				}
				for _, bs := range is.Body.List {
					rs, ok := bs.(*ast.ReturnStmt)
					if !ok || len(rs.Results) != 1 {
						continue
					}
					v := rrStr(rs.Results[0])
					shape := ""
					switch {
					case boolOnly && v == "true", errOnly && v == "nil" && rrAccessFn.MatchString(fd.Name.Name):
						shape = "failopen"
					case boolOnly && v == "false" && rrAccessFn.MatchString(fd.Name.Name):
						shape = "boolno"
					}
					if shape != "" {
						s := site(shape, is.Pos(), callee, kind, b)
						s.Refusal, s.Or = "return "+v, or
						sites = append(sites, s)
					}
				}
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
	return sites, branches
}

// rrWalk parses the non-test Go files of business/, controllers/ and
// middleware/ and scans each.
func rrWalk(t *testing.T) (files, branches int, sites []rrSite) {
	t.Helper()
	module := goModulePath(t, "../go.mod")
	fset := token.NewFileSet()
	for _, root := range []string{"../business", "../controllers", "../middleware"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "vendor" {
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
			files++
			s, n := rrScanFile(module, strings.TrimPrefix(filepath.ToSlash(p), "../"), fset, f)
			sites, branches = append(sites, s...), branches+n
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	return files, branches, sites
}

func TestReadRefusalMatcherFlagsExactlyThePositives(t *testing.T) {
	module := goModulePath(t, "../go.mod")
	paths, err := filepath.Glob("testdata/readrefusal/*.go.txt")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures in testdata/readrefusal: %v", err)
	}
	fset := token.NewFileSet()
	want, got := map[string]bool{}, map[string]bool{}
	negatives := 0
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, p, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", p, err)
		}
		rel := "business/Fixture/" + strings.TrimSuffix(filepath.Base(p), ".txt")
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Doc != nil {
				switch doc := fd.Doc.Text(); {
				case strings.HasPrefix(doc, "POS "):
					name := fd.Name.Name
					if fd.Recv != nil && len(fd.Recv.List) > 0 {
						name = strings.TrimPrefix(rrStr(fd.Recv.List[0].Type), "*") + "." + name
					}
					want[rel+":"+name] = true
				case strings.HasPrefix(doc, "NEG "):
					negatives++
				}
			}
		}
		sites, _ := rrScanFile(module, rel, fset, f)
		for _, s := range sites {
			if s.hit() {
				got[s.Key] = true
			}
		}
	}
	if len(want) < 9 || negatives < 8 {
		t.Fatalf("the fixture holds %d positives and %d negatives; it needs one positive per shape (9) and the sweep's negatives (8)", len(want), negatives)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("positive not flagged: %s", k)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("flagged but not a positive: %s", k)
		}
	}
}

func TestEveryReadFailureRefusalIsBaselined(t *testing.T) {
	files, branches, sites := rrWalk(t)
	if files < 1700 {
		t.Errorf("parsed %d files under business/, controllers/ and middleware/; want 1,700 or more: the walk lost its roots", files)
	}
	if branches < 300 {
		t.Errorf("inspected %d `err != nil` branches; want 300 or more: the matcher lost its reach", branches)
	}
	hits := map[string][]int{}
	for _, s := range sites {
		if s.hit() {
			hits[s.Key] = append(hits[s.Key], s.Line)
		}
	}
	var unlisted, stale, unreasoned []string
	var c28, notC28 int
	for k, lines := range hits {
		if _, ok := readFailureRefusals[k]; !ok {
			at := make([]string, len(lines))
			for i, l := range lines {
				at[i] = strconv.Itoa(l)
			}
			unlisted = append(unlisted, k+" (line "+strings.Join(at, ", ")+")")
		}
	}
	for k, why := range readFailureRefusals {
		if len(hits[k]) == 0 {
			stale = append(stale, k)
		}
		if strings.HasPrefix(why, "not C28: ") {
			notC28++
		} else {
			c28++
		}
		if !rrReason.MatchString(why) {
			unreasoned = append(unreasoned, k)
		}
	}
	t.Logf("baseline %d: C28 %d, not-C28 %d", len(readFailureRefusals), c28, notC28)
	sort.Strings(unlisted)
	sort.Strings(stale)
	sort.Strings(unreasoned)
	if len(unlisted) > 0 {
		t.Errorf("%d new places answer a failed read as a refusal (C28, V-1679): give the refusal only when the read said no "+
			"(err == nil and missing, or errors.Is(err, helpers.ErrNotFound)), and send every other err to the failure path "+
			"(WriteReadFailure, a %%w-wrapped return, LogReadFailure before a false):\n  %s", len(unlisted), strings.Join(unlisted, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("%d readFailureRefusals entries match no site any more: remove them:\n  %s", len(stale), strings.Join(stale, "\n  "))
	}
	if len(unreasoned) > 0 {
		t.Errorf("%d readFailureRefusals entries don't start \"C28 P<n>: \" or \"not C28: \" and say why in words:\n  %s", len(unreasoned), strings.Join(unreasoned, "\n  "))
	}
}

// readFailureRefusals: the known sites at LIVE. "C28 P<n>" keys are the
// class's sites (c28/sites.tsv CONFIRMED and PLAUSIBLE), tagged with the
// package that fixes them; "not C28" keys are hits the sweep cleared, with
// its note. Shrink only.
var readFailureRefusals = map[string]string{
	"business/AI/aiConfigBusiness.go:SetModelRouting":                         "C28 P1: AI settings route (SetModelRouting): model read failure -> ErrRouteNotAllowed",
	"business/AI/aiExecutors.go:executeSendDM":                                "C28 P1: AI tool send_dm: user read failure -> 404 recipient not found; user search read failure -> 404 could not find user",
	"business/AI/aiExecutors.go:executeSendGroupChat":                         "C28 P1: AI tool send_group_chat: dm read failure -> 404 group not found",
	"business/AI/aiExecutors.go:executeSendMessage":                           "C28 P1: AI tool send_message: dgraph channel read failure -> ForPeople 404 channel not found or you don't have access; cause dropped",
	"business/AI/aiExecutors.go:loadTaskForUpdate":                            "C28 P1: AI tool update_task: task read failure -> 404 task not found or you don't have access",
	"business/AI/aiExecutors.go:resolveAssigneeRef":                           "C28 P1: AI tool assign (resolveAssigneeRef): user search failure -> 404 could not find a user; user read failure -> 404 could not find the user",
	"business/AI/catchup.go:catchUpBoundary":                                  "C28 P1: AI catch-up tool: getAccessibleResourceUUIDs err discarded (_ :=) -> not authorized for this channel",
	"business/AI/memoryBusiness.go:CaptureWorkspaceMemory":                    "C28 P1: AI memory capture route: same discard -> not authorized for this channel -> controller maps the text to 403",
	"business/AI/memoryBusiness.go:SetChannelMemoryExcluded":                  "C28 P1: channel AI memory exclude route: channel read failure -> channel not found or not authorized",
	"business/AI/projectAgent.go:executeCreateProject":                        "C28 P1: AI tool create_project: MayMakeProjectIn read failure -> team not found or you don't have access",
	"business/AI/projectAgent.go:executeReadProject":                          "C28 P1: AI tool read_project: project read failure -> project not found or you don't have access",
	"business/AI/scheduleAgent.go:RescheduleOptions":                          "C28 P1: AI reschedule options tool: event read failure -> event not found",
	"business/AI/taskExtractor.go:projectToAddTasksTo":                        "C28 P1: AI task extractor: project read failure -> ProjectRefusal project not found or you don't have access",
	"business/AIAgent/agentWorkEntity.go:canSeeWorkSurface":                   "not C28: sweep bool list filter: read failure hides the item; no refusal words (log-only gap)",
	"business/AIDrill/governanceDrill.go:resolveDrillChannel":                 "C28 P1: AI governance drill (admin, low): channel read failure -> #x does not exist yet; set the drill up first",
	"business/ApiToken/apiTokenBusiness.go:MintToken":                         "C28 P5: API token mint for an agent: agent read failure -> agent not found",
	"business/Approvals/decide.go:Decide":                                     "C28 P3: approvals decide route: getAppr read failure -> ErrNotOpen (isn't open)",
	"business/Approvals/gate.go:firstStatuses":                                "C28 P3: task status move (Approvals gate): rulesFor read failure -> StatusRefusal 409 code status_rule; words honest (Couldn't check), no log",
	"business/Approvals/gate.go:gate":                                         "C28 P3: task status move (Approvals gate): ruleFor read failure -> same 409 status_rule, no log; seeing read failure -> 409 status_rule Couldn't ask for approval, no log; clientLinks read failure -> 409 status_rule, no log",
	"business/Archive/archiveBusiness.go:RunArchiveJob":                       "not C28: sweep error returned to its runner; words misleading (policy not found)",
	"business/BotPost/stream.go:BeginChannelStream":                           "C28 P6: bot channel stream API: channel read failure -> channel not found",
	"business/Calendar/booking.go:bookingForToken":                            "C28 P6: public booking route (bookingForToken): PageById read failure -> ErrNoPage",
	"business/Calendar/booking.go:livePageOf":                                 "not C28: sweep hours.Check is pure",
	"business/Calendar/preferences.go:init":                                   "not C28: sweep pure Check",
	"business/Calendar/remindersLive.go:defaultRemindersProblem":              "not C28: sweep pure check",
	"business/Calendar/series.go:isInstance":                                  "not C28: sweep RRULE parse",
	"business/CallControl/activities.go:guestIn":                              "not C28: sweep token parse",
	"business/CallControl/board.go:GuestBoardToken":                           "not C28: sweep token parse",
	"business/CallControl/board.go:boardToPresent":                            "C28 P2: call: present a board: board read failure -> ErrNotYourBoard",
	"business/CallControl/breakoutActs.go:GuestBreakoutToken":                 "not C28: sweep token parse",
	"business/CallControl/participant.go:GuestActsOnThemselves":               "not C28: sweep token parse",
	"business/CallQuality/quality.go:RecordGuest":                             "not C28: sweep token parse (seam)",
	"business/CallThread/callThread.go:guestCall":                             "not C28: sweep token parse",
	"business/Channel/channelBusiness.go:SetChannelAIModel":                   "C28 P2: channel AI model route: model read failure -> that model isn't available",
	"business/Command/appOAuth.go:HandleOAuthCallback":                        "C28 P6: app OAuth callback: app read failure -> app not found or not oauth",
	"business/Command/reminderChannel.go:postChannelReminder":                 "not C28: sweep error returned to its runner; words misleading",
	"business/Command/reminderChannel.go:resolveChannelForReminder":           "C28 P6: /remind slash command (channel): GetChannelByName read failure -> channel not found",
	"business/ContentIO/api.go:AppendMarkdown":                                "C28 P6: ContentIO append markdown API: subjectFor Dgraph user read failure -> ErrForbidden",
	"business/ContentIO/make.go:MakePages":                                    "C28 P6: ContentIO make pages: subjectFor Dgraph user read failure -> ErrForbidden",
	"business/DataSource/hostGuard.go:lookupHostIPs":                          "not C28: sweep DNS lookup failure -> deny host (fetch policy, external)",
	"business/Form/form.go:load":                                              "C28 P3: public form load: actorOf (owner) read failure -> ErrNoForm; project read failure -> ErrNoForm",
	"business/GitHub/githubBusiness.go:LinkRepositoryToProject":               "not C28: sweep already linked only on duplicate key",
	"business/Guest/guestProject.go:postGuestComment":                         "C28 P4: guest comment on a task: task read failure -> ErrNotFound",
	"business/Import/provider/site.go:parsePrivateHosts":                      "not C28: sweep host parse",
	"business/LiveKit/transcriptBusiness.go:StoreCallLine":                    "C28 P2: transcript line store (agent): ResolveTranscriptSession read failure (redis/LiveKit) -> ErrNotInCall; line refused (possible lost line)",
	"business/MCPServer/authorize.go:AuthorizeToolCall":                       "C28 P5: MCP tool call authorize: token Validate read failure -> deny invalid or inactive credential",
	"business/MCPServer/oauth/oauth.go:Approve":                               "C28 P5: MCP OAuth approve: getClient read failure -> ErrRequestGone; takeRequest (read+delete) failure -> ErrRequestGone",
	"business/MCPServer/oauth/oauth.go:Consent":                               "C28 P5: MCP OAuth consent: getClient read failure -> ErrRequestGone",
	"business/MCPServer/oauth/oauth.go:chosenAgent":                           "C28 P5: MCP OAuth choose agent: agent read failure -> that agent no longer exists",
	"business/Marketplace/boardTemplates.go:installBoard":                     "not C28: sweep payload parse (400, documented)",
	"business/Marketplace/docTemplates.go:DocTemplate":                        "not C28: sweep payload parse",
	"business/Notification/dispatcher.go:isUserOnline":                        "not C28: sweep online probe fails -> treated offline (delivery fallback, not a refusal)",
	"business/Notification/schedule.go:weekProblem":                           "not C28: sweep pure Check",
	"business/Onboarding/onboarding.go:hasAnyProject":                         "not C28: sweep hasAnyProject false on failure = a UI hint, not a refusal",
	"business/Poll/pollBusiness.go:channelFor":                                "C28 P2: poll create/vote (channelFor): channel read failure -> ErrNoAccess",
	"business/RowQuery/runner.go:Runner.Run":                                  "C28 P3: tables row query (Run): Tables.Resolve access read failure -> ErrNotFound",
	"business/ScheduledMessage/scheduledMessage.go:loadUser":                  "not C28: sweep error returned to the job runner (retried); words misleading (sender not found)",
	"business/Scim/scimTokenBusiness.go:RevokeScimToken":                      "C28 P5: SCIM token revoke (admin route): exec failure -> ErrScimTokenNotFound; model already gives sql.ErrNoRows for the real no",
	"business/Scim/scimUsers.go:ReplaceUser":                                  "C28 P5: SCIM PUT user (IdP): same as 125",
	"business/Scim/scimUsers.go:SetActive":                                    "C28 P5: SCIM PATCH active (IdP): re-read failure after the change -> ErrScimUserNotFound (404 after a write that landed)",
	"business/SearchQuery/build.go:builder.dateClause":                        "not C28: sweep parse",
	"business/SearchQuery/build.go:builder.each":                              "not C28: sweep parse",
	"business/SearchQuery/build.go:builder.numberClause":                      "not C28: sweep parse",
	"business/SlackImport/dm_resolver.go:loadDMContext":                       "not C28: sweep error returned to its runner",
	"business/Webhook/webhookBusiness.go:TestWebhook":                         "C28 P4: webhook test route: webhook read failure -> webhook not found -> 400, no log",
	"business/Workflow/access.go:ownerAccess.allows":                          "not C28: sweep bool filter: read failure -> workflow skipped silently (log-only gap)",
	"business/Workflow/moderation.go:compiledWorkflow.moderateDeleteMessage":  "not C28: sweep error returned to the workflow runner",
	"business/Workflow/moderation.go:compiledWorkflow.moderateFlagToChannel":  "not C28: sweep error returned to the workflow runner",
	"controllers/AI/aiController.go:DeleteChatSession":                        "C28 P1: AI chat session delete route: any Delete error -> 404 Conversation not found, no log",
	"controllers/AI/goalCheckInController.go:DraftGoalCheckIn":                "C28 P1: goal check-in draft route: goalModel.Get read failure -> 404 That goal no longer exists.",
	"controllers/AI/inCallController.go:InCallAskStream":                      "C28 P1: in-call ask route: ConnectedCall failure (any) -> 403 You're not in this call. (pairs with 94)",
	"controllers/AI/nudgeController.go:setNudgeStatus":                        "not C28: sweep 404 only on exact nudge not found; else 400 (adjacent)",
	"controllers/ApiToken/apiTokenController.go:RevokeToken":                  "C28 P5: API token revoke route: any RevokeToken error -> 404 token not found, no log",
	"controllers/Auth/authController.go:EmailLogin":                           "C28 P5: email login route: user read failure -> 401 invalid email or password, no log",
	"controllers/Auth/totpController.go:AdminResetTwoFactor":                  "C28 P5: admin reset two-factor route: user read failure -> 404 no such user",
	"controllers/Board/boardController.go:UpdateBoard":                        "not C28: sweep pure SettingsRefusal of a loaded board",
	"controllers/Channel/channelAgentController.go:canViewChannel":            "C28 P2: channel AI teammate routes (canViewChannel): channel read failure -> false -> 403 Not Authorised",
	"controllers/Channel/channelController.go:MakeVideoChannelCall":           "C28 P2: channel huddle start route: channel read failure -> 403 Only people in the channel can join its huddle",
	"controllers/Channel/channelController.go:MarkChannelSeen":                "C28 P2: mark channel seen route: channel read failure -> 403 Not authorized",
	"controllers/Channel/channelController.go:StartVideoChannelCallRecording": "C28 P2: channel recording start route: channel read failure -> 403",
	"controllers/Channel/channelController.go:StopVideoChannelCallRecording":  "C28 P2: channel recording stop route: channel read failure -> 403",
	"controllers/Chat/chatController.go:DeleteChat":                           "C28 P2: delete huddle chat route: IsLivePost read failure -> 409 This call is still going on",
	"controllers/Chat/chatController.go:UpdateChatComment":                    "C28 P2: update chat reply route: comment read failure -> 404 That reply isn't in this conversation.",
	"controllers/Command/appController.go:GetApp":                             "C28 P6: get app route: GetApp read failure -> 404 App not found",
	"controllers/Command/appController.go:ServeAppIcon":                       "C28 P6: app icon route (low): attachment read failure -> 404 icon not found; file URL read failure -> 404",
	"controllers/Conversation/broadcasts.go:GetMentionables":                  "not C28: sweep nested answerFailure for err (right shape)",
	"controllers/EntityLink/entityLinkController.go:AddLink":                  "C28 P3: add entity link route: canEditSource err discarded (ok, _ :=) -> 403 Not Authorised; CanReadRef read failure -> 403 Not Authorised",
	"controllers/EntityLink/entityLinkController.go:GetRefLinks":              "C28 P3: ref links route: CanReadRef read failure -> 403",
	"controllers/EntityLink/entityLinkController.go:RemoveLink":               "C28 P3: remove entity link route: canEditSource err discarded -> 403",
	"controllers/GitHub/githubController.go:HandleUpdateAutomationRules":      "C28 P4: GitHub automation rules route: link read failure -> 404 Link not found",
	"controllers/Guest/guestBoardLinks.go:ChangeResourceGuestLink":            "C28 P4: guest board link change route: guest link read failure -> 404 That link isn't here any more.",
	"controllers/Guest/guestController.go:RevokeResourceGuestLink":            "C28 P4: guest link revoke route: link read failure -> 404 That link isn't here any more.",
	"controllers/Guest/guestController.go:mayShare":                           "C28 P4: guest share check (mayShare board): board read failure -> 404 Board not found; channel read failure -> 404 Channel not found; project read failure -> 404",
	"controllers/Guest/guestThread.go:DocClientReview":                        "C28 P4: guest doc client review route: docDecisionOf read failure -> 404 That doc isn't here.",
	"controllers/Guest/guestThread.go:GuestThread":                            "C28 P4: guest thread route: docDecisionOf read failure is logged but still answered 404 That doc isn't here. (LOGGED-4XX)",
	"controllers/Import/importController.go:HandleDeleteStagedZip":            "C28 P4: import delete staged zip route: GetJob read failure -> 404",
	"controllers/Import/importController.go:HandleFinalizeUpload":             "C28 P4: import finalize upload route: GetJob read failure -> 404 job not found",
	"controllers/Import/importController.go:HandleGetJob":                     "C28 P4: import get job route: GetJob read failure -> 404",
	"controllers/Import/importController.go:HandlePlan":                       "C28 P4: import plan route: GetJob read failure -> 404",
	"controllers/Import/importController.go:HandleRetryFailedChunks":          "C28 P4: import retry chunks route: GetJob read failure -> 404",
	"controllers/Import/importController.go:HandleRun":                        "C28 P4: import run route: GetJob read failure -> 404",
	"controllers/LiveKit/livekitController.go:ReportTranscriptionCapability":  "C28 P2: transcription capability route: ResolveTranscriptSession failure (any) -> 403 not_in_call",
	"controllers/Post/postController.go:DeletePost":                           "C28 P2: delete post route (huddle): IsLivePost read failure -> 409 This call is still going on",
	"controllers/Scim/scimTokenController.go:RevokeScimTokenHandler":          "C28 P5: SCIM token revoke route: any error -> 404 (pairs with 124)",
	"controllers/SlackImport/slackImportController.go:HandleDeleteStagedZip":  "C28 P4: Slack import job routes: GetJob read failure -> 404 job not found",
	"controllers/SlackImport/slackImportController.go:HandleFinalizeUpload":   "C28 P4: Slack import job routes: GetJob read failure -> 404 job not found",
	"controllers/SlackImport/slackImportController.go:HandleGetJob":           "C28 P4: Slack import job routes: GetJob read failure -> 404 job not found",
	"controllers/SlackImport/slackImportController.go:HandlePlan":             "C28 P4: Slack import plan route: GetJob read failure -> 404 job not found",
	"controllers/SlackImport/slackImportController.go:HandleRun":              "C28 P4: Slack import job routes: GetJob read failure -> 404 job not found",
	"controllers/TaskField/taskFieldController.go:SetTaskField":               "C28 P3: set task field route: task read failure -> 404",
	"controllers/TaskStatus/taskStatusController.go:accessTo":                 "C28 P3: task status routes (accessTo): project read failure -> 404 Project not found.",
	"controllers/Thread/threadController.go:LinkThreadTask":                   "C28 P3: link thread to task route: task read failure -> 404 That task isn't here.",
	"controllers/User/fileAccess.go:ServeAvatar":                              "C28 P2: avatar route (low): attachment read failure -> 404 That picture isn't there.",
	"controllers/User/userController.go:UpdateUserGroupChatNotification":      "C28 P2: group chat notification setting route: dm read failure -> 403 Not Authorised",
	"controllers/V1/direct.go:CreateTaskV1":                                   "C28 P3: V1 API create task: project read failure -> 404 project not found or you don't have access",
	"controllers/V1/direct.go:ListProjectsV1":                                 "not C28: sweep 500: refuse() writes a 500/503 failure, not a refusal",
	"controllers/V1/direct.go:ListTasksV1":                                    "not C28: sweep filter parse 400",
	"controllers/V1/direct.go:SearchV1":                                       "not C28: sweep 500: refuse() writes a 500 failure, not a refusal",
	"controllers/V1/direct.go:UpdateTaskStatusV1":                             "C28 P3: V1 API update task status: task read failure -> 404 task not found or you don't have access",
	"controllers/V1/docs.go:CreateDocV1":                                      "not C28: sweep decode",
	"controllers/Webhook/webhookController.go:HandleUpdateWebhook":            "not C28: sweep 404 only on the text webhook not found (business source counted separately)",
	"middleware/apiToken.go:verifyToken":                                      "C28 P5: API token / CalDAV token middleware: LOGGED-4XX: Validate failure logged, answered 401 could not validate token; token owner read failure -> 401 token owner is not an active user, no log; owner Dgraph read failure -> 401 token ow...",
}
