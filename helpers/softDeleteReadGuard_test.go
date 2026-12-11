package helpers

// Every read of a soft-deleted record says which rows it wants, and a list of
// people never offers a deactivated one.
//
// WHY THIS EXISTS. Every delete here is soft: the row stays, marked by its
// deleted_at (Postgres) or <prefix>_deleted_at (Dgraph). So every read has to
// say "live rows only", and one that forgets shows what was taken away. The
// two-month bug audit (24 Nov 2026) found such reads:
//   - V-1482, V-1489: the people pickers (/user/allUsers behind the @mention,
//     new-DM, goal-owner and person-cell pickers; the add-to-team, project,
//     channel and DM pickers) and the team and project member lists offered a
//     deactivated member. GetDgraphUsersFirst even selected user_deleted_at,
//     which filters nothing;
//   - V-1490: the table editors list showed a deactivated person.
//
// Two rules, over the repository's non-test Go, with each query judged WHOLE:
// a query built from pieces (a + chain, fmt.Sprintf with its arguments put
// back in place, a local built with = and +=, a package const, a one-return
// string func) is rendered into one text first.
//
//	(a) A SELECT that reads a soft-delete table names its deletion filter
//	    (alias.deleted_at, softDelete.Live("alias"), or a bare deleted_at when
//	    the table has no alias), and a DQL root on a soft-delete prefix names
//	    <prefix>_deleted_at. Otherwise it is in srgBaseline with its reason.
//	(b) A DQL that lists people (a has(user_uuid) or type(User) root, or one
//	    of srgPeopleEdges expanded) puts user_deleted_at INSIDE that root's or
//	    edge's @filter. Selecting it is not enough. Otherwise srgPeopleBaseline.
//
// The soft-delete tables come from the migrations (a table that has a
// deleted_at column), the Dgraph prefixes and types from the schema in
// initializers/dgraphInit. A baseline entry is keyed "path func table" (rule
// a; a Dgraph prefix reads "dgraph:<prefix>") or "path func edge" (rule b), and
// its reason starts with a class from srgClasses. An entry that no longer
// matches a read fails, so the baselines only shrink; a floor on what the scan
// judged keeps it from going blind.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// srgClasses are the reasons a read may name no deletion filter.
var srgClasses = []string{
	"byid:",           // reads the record(s) it was handed by id; the caller chose them
	"write:",          // part of a write (insert, update, upsert, delete) addressed by key
	"uniqueness:",     // a name or address stays taken while a deleted row holds it
	"purge:",          // a sweep or purge that is about deleted rows
	"backfill:",       // a one-off backfill, repair or reindex over every row
	"caller-filters:", // the filter arrives from the caller (an argument or a variable)
	"intended:",       // deleted rows are wanted (trash, restore, history, audit)
	"followup: C3b;",  // a people list still to triage (BUGHUNT-LEAD-2's C3b): it can only shrink
}

// srgFollowups is how many people lists wait for C3b. It only comes down:
// a new list can't be parked there, and each one C3b settles lowers it.
const srgFollowups = 16

// srgPeopleEdges are the Dgraph edges that point at people.
var srgPeopleEdges = regexp.MustCompile(`(^|[^~\w])(ch_moderators|ch_members|dm_participants|doc_editing_users|doc_reading_users|doc_commenting_users|doc_full_access_users|board_editing_users|board_reading_users|board_commenting_users|board_owning_users|task_assignee|event_participants|cal_event_with|team_members|team_admins|project_members|project_admins|mention_users)\s*(@filter\(|\(|\{|@)`)

var srgPeopleRoot = regexp.MustCompile(`func:\s*(has\(\s*<?user_uuid>?\s*\)|type\(\s*<?User>?\s*\))`)

// Floors: on 24 Nov 2026 the scan judged 623 Postgres reads and 325 Dgraph
// roots of soft-delete records and 147 people lists, over 80 soft-delete
// tables; well under that means it went blind.
const (
	srgFloorPG     = 560
	srgFloorDQL    = 290
	srgFloorPeople = 130
	srgFloorTables = 72
)

// srgSoftTables are the Postgres tables with a deleted_at column, as the
// migrations leave them.
func srgSoftTables(t *testing.T) map[string]bool {
	t.Helper()
	create := regexp.MustCompile(`^create table (?:if not exists )?(?:public\.)?"?(\w+)"?`)
	alter := regexp.MustCompile(`^alter table (?:if exists )?(?:only )?(?:public\.)?"?(\w+)"?`)
	drop := regexp.MustCompile(`^drop table (?:if exists )?([\w", .]+)`)
	addCol := regexp.MustCompile(`\badd (?:column )?(?:if not exists )?"?deleted_at\b`)
	dropCol := regexp.MustCompile(`\bdrop (?:column )?(?:if exists )?"?deleted_at\b`)
	rename := regexp.MustCompile(`\brename to "?(\w+)"?`)
	col := regexp.MustCompile(`(^|[(,\s])"?deleted_at"?\s`)
	tables := map[string]bool{}
	for _, f := range mlRead(t, "../migrations") {
		for _, st := range strings.Split(f.sql, ";") {
			s := strings.ToLower(strings.Join(strings.Fields(st), " "))
			if m := create.FindStringSubmatch(s); m != nil {
				if col.MatchString(s) {
					tables[m[1]] = true
				}
			} else if m := alter.FindStringSubmatch(s); m != nil {
				switch {
				case addCol.MatchString(s):
					tables[m[1]] = true
				case dropCol.MatchString(s):
					delete(tables, m[1])
				}
				if r := rename.FindStringSubmatch(s); r != nil && tables[m[1]] && !strings.Contains(s, " rename column ") {
					delete(tables, m[1])
					tables[r[1]] = true
				}
			} else if m := drop.FindStringSubmatch(s); m != nil {
				for _, n := range strings.Split(m[1], ",") {
					delete(tables, strings.Trim(strings.TrimSpace(strings.Fields(n + " x")[0]), `"`))
				}
			}
		}
	}
	return tables
}

// srgDgraph reads the soft-delete prefixes (every <prefix>_deleted_at) and
// which type each belongs to from the Dgraph schema.
func srgDgraph(t *testing.T) (prefixes []string, types map[string]string) {
	t.Helper()
	b, err := os.ReadFile("../initializers/dgraphInit/connectDgraphDB.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, m := range regexp.MustCompile(`\b(\w+)_deleted_at:\s*dateTime`).FindAllStringSubmatch(s, -1) {
		prefixes = append(prefixes, m[1])
	}
	// The longest prefix first, so cal_event_ wins over event_.
	sort.Slice(prefixes, func(i, j int) bool { return len(prefixes[i]) > len(prefixes[j]) })
	types = map[string]string{}
	for _, m := range regexp.MustCompile(`type (\w+) \{([^}]*)\}`).FindAllStringSubmatch(s, -1) {
		for _, p := range prefixes {
			if regexp.MustCompile(`\b` + p + `_deleted_at\b`).MatchString(m[2]) {
				types[m[1]] = p
				break
			}
		}
	}
	return prefixes, types
}

// srgScan holds what the scan knows about the source: package-level values
// and one-return funcs, for rendering a query whole.
type srgScan struct {
	fset     *token.FileSet
	pkgConst map[string]map[string]ast.Expr      // dir -> name -> value
	pkgFuncs map[string]map[string]*ast.FuncDecl // dir -> name -> func
	anyFuncs map[string][]*ast.FuncDecl          // name -> every func or method so named
	anyConst map[string][]ast.Expr               // name -> every package-level value so named
	funcDir  map[*ast.FuncDecl]string
	tables   map[string]bool
	prefixes []string
	types    map[string]string
	// What was judged, for the floors.
	nPG, nDQL, nPeople int
	// Hits: key -> first "path:line"; texts: key -> the query, for SRG_PRINT.
	hitsA, hitsB, texts map[string]string
}

func newSrgScan(tables map[string]bool, prefixes []string, types map[string]string) *srgScan {
	return &srgScan{fset: token.NewFileSet(), pkgConst: map[string]map[string]ast.Expr{}, pkgFuncs: map[string]map[string]*ast.FuncDecl{},
		anyFuncs: map[string][]*ast.FuncDecl{}, anyConst: map[string][]ast.Expr{}, funcDir: map[*ast.FuncDecl]string{},
		tables: tables, prefixes: prefixes, types: types, hitsA: map[string]string{}, hitsB: map[string]string{}, texts: map[string]string{}}
}

// add indexes one parsed file of the package in dir.
func (sc *srgScan) add(dir string, f *ast.File) {
	if sc.pkgConst[dir] == nil {
		sc.pkgConst[dir] = map[string]ast.Expr{}
		sc.pkgFuncs[dir] = map[string]*ast.FuncDecl{}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if vs, ok := s.(*ast.ValueSpec); ok {
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							sc.pkgConst[dir][n.Name] = vs.Values[i]
							sc.anyConst[n.Name] = append(sc.anyConst[n.Name], vs.Values[i])
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil {
				sc.pkgFuncs[dir][d.Name.Name] = d
			}
			sc.anyFuncs[d.Name.Name] = append(sc.anyFuncs[d.Name.Name], d)
			sc.funcDir[d] = dir
		}
	}
}

// srgRepo parses the repository's non-test Go (path relative to the repo).
func srgRepo(t *testing.T, sc *srgScan) map[string]*ast.File {
	t.Helper()
	files := map[string]*ast.File{}
	err := filepath.Walk("..", func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch n := info.Name(); {
			case p != ".." && strings.HasPrefix(n, "."), n == "vendor", n == "node_modules", n == "data", n == "tests", n == "scripts":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(sc.fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("..", p)
		files[filepath.ToSlash(rel)] = f
		sc.add(filepath.Dir(rel), f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

type srgRenderer struct {
	sc     *srgScan
	dir    string
	locals map[string][]ast.Expr
	depth  int
}

var srgVerb = regexp.MustCompile(`%[-+# 0-9.*]*[a-zA-Z%]`)

// render writes an expression out as the text it builds. A piece it inlines
// is wrapped in ⟪name:…⟫, a piece it can't read is ⟪its source⟫.
func (r *srgRenderer) render(e ast.Expr) string {
	if r.depth > 6 {
		return "⟪…⟫"
	}
	r.depth++
	defer func() { r.depth-- }()
	sc := r.sc
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			if s, err := strconv.Unquote(e.Value); err == nil {
				return s
			}
		}
		return e.Value
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return r.render(e.X) + r.render(e.Y)
		}
	case *ast.ParenExpr:
		return r.render(e.X)
	case *ast.SelectorExpr:
		if vs := sc.anyConst[e.Sel.Name]; len(vs) == 1 {
			sub := &srgRenderer{sc: sc, locals: map[string][]ast.Expr{}, depth: r.depth}
			return "⟪" + srgText(e) + ":" + sub.render(vs[0]) + "⟫"
		}
	case *ast.Ident:
		if vs, ok := r.locals[e.Name]; ok {
			var b strings.Builder
			for _, v := range vs {
				b.WriteString(r.render(v))
			}
			return "⟪" + e.Name + ":" + b.String() + "⟫"
		}
		if v, ok := sc.pkgConst[r.dir][e.Name]; ok {
			return "⟪" + e.Name + ":" + r.render(v) + "⟫"
		}
	case *ast.CallExpr:
		name := srgText(e.Fun)
		if strings.HasSuffix(name, "Sprintf") && len(e.Args) > 0 {
			// The arguments go back where their verbs are.
			args := e.Args[1:]
			return srgVerb.ReplaceAllStringFunc(r.render(e.Args[0]), func(v string) string {
				if v == "%%" {
					return "%"
				}
				if len(args) == 0 {
					return "⟪?⟫"
				}
				a := args[0]
				args = args[1:]
				return r.render(a)
			})
		}
		// A same-package func whose last statement returns one expression.
		if fd, ok := sc.pkgFuncs[r.dir][name]; ok && fd.Body != nil && len(fd.Body.List) > 0 {
			if ret, ok := fd.Body.List[len(fd.Body.List)-1].(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
				return "⟪" + name + "():" + r.render(ret.Results[0]) + "⟫"
			}
		}
		// Another package's func, when only one so named returns a string.
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			var hit *ast.FuncDecl
			n := 0
			for _, fd := range sc.anyFuncs[sel.Sel.Name] {
				if fd.Body == nil || len(fd.Body.List) == 0 {
					continue
				}
				if ret, ok := fd.Body.List[len(fd.Body.List)-1].(*ast.ReturnStmt); ok && len(ret.Results) == 1 && srgStringish(ret.Results[0]) {
					hit = fd
					n++
				}
			}
			if n == 1 {
				ret := hit.Body.List[len(hit.Body.List)-1].(*ast.ReturnStmt)
				sub := &srgRenderer{sc: sc, dir: sc.funcDir[hit], locals: map[string][]ast.Expr{}, depth: r.depth}
				return "⟪" + srgText(e) + ":" + sub.render(ret.Results[0]) + "⟫"
			}
		}
	}
	return "⟪" + srgText(e) + "⟫"
}

// srgText is an expression's source, near enough: names, selectors and literals.
func srgText(e ast.Expr) string {
	var b strings.Builder
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			b.WriteString(n.Name)
		case *ast.SelectorExpr:
			b.WriteString(srgText(n.X) + "." + n.Sel.Name)
			return false
		case *ast.BasicLit:
			b.WriteString("(" + n.Value + ")")
		}
		return true
	})
	return b.String()
}

// srgStringish: a string literal, or a + chain or Sprintf with one in it.
func srgStringish(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit:
		return e.Kind == token.STRING
	case *ast.BinaryExpr:
		return e.Op == token.ADD && (srgStringish(e.X) || srgStringish(e.Y))
	case *ast.ParenExpr:
		return srgStringish(e.X)
	case *ast.CallExpr:
		if strings.HasSuffix(srgText(e.Fun), "Sprintf") && len(e.Args) > 0 {
			return srgStringish(e.Args[0])
		}
	}
	return false
}

// file judges every maximal string expression of one file, per func.
func (sc *srgScan) file(rel string, f *ast.File) {
	dir := filepath.Dir(rel)
	for _, d := range f.Decls {
		fname := "-"
		var body ast.Node = d
		if fd, ok := d.(*ast.FuncDecl); ok {
			if fd.Body == nil {
				continue
			}
			fname, body = fd.Name.Name, fd.Body
		}
		r := &srgRenderer{sc: sc, dir: dir, locals: map[string][]ast.Expr{}}
		ast.Inspect(body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
				for i, l := range as.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						if _, call := as.Rhs[i].(*ast.CallExpr); as.Tok == token.ADD_ASSIGN || srgStringish(as.Rhs[i]) || call {
							r.locals[id.Name] = append(r.locals[id.Name], as.Rhs[i])
						}
					}
				}
			}
			if vs, ok := n.(*ast.ValueSpec); ok {
				for i, id := range vs.Names {
					if i < len(vs.Values) && srgStringish(vs.Values[i]) {
						r.locals[id.Name] = append(r.locals[id.Name], vs.Values[i])
					}
				}
			}
			return true
		})
		seen := map[string]bool{}
		ast.Inspect(body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && len(as.Rhs) == 1 {
				if id, ok := as.Lhs[0].(*ast.Ident); ok && (len(r.locals[id.Name]) > 1 && srgStringish(as.Rhs[0]) || as.Tok == token.ADD_ASSIGN) {
					if !seen[id.Name] {
						seen[id.Name] = true
						sc.judge(rel, sc.fset.Position(as.Pos()).Line, fname, r.render(id))
					}
					return false
				}
			}
			e, ok := n.(ast.Expr)
			if !ok || !srgStringish(e) {
				return true
			}
			sc.judge(rel, sc.fset.Position(e.Pos()).Line, fname, r.render(e))
			return false
		})
	}
}

var (
	srgSelect = regexp.MustCompile(`(?i)\bselect\b`)
	srgFrom   = regexp.MustCompile(`(?i)\b(?:from|join)\s+([a-z_][a-z0-9_]*)(?:\s+(?:as\s+)?([a-z_][a-z0-9_]*))?`)
	srgRoot   = regexp.MustCompile(`func:\s*(\w+)\(\s*<?([a-zA-Z_.]+)>?`)
	srgBare   = regexp.MustCompile(`(^|[^.a-z_])deleted_at\b`)
	srgWords  = map[string]bool{"where": true, "join": true, "left": true, "right": true, "inner": true, "on": true, "group": true, "order": true,
		"limit": true, "using": true, "cross": true, "full": true, "natural": true, "union": true, "for": true, "offset": true, "having": true,
		"returning": true, "set": true, "and": true, "or": true, "lateral": true, "window": true}
)

func (sc *srgScan) hit(m map[string]string, rel string, line int, fname, what, txt string) {
	k := rel + " " + fname + " " + what
	if _, ok := m[k]; !ok {
		m[k] = rel + ":" + strconv.Itoa(line)
		sc.texts[k] = strings.Join(strings.Fields(txt), " ")
	}
}

// judge applies rules (a) and (b) to one rendered query.
func (sc *srgScan) judge(rel string, line int, fname, txt string) {
	low := strings.ToLower(txt)
	dql := strings.Contains(txt, "func:")
	// (a) Postgres.
	if !dql && srgSelect.MatchString(txt) {
		read := false
		for _, m := range srgFrom.FindAllStringSubmatch(low, -1) {
			tb, alias := m[1], m[2]
			if !sc.tables[tb] {
				continue
			}
			read = true
			if srgWords[alias] {
				alias = ""
			}
			ok := strings.Contains(low, tb+".deleted_at")
			if alias != "" {
				ok = ok || strings.Contains(low, alias+".deleted_at") || strings.Contains(low, `live("`+alias+`")`)
			} else {
				ok = ok || srgBare.MatchString(low) || strings.Contains(low, `live("")`)
			}
			if !ok {
				sc.hit(sc.hitsA, rel, line, fname, tb, txt)
			}
		}
		if read {
			sc.nPG++
		}
		return
	}
	if !dql {
		return
	}
	// (a) Dgraph roots.
	found := map[string]bool{}
	for _, m := range srgRoot.FindAllStringSubmatch(txt, -1) {
		switch fn, arg := m[1], m[2]; fn {
		case "uid":
		case "type":
			if p, ok := sc.types[arg]; ok {
				found[p] = true
			}
		default:
			for _, p := range sc.prefixes {
				if strings.HasPrefix(arg, p+"_") {
					found[p] = true
					break
				}
			}
		}
	}
	if len(found) > 0 {
		sc.nDQL++
	}
	for p := range found {
		if !strings.Contains(txt, p+"_deleted_at") {
			sc.hit(sc.hitsA, rel, line, fname, "dgraph:"+p, txt)
		}
	}
	// (b) People lists.
	for _, m := range srgPeopleRoot.FindAllStringIndex(txt, -1) {
		sc.nPeople++
		if !srgFiltersDeactivated(txt[m[1]:]) {
			sc.hit(sc.hitsB, rel, line, fname, "root", txt)
		}
	}
	for _, m := range srgPeopleEdges.FindAllStringSubmatchIndex(txt, -1) {
		edge := txt[m[4]:m[5]]
		if strings.HasSuffix(strings.TrimRight(txt[:m[4]], " \t\n"), "count(") {
			continue // a count says whether, it lists nobody
		}
		sc.nPeople++
		if !srgFiltersDeactivated(txt[m[5]:]) {
			sc.hit(sc.hitsB, rel, line, fname, edge, txt)
		}
	}
}

// srgLiveUser is a filter keeping deactivated people out: Live, or the
// "not gt(" / "not has(" it stands for. Naming user_deleted_at is not enough:
// dgraphquery.Deleted("user_deleted_at") lists the deactivated ones alone.
var srgLiveUser = regexp.MustCompile(`Live\("user_deleted_at"\)|not\s+(gt|has)\(\s*user_deleted_at`)

// srgFiltersDeactivated: the directives before the block that follows (up to
// its "{", or the end of the enclosing block) hold an @filter whose own
// parentheses keep deactivated people out (srgLiveUser).
func srgFiltersDeactivated(rest string) bool {
	depth := 0
	end := len(rest)
scan:
	for i, c := range rest {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case '{', '}':
			if depth <= 0 {
				end = i
				break scan
			}
		}
	}
	seg := rest[:end]
	for {
		i := strings.Index(seg, "@filter(")
		if i < 0 {
			return false
		}
		seg = seg[i+len("@filter("):]
		d, j := 1, 0
		for j < len(seg) && d > 0 {
			switch seg[j] {
			case '(':
				d++
			case ')':
				d--
			}
			j++
		}
		if srgLiveUser.MatchString(seg[:j]) {
			return true
		}
		seg = seg[j:]
	}
}

func srgRun(t *testing.T) *srgScan {
	t.Helper()
	prefixes, types := srgDgraph(t)
	sc := newSrgScan(srgSoftTables(t), prefixes, types)
	files := srgRepo(t, sc)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		sc.file(p, files[p])
	}
	if p := os.Getenv("SRG_PRINT"); p != "" {
		srgPrint(t, p, sc)
	}
	return sc
}

// srgPrint writes the hits as baseline lines, for a reviewer to give reasons.
func srgPrint(t *testing.T, path string, sc *srgScan) {
	var b strings.Builder
	b.WriteString("# tables " + strconv.Itoa(len(sc.tables)) + " pg " + strconv.Itoa(sc.nPG) + " dql " + strconv.Itoa(sc.nDQL) + " people " + strconv.Itoa(sc.nPeople) + "\n")
	for _, h := range []map[string]string{sc.hitsA, sc.hitsB} {
		keys := make([]string, 0, len(h))
		for k := range h {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(k + "\t" + h[k] + "\t" + sc.texts[k] + "\n")
		}
		b.WriteString("--\n")
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func srgCompare(t *testing.T, what string, hits map[string]string, base map[string]string) {
	t.Helper()
	var news, stale []string
	for k, at := range hits {
		if _, ok := base[k]; !ok {
			news = append(news, at+" ("+k+")")
		}
	}
	for k := range base {
		if _, ok := hits[k]; !ok {
			stale = append(stale, k)
		}
	}
	sort.Strings(news)
	sort.Strings(stale)
	if len(news) > 0 {
		t.Errorf("%d %s:\n  %s", len(news), what, strings.Join(news, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("%d baseline entries match no read any more; take them out (the baseline only shrinks):\n  %s", len(stale), strings.Join(stale, "\n  "))
	}
}

func TestSoftDeleteReadsNameTheirFilter(t *testing.T) {
	sc := srgRun(t)
	if n := len(sc.tables); n < srgFloorTables {
		t.Fatalf("the migrations give %d soft-delete tables, under the floor %d: the table reader went blind", n, srgFloorTables)
	}
	if sc.nPG < srgFloorPG || sc.nDQL < srgFloorDQL {
		t.Fatalf("judged %d Postgres reads and %d Dgraph roots of soft-delete records, under the floors %d and %d: the scan went blind", sc.nPG, sc.nDQL, srgFloorPG, srgFloorDQL)
	}
	srgCompare(t, "reads of soft-delete records name no deletion filter: say live rows only "+
		"(softDelete.Live(\"alias\"), dgraphquery.Live(\"<prefix>_deleted_at\")), or add a srgBaseline entry with a reason class", sc.hitsA, srgBaseline)
}

func TestPeopleListsLeaveDeactivatedMembersOut(t *testing.T) {
	sc := srgRun(t)
	if sc.nPeople < srgFloorPeople {
		t.Fatalf("judged %d people lists, under the floor %d: the scan went blind", sc.nPeople, srgFloorPeople)
	}
	srgCompare(t, "people lists don't leave deactivated members out: put dgraphquery.Live(\"user_deleted_at\") "+
		"INSIDE the root's or edge's @filter (selecting user_deleted_at filters nothing), or add a srgPeopleBaseline entry with a reason class", sc.hitsB, srgPeopleBaseline)
}

func TestSoftDeleteReadReasonsNameAClass(t *testing.T) {
	followups := 0
	for _, why := range srgPeopleBaseline {
		if strings.HasPrefix(why, "followup:") {
			followups++
		}
	}
	for _, why := range srgBaseline {
		if strings.HasPrefix(why, "followup:") {
			t.Errorf("%q: followup is for people lists (srgPeopleBaseline) only", why)
		}
	}
	switch {
	case followups > srgFollowups:
		t.Errorf("%d people lists wait for C3b, more than %d: a new people list can't be parked there; filter it", followups, srgFollowups)
	case followups < srgFollowups:
		t.Errorf("%d people lists wait for C3b, fewer than %d: lower srgFollowups to %d", followups, srgFollowups, followups)
	}
	for _, base := range []map[string]string{srgBaseline, srgPeopleBaseline} {
		for k, why := range base {
			ok := false
			for _, c := range srgClasses {
				ok = ok || strings.HasPrefix(why, c) && len(strings.TrimSpace(why)) > len(c)
			}
			if !ok {
				t.Errorf("%s: the reason %q starts with none of %v, or says nothing after it", k, why, srgClasses)
			}
		}
	}
}

// The rules bite: each case is a query the rules must judge as stated.
func TestSoftDeleteReadGuardCatchesTheFixtures(t *testing.T) {
	src := `package x
import "fmt"
const live = "not gt(user_deleted_at, \"1970-01-01T00:00:00Z\")"
func Selected() string { return "q(func: has(user_uuid)) { user_uuid user_deleted_at }" }
func Filtered() string { return "q(func: has(user_uuid)) @filter(" + dgraphquery.Live("user_deleted_at") + ") { user_uuid }" }
func ByConst() string { return "q(func: eq(team_uuid, $id)) @filter(not gt(team_deleted_at, $e)) { team_members @filter(" + live + ") { user_uuid } }" }
func AdminsOpen() string { return "q(func: eq(team_uuid, $id)) @filter(not gt(team_deleted_at, $e)) { team_admins { user_uuid } team_members @filter(" + live + ") { user_uuid } }" }
func Counted() string { return "q(func: eq(team_uuid, $id)) @filter(not gt(team_deleted_at, $e)) { n: count(team_members @filter(uid($u))) }" }
func Formatted() string { return fmt.Sprintf("q(func: eq(project_uuid, $id)) @filter(%s) { project_members @filter(%s) { user_uuid } }", dgraphquery.Live("project_deleted_at"), dgraphquery.Live("user_deleted_at")) }
func NoRootFilter() string { return "q(func: eq(task_uuid, $id)) { task_name }" }
func PGOpen() string { return "SELECT id FROM booking_pages bp WHERE bp.slug = $1" }
func PGLive() string { return "SELECT id FROM booking_pages bp WHERE bp.slug = $1 AND " + softDelete.Live("bp") }
func Departed() string { return "q(func: has(user_uuid)) @filter(" + dgraphquery.Deleted("user_deleted_at") + ") { user_uuid }" }
func PGBare() string { q := "SELECT id FROM booking_pages WHERE slug = $1"; q += " AND deleted_at IS NULL"; return q }
`
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	sc := newSrgScan(map[string]bool{"booking_pages": true}, []string{"project", "user", "team", "task"}, map[string]string{"User": "user"})
	sc.add("x", f)
	sc.file("x/x.go", f)
	wantA := map[string]bool{"x/x.go NoRootFilter dgraph:task": true, "x/x.go PGOpen booking_pages": true,
		"x/x.go Selected dgraph:user": false, "x/x.go Filtered dgraph:user": false}
	wantB := map[string]bool{"x/x.go Selected root": true, "x/x.go AdminsOpen team_admins": true, "x/x.go Departed root": true,
		"x/x.go Filtered root": false, "x/x.go ByConst team_members": false, "x/x.go AdminsOpen team_members": false,
		"x/x.go Counted team_members": false, "x/x.go Formatted project_members": false}
	for k, want := range wantA {
		if _, got := sc.hitsA[k]; got != want {
			t.Errorf("rule (a) on %s: flagged %v, want %v", k, got, want)
		}
	}
	for k, want := range wantB {
		if _, got := sc.hitsB[k]; got != want {
			t.Errorf("rule (b) on %s: flagged %v, want %v", k, got, want)
		}
	}
	if len(sc.hitsA) != 2 || len(sc.hitsB) != 3 {
		t.Errorf("flagged %v and %v, want exactly the ones above (two for rule (a), three for rule (b))", sc.hitsA, sc.hitsB)
	}
}

// srgBaseline: rule (a)'s reads that name no deletion filter, with why.
var srgBaseline = map[string]string{
	"business/Chat/durable.go chatSentBefore messages":                                                   "byid: reads the messages row(s) it is handed by id; the caller chose them",
	"business/Chat/durable.go takeBackChat messages":                                                     "write: part of a write addressed by key",
	"business/Import/rollback.go softDeleteExternalUsers chats":                                          "write: part of a write addressed by key",
	"business/Import/rollback.go softDeleteExternalUsers comments":                                       "write: part of a write addressed by key",
	"business/Import/rollback.go softDeleteExternalUsers posts":                                          "write: part of a write addressed by key",
	"business/Import/rollback.go softDeleteExternalUsers tasks":                                          "write: part of a write addressed by key",
	"business/Post/durable.go sentBefore messages":                                                       "byid: reads the messages row(s) it is handed by id; the caller chose them",
	"business/SlackImport/rollback.go softDeleteExternalUsers chats":                                     "write: part of a write addressed by key",
	"business/SlackImport/rollback.go softDeleteExternalUsers comments":                                  "write: part of a write addressed by key",
	"business/SlackImport/rollback.go softDeleteExternalUsers posts":                                     "write: part of a write addressed by key",
	"domain/Attachment/attachmentDomian.go - attachments":                                                "byid: reads the attachments row(s) it is handed by id; the caller chose them",
	"domain/Attachment/attachmentDomian.go BulkArchiveAttachmentsInDgraph dgraph:attachment":             "byid: reads the attachment it is handed by id; the caller chose it",
	"domain/Attachment/attachmentDomian.go BulkRestoreAttachmentsInDgraph dgraph:attachment":             "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Attachment/attachmentDomian.go UpdateDgraphAttachment dgraph:attachment":                     "byid: reads the attachment it is handed by id; the caller chose it",
	"domain/Attachment/attachmentPurge.go DeleteAttachmentsEverywhere dgraph:attachment":                 "byid: reads the attachment it is handed by id; the caller chose it",
	"domain/Attachment/link.go LinkFile dgraph:attachment":                                               "byid: reads the attachment it is handed by id; the caller chose it",
	"domain/Attachment/link.go WriteFileNode dgraph:attachment":                                          "byid: reads the attachment it is handed by id; the caller chose it",
	"domain/Board/boardDomain.go CreateBoardCommentInDgraph dgraph:board":                                "byid: reads the board it is handed by id; the caller chose it",
	"domain/Board/boardDomain.go CreateBoardCommentInDgraph dgraph:comment":                              "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Board/boardDomain.go CreateOrUpdateDgraphBoard dgraph:board":                                 "byid: reads the board it is handed by id; the caller chose it",
	"domain/Board/boardDomain.go GetSystemBoardByUUID dgraph:board":                                      "byid: reads the board it is handed by id; the caller chose it",
	"domain/Board/boardDomain.go SoftDeleteBoardCommentInDgraph dgraph:comment":                          "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Board/boardsOwned.go BoardsOwnedBy dgraph:user":                                              "byid: reads the user it is handed by id; the caller chose it",
	"domain/Board/boardsOwned.go BoardsOwnedCounts dgraph:user":                                          "byid: reads the user it is handed by id; the caller chose it",
	"domain/Board/boardsOwned.go HandOnBoard dgraph:board":                                               "byid: reads the board it is handed by id; the caller chose it",
	"domain/Board/boardsOwned.go HandOnBoard dgraph:user":                                                "byid: reads the user it is handed by id; the caller chose it",
	"domain/Board/retention.go BoardUUIDsInGraph dgraph:board":                                           "byid: reads the board it is handed by id; the caller chose it",
	"domain/Board/retention.go CountTrashedBoardsBefore dgraph:board":                                    "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Board/retention.go heldBoardsQuery dgraph:user":                                              "byid: reads the user it is handed by id; the caller chose it",
	"domain/Board/retention.go trashedBoardsFilter dgraph:user":                                          "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Booking/bookingQueries.go - booking_pages":                                                   "byid: reads the booking_pages row(s) it is handed by id; the caller chose them",
	"domain/Calendar/eventDomain.go CreateOrUpdateDgraphEvent dgraph:event":                              "byid: reads the event it is handed by id; the caller chose it",
	"domain/Calendar/eventDomain.go GetDgraphEventsByUserId dgraph:user":                                 "byid: reads the user it is handed by id; the caller chose it",
	"domain/CalendarV2/rangeDomain.go - events":                                                          "caller-filters: its filter is the same-file constant liveInWindow (e.deleted_at IS NULL), past the renderer's depth",
	"domain/CalendarV2/syncDomain.go - events":                                                           "intended: a sync pushes trashed events and changed instances too (e.deleted_at IS NULL only for never-synced events)",
	"domain/EntityLink/links.go EventLinks dgraph:cal_event":                                             "byid: reads the events it is handed by uuid; the calendar chose them (its store reads apply the deleted filter)",
	"domain/Channel/channelDomain.go GetChannelAllRecordingList dgraph:ch":                               "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Channel/channelDomain.go GetChannelRecordingTranscript dgraph:ch":                            "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Channel/channelDomain.go GetDgraphChannelInfoByUUIDAndModeratorInfo dgraph:ch":               "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Channel/channelDomain.go TakenChannelNames channels":                                         "uniqueness: asks whether a channels row already holds the value, deleted ones included",
	"domain/Channel/channelDomain.go writeDgraphChannelDel dgraph:ch":                                    "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Channel/channelList.go channelListQuery dgraph:ch":                                           "caller-filters: the filter comes from the caller (an argument or a variable)",
	"domain/Chat/chatDomain.go BulkArchiveChatsInDgraph dgraph:chat":                                     "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Chat/chatDomain.go BulkRestoreChatsInDgraph dgraph:chat":                                     "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Chat/chatDomain.go CreateDgraphChat dgraph:chat":                                             "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Chat/chatDomain.go GetUserChatListWithLatestChat dgraph:user":                                "byid: reads the user it is handed by id; the caller chose it",
	"domain/Chat/chatDomain.go GetUserGroupChatListWithSearchText dgraph:user":                           "byid: reads the user it is handed by id; the caller chose it",
	"domain/Chat/chatDomain.go GetUserListWithLatestChatWithUserIdAndSearchText dgraph:user":             "byid: reads the user it is handed by id; the caller chose it",
	"domain/Chat/chatDomain.go UpdateDgraphChat dgraph:chat":                                             "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Chat/copied.go LinkReplyTo dgraph:chat":                                                      "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Chat/dmList.go DMPage dgraph:user":                                                           "byid: reads the user it is handed by id; the caller chose it",
	"domain/Chat/groupingLookup.go CurrentGroupingIDsOfChats dgraph:chat":                                "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Comment/chatThread.go GetChatThreadRepliers dgraph:chat":                                     "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Comment/chatThread.go LastRepliesBy dgraph:chat":                                             "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Comment/chatThread.go LastRepliesBy dgraph:post":                                             "byid: reads the post it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateDgraphCommentInADoc dgraph:comment":                           "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateDgraphCommentInADoc dgraph:doc":                               "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateDgraphCommentInAPost dgraph:comment":                          "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateDgraphCommentInAPost dgraph:post":                             "byid: reads the post it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateDgraphCommentInATask dgraph:comment":                          "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateDgraphCommentInATask dgraph:task":                             "byid: reads the task it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateOrUpdateCommentInChat dgraph:chat":                            "byid: reads the chat it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go CreateOrUpdateCommentInChat dgraph:comment":                         "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go GetDgraphDocCommentInfoByUUID dgraph:comment":                       "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go GetDgraphPostCommentInfoByUUID dgraph:comment":                      "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go GetDgraphPostCommentsInfoByUUID dgraph:post":                        "byid: reads the post it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go GetDgraphTaskCommentInfoByUUID dgraph:comment":                      "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go GetDgraphTaskCommentUUIDsInfo dgraph:task":                          "byid: reads the task it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go UpdateDgraphCommentAndResetMentions dgraph:comment":                 "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go UpdateDgraphCommentInAPost dgraph:comment":                          "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentDomain.go getDgraphCommentInfo dgraph:comment":                                "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/commentText.go GetCommentForTelling dgraph:comment":                                  "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/replyCopy.go GetReplyCopy dgraph:comment":                                            "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/replyCopy.go LinkReplyCopy dgraph:comment":                                           "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Comment/replyCopy.go LinkReplyCopy dgraph:post":                                              "byid: reads the post it is handed by id; the caller chose it",
	"domain/Comment/taskCommentOwners.go TaskCommentOwnersPage dgraph:comment":                           "backfill: a paged pass over every task comment's owner, deleted ones included",
	"domain/Conversation/graph.go GraphPage dgraph:ch":                                                   "backfill: a paged pass over every channel and DM, for the conversation index rebuild",
	"domain/Conversation/people.go ChannelNode dgraph:ch":                                                "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Conversation/people.go ChannelPeople dgraph:ch":                                              "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Conversation/people.go ChannelPeopleAmong dgraph:ch":                                         "byid: reads the ch it is handed by id; the caller chose it",
	"domain/DataTable/editRules.go - data_table_rows":                                                    "byid: reads the data_table_rows row(s) the write names; the write chose them",
	"domain/DataTable/queryState.go - data_tables":                                                       "byid: reads the data_tables row(s) it is handed by id; the caller chose them",
	"domain/DataTable/softDeleteTables.go - data_table_rows":                                             "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"domain/Doc/docAccess.go DocTitles dgraph:doc":                                                       "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docAccess.go GetDocAccessRows dgraph:doc":                                                "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docAccess.go PeopleByUUID dgraph:user":                                                   "byid: reads the user it is handed by id; the caller chose it",
	"domain/Doc/bodyMentions.go - dgraph:doc":                                                            "byid: the doc a body was saved in, by its uuid; its Mention node is kept whether or not it is in the trash, as a deleted post's is",
	"domain/Doc/bodyMentions.go usersOf dgraph:user":                                                     "byid: the people a body mentions, by uuid; a removed member's mention is kept as a post's is, and the notice reader checks who may see it",
	"domain/Doc/bodyMentions.go MoveDocMentions dgraph:doc":                                              "byid: the move copies each doc's kept mentions whether or not the doc is in the trash, so a restored doc's next save tells only whom it adds",
	"domain/Doc/bodyMentions.go MoveDocMentions dgraph:user":                                             "byid: the move copies the people Postgres kept, by uuid, removed members too, as their rows had them",
	"domain/Doc/docAccess.go accessPreludeByUUID dgraph:user":                                            "byid: reads the user it is handed by id; the caller chose it",
	"domain/Doc/docAccess.go accessPreludeFrom dgraph:doc":                                               "byid: the docs in the viewer's live projects and teams (filtered above), read by space id for the space id only",
	"domain/Doc/docAccessWrite.go WriteDocAccess dgraph:doc":                                             "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docAccessWrite.go WriteDocAccess dgraph:team":                                            "byid: reads the team it is handed by id; the caller chose it",
	"domain/Doc/docAudience.go GetDocReferences dgraph:doc":                                              "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docAudience.go SetDocReferences dgraph:doc":                                              "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docDomain.go GetBasicDgraphDocByUUID dgraph:doc":                                         "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docDomain.go GetDgraphDocByUUIDOnlyEditingInfo dgraph:doc":                               "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docDomain.go GetDocAccessPage dgraph:doc":                                                "backfill: the embedding access backfill's paged pass over every doc (business/Doc/embeddingAccessBackfill.go)",
	"domain/Doc/docDomain.go GetDocBodyPage dgraph:doc":                                                  "backfill: RepairDocs' paged pass over every doc page, deleted ones included (business/Doc/docRepair.go)",
	"domain/Doc/docDomain.go GetDocsReadAccessFor dgraph:doc":                                            "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docDomain.go docMoveRequest dgraph:doc":                                                  "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docHost.go HostOfDoc dgraph:doc":                                                         "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docHost.go hostedDocRequest dgraph:doc":                                                  "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Doc/docLists.go docListRequest dgraph:doc":                                                   "intended: the Archived scope's candidates; the list's own filters keep archived, deleted docs (archivedDocFilter, deletedDocFilter)",
	"domain/Doc/docLists.go docListRequest dgraph:user":                                                  "byid: reads the user it is handed by id; the caller chose it",
	"domain/Doc/docLook.go GetDocForTrashPage dgraph:doc":                                                "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Doc/docTree.go GetDocRowsByUUID dgraph:doc":                                                  "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Doc/docsOwned.go DocsOwnedBy dgraph:user":                                                    "byid: reads the user it is handed by id; the caller chose it",
	"domain/Doc/docsOwned.go DocsOwnedCounts dgraph:user":                                                "byid: reads the user it is handed by id; the caller chose it",
	"domain/EntityLink/connected.go DocChips dgraph:doc":                                                 "byid: reads the doc it is handed by id; the caller chose it",
	"domain/EntityLink/entityLinkDomain.go CountTasksAndLiveTasks dgraph:task":                           "intended: the link health check counts every task beside the live ones",
	"domain/GitHubPRReview/githubPRReviewDomain.go GetGitHubPRReviewsByTaskId tasks":                     "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"domain/LiveKit/transcriptDomain.go buildCallTranscriptQuery dgraph:ch":                              "byid: reads the ch it is handed by id; the caller chose it",
	"domain/LiveKit/transcriptDomain.go buildTranscriptsByRoomQuery dgraph:ch":                           "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Marketplace/marketplaceDomain.go ListTemplates users":                                        "byid: joins each template's author by id for the name; the template list filters itself",
	"domain/Message/recentWriters.go RecentWriters dgraph:ch":                                            "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Message/repliers.go readRelayTexts dgraph:comment":                                           "byid: reads the comment it is handed by id; the caller chose it",
	"domain/Post/postDomain.go BulkArchivePostsInDgraph dgraph:post":                                     "byid: reads the post it is handed by id; the caller chose it",
	"domain/Post/postDomain.go BulkRestorePostsInDgraph dgraph:post":                                     "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Post/postDomain.go CreateOrUpdateDgraphPost dgraph:post":                                     "byid: reads the post it is handed by id; the caller chose it",
	"domain/Post/postDomain.go CreateOrUpdateDgraphPostWithMentions dgraph:post":                         "byid: reads the post it is handed by id; the caller chose it",
	"domain/Post/postDomain.go GetDgraphPostByUUIDWithChannelMembers dgraph:post":                        "byid: reads the post it is handed by id; the caller chose it",
	"domain/Post/postDomain.go GetDgraphPostOnlyTextDgraph dgraph:post":                                  "byid: reads the post it is handed by id; the caller chose it",
	"domain/Post/postDomain.go PostPage dgraph:ch":                                                       "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Project/admins.go AdminsOf dgraph:project":                                                   "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/backlogDomain.go backlogQuery dgraph:project":                                        "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/membersAmong.go projectsPeople dgraph:project":                                       "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go CreateOrUpdateDgraphProject dgraph:project":                         "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfo dgraph:project":                           "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID dgraph:project": "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfoWithGivenMemberUUID dgraph:project":        "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfoWithTaskUUID dgraph:project":               "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetDgraphProjectAttachmentsInfo dgraph:project":                     "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetDgraphProjectBoardCards dgraph:user":                             "byid: reads the user it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetDgraphProjectBoardPlaces dgraph:project":                         "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetDgraphProjectInfoAndTeamAdminFlagAndAttachments dgraph:project":  "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetDgraphProjectMemberInfo dgraph:project":                          "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go GetDgraphProjectTaskPlaces dgraph:project":                          "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/projectDomain.go ProjectMembershipsPage dgraph:project":                              "backfill: a paged pass over every project's memberships, for the project roles sync",
	"domain/Project/projectDomain.go taskListQueryGated dgraph:project":                                  "byid: reads the project it is handed by id; the caller chose it",
	"domain/Project/takenNames.go ProjectName projects":                                                  "byid: reads the projects row it is handed by id, archived or not (a restore's name clash); the caller chose it",
	"domain/Recording/callArtefacts.go callArtefactsQuery dgraph:ch":                                     "byid: reads the ch it is handed by id; the caller chose it",
	"domain/Recording/callArtefacts.go callArtefactsQuery dgraph:recording":                              "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/callRecap.go RecordActionItemTask dgraph:recording":                                "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/callSessionDomain.go AttachTranscriptLine dgraph:recording":                        "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/callSessionDomain.go EndCallSessionNode dgraph:recording":                          "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/callSessionDomain.go FindCallSessionNode dgraph:recording":                         "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/callSessionDomain.go MarkCallSessionNodeEnded dgraph:recording":                    "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/eventArtefacts.go RecordCallArtefacts dgraph:recording":                            "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/notesDocBackfill.go - dgraph:recording":                                            "backfill: ties every recording to its notes doc once, deleted ones included",
	"domain/Recording/notesDocTies.go notesDocTiesQuery dgraph:doc":                                      "byid: reads the doc it is handed by id; the caller chose it",
	"domain/Recording/notesDocTies.go notesDocTiesQuery dgraph:recording":                                "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/recordingDomian.go CreateOrUpdateDgraphRecording dgraph:recording":                 "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Recording/recordingDomian.go MoveRecording dgraph:recording":                                 "byid: reads the running recording by its egress id ($id)",
	"domain/Recording/recordingDomian.go RunningRecordingStart dgraph:recording":                         "byid: reads the running recording by its egress id ($id)",
	"domain/Recording/recordingDomian.go endRecordings dgraph:recording":                                 "byid: reads the recordings by the egress ids handed in, as query variables ($e0, $e1, ...), to write their ends (EndRecording, EndRunningRecordings)",
	"domain/Recording/recordingDomian.go getEventRecording dgraph:recording":                             "byid: reads the event's recording by its egress id ($id)",
	"domain/Recording/recordingDomian.go recordingKeysQuery dgraph:recording":                            "byid: reads the recordings by the egress ids handed in",
	"domain/Recording/recordingDomian.go recordingsDeletedAtQuery dgraph:recording":                      "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Recording/transcriptCorrection.go homesInAskersPlace dgraph:recording":                       "byid: reads the recording by its egress id ($key), in the asker's channels or DMs",
	"domain/Task/assigneesNow.go TaskAssigneePage dgraph:task":                                           "backfill: a paged pass over every task's assignees, deleted tasks included",
	"domain/Task/assigneesNow.go TaskAssignees dgraph:task":                                              "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/hierarchy.go topLevel dgraph:task":                                                      "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/openCounts.go OpenTaskCountsByAssignee dgraph:project":                                  "byid: reads the project it is handed by id; the caller chose it",
	"domain/Task/openCounts.go TasksIn dgraph:project":                                                   "byid: reads the project it is handed by id; the caller chose it",
	"domain/Task/readAccess.go AnyHoldsFile dgraph:attachment":                                           "byid: reads the attachment it is handed by id; the caller chose it",
	"domain/Task/readAccess.go AnyHoldsFile dgraph:task":                                                 "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/readAccess.go FileHolder dgraph:task":                                                   "byid: reads the task holding a file, by the holder's uuid ($id)",
	"domain/Task/readAccess.go GetHistoryTasksFor dgraph:task":                                           "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Task/readAccess.go GetTasksStandingAmong dgraph:task":                                        "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/readAccess.go GetTasksStandingFor dgraph:task":                                          "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDependencyDomain.go readDependencyPair dgraph:task":                                 "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go BulkArchiveTasksInDgraph dgraph:task":                                     "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go BulkRestoreTasksInDgraph dgraph:task":                                     "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Task/taskDomain.go CreateOrUpdateDgraphTask dgraph:task":                                     "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go CreateOrUpdateDgraphTaskDescWithMentions dgraph:task":                     "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go CreateOrUpdateDgraphTaskLabel dgraph:task":                                "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go GetDgraphBasicTaskInfoWithAttachmentsByUUID dgraph:task":                  "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go GetDgraphProjectRanks dgraph:project":                                     "byid: reads the project it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go GetDgraphProjectTaskLabels dgraph:project":                                "byid: reads the project it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go GetDgraphTaskActivityInfo dgraph:task":                                    "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go GetDgraphTaskActivityList dgraph:task":                                    "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go GetDgraphTasksWithoutStatusSince dgraph:task":                             "backfill: a repair pass over tasks without a status, deleted ones included",
	"domain/Task/taskDomain.go GetTaskGitHubURLs tasks":                                                  "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"domain/Task/taskDomain.go SetDgraphTaskPoints dgraph:task":                                          "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go UpdateDgraphTaskAssignee dgraph:task":                                     "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go UpdateDgraphTaskClearing dgraph:task":                                     "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskDomain.go taskHistoryLineTime dgraph:task":                                          "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"domain/Task/taskDomain.go writeDgraphTasks dgraph:task":                                             "byid: reads the task it is handed by id; the caller chose it",
	"domain/Task/taskLinkDomain.go - dgraph:task":                                                        "byid: reads the task it is handed by id; the caller chose it",
	"domain/Team/teamDomain.go CreateOrUpdateDgraphTeam dgraph:team":                                     "byid: reads the team it is handed by id; the caller chose it",
	"domain/Team/teamDomain.go GetBasicDgraphTeamInfoAndAdminMemberInfoByUUID dgraph:team":               "byid: reads the team it is handed by id; the caller chose it",
	"domain/Team/teamDomain.go GetBasicDgraphTeamInfoAndMemberInfoByUUID dgraph:team":                    "byid: reads the team it is handed by id; the caller chose it",
	"domain/Team/teamDomain.go GetDgraphAllProjectListByTeamUUID dgraph:team":                            "byid: reads the team it is handed by id; the caller chose it",
	"domain/Team/teamDomain.go GetDgraphAllProjectListByTeamUUIDInWhichUserIsMember dgraph:team":         "byid: reads the team it is handed by id; the caller chose it",
	"domain/Team/teamDomain.go GetDgraphTeamMemberListByTeamUUID dgraph:team":                            "byid: reads the team it is handed by id; the caller chose it",
	"domain/Team/teamName.go TeamName teams":                                                             "byid: reads the teams row it is handed by id, archived or not (a restore's name clash); the caller chose it",
	"domain/User/membersAmong.go - users":                                                                "intended: a board guest's address finds the workspace's own accounts, deactivated ones included, for MembersAmong to refuse",
	"domain/User/peopleByUUID.go UserUIDsByUUIDs dgraph:user":                                            "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/searchName.go - dgraph:user":                                                            "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/searchName.go BackfillSearchNames dgraph:user":                                          "backfill: a one-off or repair pass over every row, deleted ones included",
	"domain/User/strayNodes.go PeopleWithStrays dgraph:user":                                             "backfill: a repair pass over every person node, deactivated ones included",
	"domain/User/userDomian.go AddressesWithMoreThanOneAccount users":                                    "uniqueness: finds an address held by two accounts, deactivated ones included",
	"domain/User/userDomian.go AdminSetupDone admin_users":                                               "intended: whether any admin was ever set up (first-run setup is done once)",
	"domain/User/userDomian.go CheckIfUserExistByEmail users":                                            "uniqueness: asks whether a users row already holds the value, deleted ones included",
	"domain/User/userDomian.go CheckIfUserExistByUsername users":                                         "uniqueness: asks whether a users row already holds the value, deleted ones included",
	"domain/User/userDomian.go DgraphUsersListNotExistInGivenChannel dgraph:ch":                          "byid: reads the channel by its uuid ($ch_id); the people offered carry rule (b)'s Live filter",
	"domain/User/userDomian.go FirstSignInOfProvisioned users":                                           "byid: reads the users row(s) it is handed by id; the caller chose them",
	"domain/User/userDomian.go GetAllUserEmojiStatusList dgraph:user":                                    "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetDgraphUserBoardCards dgraph:user":                                      "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetDgraphUserBoardPlaces dgraph:user":                                     "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetDgraphUserInfoByUUIDForMQTTConfig dgraph:user":                         "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetDgraphUserProjectList dgraph:user":                                     "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetHandle users":                                                          "byid: reads the users row(s) it is handed by id; the caller chose them",
	"domain/User/userDomian.go GetUnreadPlacesByUUID dgraph:user":                                        "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetUserListWithSearchText dgraph:user":                                    "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetUserPostsByUserUUID dgraph:user":                                       "byid: reads the user it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetUserSignInFlags users":                                                 "byid: reads the users row(s) it is handed by id; the caller chose them",
	"domain/User/userDomian.go GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam dgraph:project":   "byid: reads the project it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetUsersListWhoDontBelongToTheProjectButBelongToTheTeam dgraph:team":      "byid: reads the team it is handed by id; the caller chose it",
	"domain/User/userDomian.go GetUsersListWhoDontBelongToTheTeam dgraph:team":                           "byid: reads the team it is handed by id; the caller chose it",
	"domain/User/userDomian.go HandleTakenByAnother users":                                               "uniqueness: asks whether a users row already holds the value, deleted ones included",
	"domain/User/userDomian.go HandlesByID users":                                                        "byid: reads the users row(s) it is handed by id; the caller chose them",
	"domain/User/userDomian.go PasswordGenerated users":                                                  "byid: reads the users row(s) it is handed by id; the caller chose them",
	"domain/User/userDomian.go TakenHandles users":                                                       "uniqueness: asks whether a users row already holds the value, deleted ones included",
	"domain/UserProjectNotification/userProjectNotificationDomain.go StandingsOnTasks tasks":             "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"domain/Webhook/scope.go ChannelIsPublic channels":                                                   "byid: reads the channels row(s) it is handed by id; the caller chose them",
	"domain/WorkspaceMemory/memoryDomain.go buildOwnedOpenItemsQuery dgraph:user":                        "byid: reads the user it is handed by id; the caller chose it",
	"models/dgraph/Board/boardModel.go SetBoardStateRefAndPurgeInline dgraph:board":                      "purge: a sweep about rows past their life, deleted ones included",
	"models/dgraph/Chat/systemFacts.go SetCallFactsByUUID dgraph:chat":                                   "byid: reads the chat it is handed by id; the caller chose it",
	"models/dgraph/Post/systemFacts.go SetCallFactsByUUID dgraph:post":                                   "byid: reads the post it is handed by id; the caller chose it",
	"models/dgraph/Thread/threadCommentModel.go DocComments dgraph:doc":                                  "byid: reads the doc it is handed by id; the caller chose it",
	"models/dgraph/Thread/threadCommentModel.go SetCommentThread dgraph:comment":                         "byid: reads the comment it is handed by id; the caller chose it",
	"models/dgraph/WorkspaceMemory/memoryModel.go UpsertMemoryItem dgraph:ch":                            "byid: reads the ch it is handed by id; the caller chose it",
	"models/dgraph/WorkspaceMemory/memoryModel.go UpsertMemoryItem dgraph:project":                       "byid: reads the project it is handed by id; the caller chose it",
	"models/dgraph/readerProjects.go ReaderProjectsVar dgraph:user":                                      "byid: reads the user it is handed by id; the caller chose it",
	"models/dgraph/roles.go roleUpsert dgraph:user":                                                      "byid: reads the user it is handed by id; the caller chose it",
	"models/postgres/AIAgent/aiAgentSkillModel.go ListSkillRevisions users":                              "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/Approvals/model.go CloseOpenForProject tasks":                                       "write: part of a write addressed by key",
	"models/postgres/CalendarV2/calendarModel.go EventsOn events":                                        "byid: reads the events row(s) it is handed by id; the caller chose them",
	"models/postgres/CalendarV2/calendarModel.go PeopleIn users":                                         "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/CalendarV2/calendarModel.go ReplaceMovedAttendees events":                           "byid: reads the events row(s) it is handed by id; the caller chose them",
	"models/postgres/CalendarV2/calendarModel.go ZoneHintsOf booking_pages":                              "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"models/postgres/CalendarV2/eventModel.go LockSeries events":                                         "byid: reads the events row(s) it is handed by id; the caller chose them",
	"models/postgres/CalendarV2/eventModel.go SeriesIDsAfter events":                                     "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"models/postgres/CalendarV2/eventModel.go missingOrStale events":                                     "byid: reads the events row(s) it is handed by id; the caller chose them",
	"models/postgres/CalendarV2/retentionModel.go - calendars":                                           "purge: the calendar retention sweep reads deleted calendars",
	"models/postgres/CalendarV2/retentionModel.go CountRemovable events":                                 "purge: counts what a retention rule removes for good, events in the trash included",
	"models/postgres/CalendarV2/retentionModel.go HeldEvents calendars":                                  "intended: a legal hold keeps its people's events, deleted ones included",
	"models/postgres/CalendarV2/retentionModel.go HeldEvents events":                                     "intended: a legal hold keeps its people's events, deleted ones included",
	"models/postgres/CalendarV2/retentionModel.go PurgeRemovable events":                                 "purge: a sweep about rows past their life, deleted ones included",
	"models/postgres/CalendarV2/syncModel.go KeepSyncRefs events":                                        "write: part of a write addressed by key",
	"models/postgres/CalendarV2/syncModel.go KeepSyncRefusal events":                                     "write: part of a write addressed by key",
	"models/postgres/Conversation/ledger.go CopiesOf messages":                                           "byid: reads the messages row(s) it is handed by id; the caller chose them",
	"models/postgres/Cycle/cycleModel.go Create project_cycles":                                          "write: part of a write addressed by key",
	"models/postgres/Cycle/cycleModel.go Restore project_cycles":                                         "intended: reads deleted or archived rows on purpose (restore, trash, history)",
	"models/postgres/Cycle/parallel.go sharingDays project_cycles":                                       "byid: reads the project_cycles row(s) it is handed by id; the caller chose them",
	"models/postgres/Cycle/schedule.go CreateMany project_cycles":                                        "write: part of a write addressed by key",
	"models/postgres/DataTable/cellIndexModel.go CellIndexStaleGen data_tables":                          "byid: reads the data_tables row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/cellIndexModel.go MarkCellIndexed data_tables":                            "write: part of a write addressed by key",
	"models/postgres/DataTable/computedModel.go MarkComputedDirty data_table_rows":                       "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/dataTableModel.go - data_table_rows":                                      "write: part of a write addressed by key",
	"models/postgres/DataTable/ledger.go KeyRowsWithout data_table_rows":                                 "backfill: KeyRowsWithout keys every unkeyed row of every table, deleted ones included (SELECT DISTINCT table_id FROM data_table_rows WHERE position_key IS NULL)",
	"models/postgres/DataTable/ledger.go KeyRowsWithout data_tables":                                     "byid: reads the data_tables row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/ledger.go keyRowsWithoutTx data_table_rows":                               "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/ledger.go placeKeys data_table_rows":                                      "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/purge.go DeleteTablesForGood data_table_rows":                             "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/purge.go DeleteTablesForGood data_tables":                                 "byid: reads the data_tables row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/purge.go HoldingsOfTables data_table_rows":                                "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/rowPages.go PagesOfRows data_table_rows":                                  "byid: reads the data_table_rows row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/viewTrash.go HeldFields data_table_fields":                                "byid: reads the data_table_fields row(s) it is handed by id; the caller chose them",
	"models/postgres/DataTable/viewTrash.go HeldViews data_table_views":                                  "byid: reads the data_table_views row(s) it is handed by id; the caller chose them",
	"models/postgres/DocFile/docFileModel.go CopyCurrent attachments":                                    "write: part of a write addressed by key",
	"models/postgres/DocFile/docFileModel.go CurrentOf attachments":                                      "byid: reads the attachments row(s) it is handed by id; the caller chose them",
	"models/postgres/DocFile/docFileModel.go DropUnseen attachments":                                     "write: part of a write addressed by key",
	"models/postgres/Form/formModel.go LooksOfTables project_forms":                                      "byid: reads the record(s) it is handed by id or key; the caller chose them",
	"models/postgres/Form/uploadModel.go Release attachments":                                            "write: part of a write addressed by key",
	"models/postgres/Form/uploadModel.go Unsent project_forms":                                           "purge: unclaimed uploads swept early only when their form row is gone for good; a deleted form can be restored",
	"models/postgres/GitHubLink/githubLinkModel.go LinkedTasks tasks":                                    "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/GitHubLink/githubLinkModel.go TasksOnBranch tasks":                                  "intended: the GitHub link shows every task a branch names, as its history",
	"models/postgres/Goal/goalModel.go LinkProject goals":                                                "byid: reads the goals row(s) it is handed by id; the caller chose them",
	"models/postgres/Import/importModel.go PeopleMatched users":                                          "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/Import/recheck.go MappedTasksByID tasks":                                            "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/Import/recheck.go MappedTasksIn tasks":                                              "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/Import/recheck.go SampleMappedTasks tasks":                                          "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/access.go AccessCandidates projects":                                   "intended: an import review matches imported rows against every record, deleted ones included",
	"models/postgres/ImportReview/accessList.go AccessImportRows users":                                  "intended: an import review matches imported rows against every record, deleted ones included",
	"models/postgres/ImportReview/reviews.go - projects":                                                 "intended: an import review matches imported rows against every record, deleted ones included",
	"models/postgres/ImportReview/reviews.go - users":                                                    "intended: an import review matches imported rows against every record, deleted ones included",
	"models/postgres/ImportReview/reviews.go AddedBy projects":                                           "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go AddedBy users":                                              "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go Candidates users":                                           "intended: an import review matches imported rows against every record, deleted ones included",
	"models/postgres/ImportReview/reviews.go CandidatesIn projects":                                      "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go CandidatesIn users":                                         "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go Get projects":                                               "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go Get users":                                                  "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go People users":                                               "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go Projects projects":                                          "intended: an import review matches imported rows against every record, deleted ones included",
	"models/postgres/ImportReview/reviews.go Undecided projects":                                         "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/ImportReview/reviews.go Undecided users":                                            "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/Marketplace/marketplaceModel.go GetTemplate users":                                  "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/Marketplace/marketplaceModel.go Payloads marketplace_templates":                     "byid: reads the marketplace_templates row(s) it is handed by id; the caller chose them",
	"models/postgres/Marketplace/marketplaceModel.go UnlistedAfter marketplace_templates":                "purge: a sweep over templates unlisted after a time, deleted ones included",
	"models/postgres/Milestone/milestoneModel.go Bounds milestones":                                      "byid: reads the milestones row(s) it is handed by id; the caller chose them",
	"models/postgres/Project/projectModel.go CreatorOf projects":                                         "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/ProjectRole/projectRoleModel.go Keep projects":                                      "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/ProjectRole/projectRoleModel.go RolesIn users":                                      "byid: reads the users row of the person it is handed by id (the reader, for their guest flag); the caller chose them",
	"models/postgres/Release/releaseModel.go BurndownMembersOf releases":                                 "byid: reads the releases row(s) it is handed by id; the caller chose them",
	"models/postgres/Retention/holdModel.go KnownPeople users":                                           "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/Scim/scimUserModel.go ListScimUsers users":                                          "intended: SCIM lists deactivated users too, as active=false, so the identity provider sees them",
	"models/postgres/SlashCommand/slashCommandModel.go ListCommandsByApp apps":                           "byid: reads the apps row(s) it is handed by id; the caller chose them",
	"models/postgres/Task/taskModel.go GetGitHubMetaForTask tasks":                                       "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/Task/taskModel.go GetGitHubSyncStatus tasks":                                        "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/Task/taskModel.go GitHubMetaRead tasks":                                             "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskField/taskFieldModel.go Create task_fields":                                     "write: part of a write addressed by key",
	"models/postgres/TaskField/taskFieldModel.go FormulaProjectsRead tasks":                              "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/insertMany.go InsertTaskNumbered tasks":                                     "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go EnsureKey projects":                                         "write: part of a write addressed by key",
	"models/postgres/TaskKey/taskKeyModel.go EnsureKey tasks":                                            "write: part of a write addressed by key",
	"models/postgres/TaskKey/taskKeyModel.go Epics tasks":                                                "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go FactsRead tasks":                                            "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go NumberUnnumbered tasks":                                     "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go ProjectName projects":                                       "byid: reads the projects row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go ProjectsWithUnnumberedTasks tasks":                          "backfill: numbers every project's tasks once, deleted ones included",
	"models/postgres/TaskKey/taskKeyModel.go ProjectsWithoutKeys projects":                               "backfill: numbers every project's tasks once, deleted ones included",
	"models/postgres/TaskKey/taskKeyModel.go SetTaskType tasks":                                          "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go TypedTasks tasks":                                           "byid: reads the tasks row(s) it is handed by id; the caller chose them",
	"models/postgres/TaskKey/taskKeyModel.go projectExists projects":                                     "byid: reads the project it is handed by id (WHERE id = $1)",
	"models/postgres/TaskRestriction/taskRestrictionModel.go Restrict tasks":                             "write: part of a write addressed by key",
	"models/postgres/TaskStatus/taskStatusModel.go Create task_statuses":                                 "write: part of a write addressed by key",
	"models/postgres/Thread/threadModel.go ForgetResources thread_comments":                              "write: part of a write addressed by key",
	"models/postgres/User/totpModel.go GetTOTPStatus users":                                              "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/User/totpModel.go LoadTOTPForLogin users":                                           "byid: reads the users row(s) it is handed by id; the caller chose them",
	"models/postgres/User/userModel.go BotEmails users":                                                  "intended: every bot's kind by uuid, deleted bots too: what a deleted bot wrote still reads as its kind (BotKinds)",
	"models/postgres/WebhookDelivery/webhookDeliveryModel.go - webhooks":                                 "intended: delivery stats count deliveries of deleted webhooks too",
	"models/postgres/WebhookDelivery/webhookDeliveryModel.go ClaimDue webhooks":                          "write: part of a write addressed by key",
	"models/postgres/WebhookDelivery/webhookDeliveryModel.go ClaimOne webhooks":                          "write: part of a write addressed by key",
	"models/postgres/WebhookDelivery/webhookDeliveryModel.go ReadStats webhooks":                         "intended: delivery stats count deliveries of deleted webhooks too",
	"models/postgres/WorkspaceMemory/workspaceMemoryModel.go List workspace_memory_items":                "caller-filters: the WHERE list built above starts with deleted_at IS NULL",
}

// srgPeopleBaseline: rule (b)'s people lists that don't filter, with why.
var srgPeopleBaseline = map[string]string{
	"domain/Activity/mentioned.go Mentioned mention_users":                                             "intended: a message shows whom it mentioned",
	"domain/Doc/bodyMentions.go - mention_users":                                                       "intended: the people a doc body's Mention node names, read to diff against the next save; the notice reader checks who may see it",
	"domain/Board/boardDomain.go GetBoardPermissions board_commenting_users":                           "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardPermissions board_editing_users":                              "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardPermissions board_owning_users":                               "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardPermissions board_reading_users":                              "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardsForText board_commenting_users":                              "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardsForText board_editing_users":                                 "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardsForText board_owning_users":                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/boardDomain.go GetBoardsForText board_reading_users":                                 "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Board/retention.go TrashedBoardsBefore board_editing_users":                                "purge: the trash retention sweep reads trashed boards and their owners",
	"domain/Calendar/eventDomain.go GetDgraphEventInfoByUUID event_participants":                       "intended: an event shows whom it invited",
	"domain/Calendar/eventDomain.go GetDgraphEventsByUserId event_participants":                        "intended: an event shows whom it invited",
	"domain/Calendar/eventMove.go GetDgraphEventsPage event_participants":                              "intended: an event shows whom it invited",
	"domain/Channel/channelDomain.go GetBasicDgraphChannelInfoByUUID ch_members":                       "byid: checks one named person's place on the edge",
	"domain/Channel/channelDomain.go GetDgraphChannelInfoByUUID ch_members":                            "byid: checks one named person's place on the edge",
	"domain/Channel/channelDomain.go GetDgraphChannelInfoByUUID ch_moderators":                         "byid: checks one named person's place on the edge",
	"domain/Channel/channelDomain.go GetDgraphChannelInfoByUUIDAndMemberInfo ch_members":               "byid: checks one named person's place on the edge",
	"domain/Channel/channelDomain.go GetDgraphChannelInfoByUUIDAndModeratorInfo ch_moderators":         "byid: checks one named person's place on the edge",
	"domain/Chat/chatDomain.go GetDgraphChatBasicByUUID dm_participants":                               "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatDomain.go GetDgraphDmBasicInfoFromDgraph dm_participants":                         "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatDomain.go GetDmCallOthers dm_participants":                                        "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatDomain.go GetUserChatListWithLatestChat dm_participants":                          "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatDomain.go GetUserGroupChatListWithSearchText dm_participants":                     "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatDomain.go GetUserListWithLatestChatWithUserIdAndSearchText dm_participants":       "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatSinks.go - dm_participants":                                                       "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/chatSinks.go - mention_users":                                                         "intended: a message shows whom it mentioned",
	"domain/Chat/dmList.go DMPage dm_participants":                                                     "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Chat/groupingPeople.go GroupingPeople dm_participants":                                     "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Comment/commentText.go GetCommentForTelling mention_users":                                 "intended: a message shows whom it mentioned",
	"domain/Comment/taskCommentOwners.go TaskCommentOwnersPage task_assignee":                          "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Conversation/graph.go GraphPage ch_members":                                                "followup: C3b; a people list that still shows deactivated members",
	"domain/Conversation/graph.go GraphPage ch_moderators":                                             "followup: C3b; a people list that still shows deactivated members",
	"domain/Conversation/graph.go GraphPage dm_participants":                                           "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Conversation/people.go ChannelPeople ch_members":                                           "followup: C3b; a people list that still shows deactivated members",
	"domain/Conversation/people.go PeopleOfMany dm_participants":                                       "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Doc/docAccess.go GetDocACLs team_admins":                                                   "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docAccess.go GetDocACLs team_members":                                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docAccess.go TeamMembers team_admins":                                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docAccess.go TeamMembers team_members":                                                 "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetBasicDgraphDocByUUID doc_commenting_users":                             "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetBasicDgraphDocByUUID doc_editing_users":                                "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetBasicDgraphDocByUUID doc_reading_users":                                "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocAccessPage doc_commenting_users":                                    "followup: C3b; a people list that still shows deactivated members",
	"domain/Doc/docDomain.go GetDocAccessPage doc_editing_users":                                       "followup: C3b; a people list that still shows deactivated members",
	"domain/Doc/docDomain.go GetDocAccessPage doc_reading_users":                                       "followup: C3b; a people list that still shows deactivated members",
	"domain/Doc/docDomain.go GetDocPermissions doc_commenting_users":                                   "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocPermissions doc_editing_users":                                      "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocPermissions doc_reading_users":                                      "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntries doc_commenting_users":                                 "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntries doc_editing_users":                                    "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntries doc_full_access_users":                                "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntries doc_reading_users":                                    "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntry doc_commenting_users":                                   "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntry doc_editing_users":                                      "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntry doc_full_access_users":                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntry doc_reading_users":                                      "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntryPage doc_commenting_users":                               "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntryPage doc_editing_users":                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntryPage doc_full_access_users":                              "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docDomain.go GetDocSearchEntryPage doc_reading_users":                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docSpace.go spaceBlocks project_admins":                                                "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docSpace.go spaceBlocks project_members":                                               "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docSpace.go spaceBlocks team_admins":                                                   "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/docSpace.go spaceBlocks team_members":                                                  "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Doc/participants.go GetDocCommentParticipants doc_commenting_users":                        "followup: C3b; a people list that still shows deactivated members",
	"domain/Doc/participants.go GetDocCommentParticipants doc_editing_users":                           "followup: C3b; a people list that still shows deactivated members",
	"domain/Doc/participants.go GetDocCommentParticipants doc_full_access_users":                       "followup: C3b; a people list that still shows deactivated members",
	"domain/Doc/participants.go GetDocCommentParticipants doc_reading_users":                           "followup: C3b; a people list that still shows deactivated members",
	"domain/EntityLink/connected.go TaskChips task_assignee":                                           "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Message/messages.go chats dm_participants":                                                 "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Post/postSinks.go - mention_users":                                                         "intended: a message shows whom it mentioned",
	"domain/Project/admins.go AdminsOf project_admins":                                                 "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Project/backlogDomain.go backlogQuery task_assignee":                                       "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfoWithGivenMemberAndTeamUUID team_members": "byid: checks one named person's place on the edge",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfoWithGivenMemberUUID project_admins":      "byid: checks one named person's place on the edge",
	"domain/Project/projectDomain.go GetBasicDgraphProjectInfoWithGivenMemberUUID project_members":     "byid: checks one named person's place on the edge",
	"domain/Project/projectDomain.go GetDgraphProjectBoardCards task_assignee":                         "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Project/projectDomain.go GetDgraphProjectBoardPlaces project_members":                      "byid: checks one named person's place on the edge",
	"domain/Project/projectDomain.go GetDgraphProjectListByAdminDgraphUID project_members":             "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Project/projectDomain.go GetDgraphProjectsForNewTask project_members":                      "byid: checks one named person's place on the edge",
	"domain/Project/projectDomain.go ProjectMembershipsPage project_admins":                            "followup: C3b; a people list that still shows deactivated members",
	"domain/Project/projectDomain.go ProjectMembershipsPage project_members":                           "followup: C3b; a people list that still shows deactivated members",
	"domain/Project/workloadDomain.go GetDgraphWorkload project_admins":                                "byid: checks one named person's place on the edge",
	"domain/Project/workloadDomain.go GetDgraphWorkload project_members":                               "followup: C3b; a people list that still shows deactivated members",
	"domain/Project/workloadDomain.go GetDgraphWorkload task_assignee":                                 "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Recording/notesDocTies.go notesDocTiesQuery ch_moderators":                                 "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Recording/notesDocTies.go notesDocTiesQuery dm_participants":                               "intended: a DM keeps showing its deactivated partner, as Slack does",
	"domain/Task/assignedInProjects.go AssignedInProjectsPage project_admins":                          "byid: checks one named person's place on the edge",
	"domain/Task/assignedInProjects.go AssignedInProjectsPage project_members":                         "byid: checks one named person's place on the edge",
	"domain/Task/assignedInProjects.go AssignedInProjectsPage task_assignee":                           "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/assigneesNow.go TaskAssigneePage task_assignee":                                       "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/assigneesNow.go TaskAssignees task_assignee":                                          "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/bulkDomain.go GetDgraphTasksForWrite task_assignee":                                   "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/openCounts.go OpenTaskCountsByAssignee task_assignee":                                 "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/openCounts.go TasksIn task_assignee":                                                  "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/readAccess.go GetHistoryTasksFor task_assignee":                                       "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/readAccess.go GetTasksReadAccessFor task_assignee":                                    "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/readAccess.go GetTasksStandingAmong project_admins":                                   "byid: checks one named person's place on the edge",
	"domain/Task/readAccess.go GetTasksStandingAmong project_members":                                  "byid: checks one named person's place on the edge",
	"domain/Task/readAccess.go GetTasksStandingAmong task_assignee":                                    "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/readAccess.go GetTasksStandingFor task_assignee":                                      "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskDependencyDomain.go readDependencyPair task_assignee":                             "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskDomain.go GetDgraphBasicTaskInfoByUUID task_assignee":                             "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskDomain.go GetDgraphBasicTaskInfoWithAttachmentsByUUID task_assignee":              "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskDomain.go GetDgraphTaskActivityInfo task_assignee":                                "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskDomain.go GetDgraphTaskActivityList task_assignee":                                "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskDomain.go GetDgraphTaskForGuest task_assignee":                                    "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskReaders.go ReadersOfMany project_admins":                                          "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Task/taskReaders.go ReadersOfMany project_members":                                         "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Task/taskReaders.go ReadersOfMany task_assignee":                                           "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/taskReaders.go projectReaders project_admins":                                         "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Task/taskReaders.go projectReaders project_members":                                        "intended: an access set; the grant is kept and sign-in refuses them",
	"domain/Task/taskReaders.go projectReaders task_assignee":                                          "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Task/timerTask.go GetDgraphTasksForAlerts task_assignee":                                   "intended: a task shows who it was assigned to, even someone deactivated since",
	"domain/Team/teamDomain.go GetBasicDgraphTeamInfoAndAdminMemberInfoByUUID team_admins":             "byid: checks one named person's place on the edge",
	"domain/Team/teamDomain.go GetBasicDgraphTeamInfoAndMemberInfoByUUID team_members":                 "byid: checks one named person's place on the edge",
	"domain/Team/teamDomain.go GetDgraphAllProjectListByTeamUUIDInWhichUserIsMember project_members":   "byid: checks one named person's place on the edge",
	"domain/Team/teamDomain.go TeamsWithMembers team_members":                                          "followup: C3b; a people list that still shows deactivated members",
	"domain/Team/teamDomain.go TeamsWithMembersOf team_members":                                        "followup: C3b; a people list that still shows deactivated members",
	"domain/User/searchName.go BackfillSearchNames root":                                               "backfill: a one-off or repair pass over every row, deleted ones included",
	"domain/User/strayNodes.go PeopleWithStrays root":                                                  "backfill: a repair pass over every person node, deactivated ones included",
	"domain/User/userDomian.go GetAllUsersListFromDgraph root":                                         "followup: C3b; a people list that still shows deactivated members",
	"domain/User/userDomian.go GetMembersPage root":                                                    "intended: admins see deactivated people to reactivate them",
	"domain/User/userDomian.go GetUserRecordingsList dm_participants":                                  "intended: a DM keeps showing its deactivated partner, as Slack does",
}
