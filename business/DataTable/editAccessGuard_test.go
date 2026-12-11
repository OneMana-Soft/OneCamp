package business

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Every write to a table's rows loads the table through loadEditable, so a
// member who may only view it is refused (V-170). Before V-170 every row write
// asked loadViewable, and whoever could open a table could change it.
//
// loadViewable answers only "may they open it". A function that calls it must
// be a read, listed here with why; a function listed as a write must call
// loadEditable and never loadViewable. The row ledger's writes (the batch,
// moves, undo, redo and the trash) are this package's Batch, MoveRows, Undo,
// Redo and RestoreFromTrash, listed below. A new function that loads a table
// fails here until it is listed as one or the other.
var tableReads = map[string]string{
	"GetBundle":        "opening a table",
	"ListRows":         "reading its rows",
	"RowHistory":       "a row's history",
	"TableTrash":       "the trash's list",
	"PickRows":         "choosing rows to link",
	"ListTableFields":  "its fields, for a link",
	"rowsByID":         "rows a link names, or a live message's cells (RowsByID, CellsByID)",
	"PrepareExport":    "an export, which reads",
	"AIFills":          "the AI fills' progress",
	"RowAs":            "a row a table's rule reads as its owner",
	"SetPresence":      "who is on the table, which changes no row",
	"tableForQuery":    "totals and row queries",
	"keyedRows.Window": "the API's pages of rows",
	"CanView":          "the open check itself",
	"CanManage":        "manage asks loadManageable's rule on what loadViewable loads",
	"viewToChange":     "a person's own view; a shared view asks loadManageable",
	"restoreViews":     "views back from the trash by viewToChange's rule (changeable) on the table it loads",
	"serveViewsBatch":  "the API's view writes, each by viewToChange's rule (changeable) on the table it loads",
	"loadEditable":     "the write check starts from the open check",
	"ListVersions":     "a table's named versions, which whoever may open it reads",
	"changesAsked":     "what changed since a person looked, and the marks for it (claude-sheets-02), which whoever may open it reads",
	"MarkChangesSeen":  "a person's own seen point on a table they may open, which changes no row",
}

// tableWrites are the row writes; each must call loadEditable, or
// loadEditables for many tables at once.
var tableWrites = []string{
	"CreateRow", "UpdateRow", "PatchRow", "DeleteRow",
	"Batch", "MoveRows", "Undo", "Redo", "RestoreFromTrash",
	"ChangeLinks", "Transform",
	"PutBackRow", "PutBackTable", // the table's also asks canManage
	"NameVersion", "RenameVersion", "DeleteVersion", // a rename or delete also asks who named it

	"FillAIColumnWith", "StopAIFill", "runAIFill",
	"targets", // a sheet brought into a table that's there
}

// funcName is a declaration's name as the lists write it: Name, or
// Receiver.Name for a method.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// callsOf is the plain function names fn's body calls.
func callsOf(fn *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	if fn.Body == nil {
		return out
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok {
				out[id.Name] = true
			}
		}
		return true
	})
	return out
}

func TestEveryRowWriteLoadsTheTableThroughLoadEditable(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]map[string]bool{}
	parsed := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed++
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				calls[funcName(fn)] = callsOf(fn)
			}
		}
	}
	if parsed < 20 {
		t.Fatalf("parsed %d files: the guard is looking in the wrong place", parsed)
	}

	var unlisted []string
	for name, c := range calls {
		if c["loadViewable"] && name != "loadViewable" {
			if _, read := tableReads[name]; !read {
				unlisted = append(unlisted, name)
			}
		}
	}
	sort.Strings(unlisted)
	for _, name := range unlisted {
		t.Errorf("%s loads a table through loadViewable, which only asks whether its actor may open it: a row write calls loadEditable (and joins tableWrites); a read joins tableReads with why", name)
	}

	found := 0
	for _, name := range tableWrites {
		c, ok := calls[name]
		if !ok {
			t.Errorf("row write %s isn't in the package any more: take it off tableWrites, or name what replaced it", name)
			continue
		}
		if !(c["loadEditable"] || c["loadEditables"]) || c["loadViewable"] {
			t.Errorf("row write %s doesn't load its table through loadEditable (or loadEditables) alone: a member who may only view the table could change it", name)
			continue
		}
		found++
	}
	if found < 15 {
		t.Errorf("found %d row writes on loadEditable, want at least 15", found)
	}
	for name := range tableReads {
		if _, ok := calls[name]; !ok {
			t.Errorf("read %s isn't in the package any more: take it off tableReads", name)
		}
	}
}

// modelImport is the import path of models/postgres/DataTable.
const modelImport = "github.com/akashc777/OneCamp/models/postgres/DataTable"

// ledgeredWrites is every exported function of models/postgres/DataTable that
// takes a model.Committing, by name, with that parameter's place: the writes
// to a table's rows and columns, found by their type, never by their names.
// pkg is the package's own name, what an import without a name calls it.
func ledgeredWrites(t *testing.T) (out map[string]int, pkg string) {
	t.Helper()
	dir := filepath.Join("..", "..", "models", "postgres", "DataTable")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out = map[string]int{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		pkg = f.Name.Name
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() {
				continue
			}
			at := 0
			for _, p := range fn.Type.Params.List {
				n := len(p.Names)
				if n == 0 {
					n = 1
				}
				if id, ok := p.Type.(*ast.Ident); ok && id.Name == "Committing" {
					out[fn.Name.Name] = at
				}
				at += n
			}
		}
	}
	return out, pkg
}

// Every write to a table's rows is ruled by its edit rules (gsheets-collab-05):
// the one rule, editRules, runs in the write's transaction on what it changed,
// reached through ruled(t, actor), the Committing every ledgered write passes.
// A write that passed observe alone, or anything else, would skip the column
// and row rules: a new write path fails here until it passes ruled(...).
//
// The guard reads the whole module, not this package alone: every non-test Go
// file that imports models/postgres/DataTable, under whatever name it gives
// it (business/AI's tableModel and dtmodel, business/Form's tableModel). ruled
// is this package's own, so a ledgered write anywhere else can only skip the
// rules: it fails here wherever it is, called or taken as a value.
func TestEveryLedgeredWritePassesTheEditRules(t *testing.T) {
	writes, pkgName := ledgeredWrites(t)
	if len(writes) < 10 {
		t.Fatalf("found %d ledgered writes in models/postgres/DataTable, want at least 10: the guard is looking in the wrong place", len(writes))
	}
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	ruledCalls, importers := 0, 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == root {
				return nil
			}
			name := d.Name()
			if name == "vendor" || name == "node_modules" || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir // another module
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		head, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		as := ""
		for _, spec := range head.Imports {
			if strings.Trim(spec.Path.Value, "`\"") != modelImport {
				continue
			}
			as = pkgName
			if spec.Name != nil {
				as = spec.Name.Name
			}
		}
		switch as {
		case "", "_":
			return nil
		case ".":
			t.Errorf("%s imports models/postgres/DataTable with a dot: its ledgered writes can't be told from its own calls", path)
			return nil
		}
		importers++
		dir, err := filepath.Abs(filepath.Dir(path))
		if err != nil {
			return err
		}
		inHere := dir == here
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			where := "a package-level declaration"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = funcName(fn)
			}
			called := map[*ast.SelectorExpr]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					called[sel] = true
					pkg, ok := sel.X.(*ast.Ident)
					if !ok || pkg.Name != as {
						return true
					}
					at, write := writes[sel.Sel.Name]
					if !write {
						return true
					}
					if !inHere {
						t.Errorf("%s (%s) writes through %s.%s outside business/DataTable: only business/DataTable makes a ledgered write, through ruled(t, actor), so this one skips the table's column and row edit rules", where, fset.Position(n.Pos()), as, sel.Sel.Name)
						return true
					}
					if at >= len(n.Args) {
						t.Errorf("%s (%s) calls %s.%s with fewer arguments than its Committing's place", where, fset.Position(n.Pos()), as, sel.Sel.Name)
						return true
					}
					var committing *ast.Ident
					if arg, isCall := n.Args[at].(*ast.CallExpr); isCall {
						committing, _ = arg.Fun.(*ast.Ident)
					}
					if committing == nil || committing.Name != "ruled" {
						t.Errorf("%s (%s) writes through %s.%s without ruled(t, actor) as its Committing: its writes skip the table's column and row edit rules", where, fset.Position(n.Pos()), as, sel.Sel.Name)
						return true
					}
					ruledCalls++
				case *ast.SelectorExpr:
					if called[n] {
						return true
					}
					if pkg, ok := n.X.(*ast.Ident); ok && pkg.Name == as {
						if _, write := writes[n.Sel.Name]; write {
							t.Errorf("%s (%s) takes %s.%s as a value: a ledgered write is only called, with ruled(t, actor) as its Committing", where, fset.Position(n.Pos()), as, n.Sel.Name)
						}
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if importers < 10 {
		t.Errorf("found %d files importing models/postgres/DataTable, want at least 10: the guard is looking in the wrong place", importers)
	}
	if ruledCalls < 12 {
		t.Errorf("found %d ledgered writes passing ruled(...), want at least 12", ruledCalls)
	}
}

// The guard above reads every file that imports models/postgres/DataTable,
// and the model package never imports itself. So inside it, every function
// that calls ledgerTx or another function taking a Committing must take a
// Committing too and use it (forward it or call it). Then it is a ledgered
// write itself, and the module-wide guard rules each of its callers. A wrapper
// that passed nil and took none would be a write that skips the edit rules,
// and so would every call to it, from anywhere in the module.
func TestEveryWriteInsideTheModelTakesACommittingAndUsesIt(t *testing.T) {
	dir := filepath.Join("..", "..", "models", "postgres", "DataTable")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var fns []*ast.FuncDecl
	var gens []*ast.GenDecl
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					fns = append(fns, d)
				}
			case *ast.GenDecl:
				gens = append(gens, d)
			}
		}
	}
	// committingOf answers the name of fn's Committing parameter ("" when it
	// has no name), and whether it has one.
	committingOf := func(fn *ast.FuncDecl) (string, bool) {
		for _, p := range fn.Type.Params.List {
			if id, ok := p.Type.(*ast.Ident); ok && id.Name == "Committing" {
				if len(p.Names) == 0 {
					return "", true
				}
				return p.Names[0].Name, true
			}
		}
		return "", false
	}
	ledgered := map[string]bool{"ledgerTx": true}
	for _, fn := range fns {
		if _, has := committingOf(fn); has && fn.Recv == nil {
			ledgered[fn.Name.Name] = true
		}
	}
	callers := 0
	for _, fn := range fns {
		var calls []string
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && ledgered[id.Name] {
					calls = append(calls, id.Name)
				}
			}
			return true
		})
		if len(calls) == 0 {
			continue
		}
		callers++
		where := funcName(fn) + " (" + fset.Position(fn.Pos()).String() + ")"
		param, has := committingOf(fn)
		if !has {
			t.Errorf("%s calls %s but takes no Committing: a write inside models/postgres/DataTable that takes none skips the table's edit rules, and so does every call to it", where, strings.Join(calls, ", "))
			continue
		}
		used := false
		if param != "" && param != "_" {
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == param {
					used = true
				}
				return !used
			})
		}
		if !used {
			t.Errorf("%s calls %s but never uses its own Committing (forwards it or calls it): its writes skip the table's edit rules", where, strings.Join(calls, ", "))
		}
	}
	if callers < 8 {
		t.Errorf("found %d functions in models/postgres/DataTable that call ledgerTx or a ledgered write, want at least 8: the guard is looking in the wrong place", callers)
	}
	// A package-level declaration (`var X = func(...) { ApplyBatch(..., nil) }`)
	// is a write too, but no function declares it, so the loop above never sees
	// it and the module-wide guard would rule each caller of X as a plain call.
	// Ledgered writes belong in functions that take a Committing: none is ever
	// made at package level.
	for _, g := range gens {
		ast.Inspect(g, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && ledgered[id.Name] {
					t.Errorf("a package-level declaration at %s calls %s: a write inside models/postgres/DataTable made outside a function that takes a Committing skips the table's edit rules, and so does every call to it", fset.Position(c.Pos()), id.Name)
				}
			}
			return true
		})
	}
}
