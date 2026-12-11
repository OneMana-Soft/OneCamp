package models

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// kindCheck is a migration adding workspace_nudges_kind_check; its group is
// the list of kinds the check admits.
var kindCheck = regexp.MustCompile(`(?is)ADD\s+CONSTRAINT\s+workspace_nudges_kind_check\s+CHECK\s*\(\s*kind\s+IN\s*\(([^)]*)\)`)

// quoted is one SQL string literal; its group is the text inside the quotes.
var quoted = regexp.MustCompile(`'([^']*)'`)

// TestTheKindsAreTheKindCheck: the Kind constants, the one list the nudge
// writers use, are the kinds the newest migration adding
// workspace_nudges_kind_check admits. A kind written in code alone is refused
// by the database at every write (V-1283: agent_regression went 80 days with
// no nudge stored); a new kind needs a migration that re-adds the check with
// it. The constants are read from this package's source, so no second copy
// of the list is kept here.
func TestTheKindsAreTheKindCheck(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Dir(here)

	// The Kind constants, from the package's source.
	sources, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var consts []string
	fset := token.NewFileSet()
	for _, path := range sources {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if !strings.HasPrefix(name.Name, "Kind") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s is not a string literal", name.Name)
					}
					kind, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					consts = append(consts, kind)
				}
			}
		}
	}
	if len(consts) == 0 {
		t.Fatalf("no Kind constants in %s", dir)
	}

	// The newest migration adding the check, and the kinds it admits.
	ups, err := filepath.Glob(filepath.Join(dir, "..", "..", "..", "migrations", "*.up.sql"))
	if err != nil || len(ups) == 0 {
		t.Fatalf("no migrations: %v", err)
	}
	newest, version := "", -1
	var checked []string
	for _, path := range ups {
		n, err := strconv.Atoi(strings.SplitN(filepath.Base(path), "_", 2)[0])
		if err != nil || n <= version {
			continue
		}
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		m := kindCheck.FindSubmatch(sql)
		if m == nil {
			continue
		}
		newest, version, checked = filepath.Base(path), n, nil
		for _, q := range quoted.FindAllSubmatch(m[1], -1) {
			checked = append(checked, string(q[1]))
		}
	}
	if newest == "" {
		t.Fatal("no migration adds workspace_nudges_kind_check")
	}

	slices.Sort(consts)
	slices.Sort(checked)
	if !slices.Equal(consts, checked) {
		t.Errorf("the Kind constants are %v, but %s's workspace_nudges_kind_check admits %v: a new kind needs a migration that re-adds the check with it", consts, newest, checked)
	}
}
