package helpers

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// An answer sends an empty list as [] (WriteJSON's EmptyListsInResponse). A
// list field tagged omitzero opts out: a nil one is left out of the answer,
// because there null means "does not apply" (a burndown's points series when
// the project estimates in hours), which the web tells apart from an empty
// list. That has to be a decision, written where the field is declared, so a
// list field tagged omitzero must say so with this line.
const omitzeroListDocLine = "null = does not apply"

func TestAnOmitzeroListSaysNullMeansDoesNotApply(t *testing.T) {
	missing, tagged := omitzeroListsWithoutDocLine(t, "..")
	if tagged == 0 {
		t.Fatal("no list field tagged omitzero was found: the scan is broken (business/Cycle/burndown.go has seven)")
	}
	for _, m := range missing {
		t.Errorf("%s: a list field tagged omitzero is left out of the answer when nil; say why with a %q comment on it, or drop omitzero so it is sent as []", m, "// "+omitzeroListDocLine)
	}
}

func TestTheOmitzeroListScanFindsAFieldWithoutItsLine(t *testing.T) {
	src := `package p
type A struct {
	Said    []int    ` + "`json:\"said,omitzero\"`" + ` // null = does not apply
	// null = does not apply
	Above   []string ` + "`json:\"above,omitzero\"`" + `
	Silent  []int    ` + "`json:\"silent,omitzero\"`" + `
	Inline  struct {
		Deep []int ` + "`json:\"deep,omitempty,omitzero\"`" + `
	} ` + "`json:\"inline\"`" + `
	Plain   []int    ` + "`json:\"plain\"`" + `
	Fixed   [4]byte  ` + "`json:\"fixed,omitzero\"`" + `
	Map     map[string]int ` + "`json:\"map,omitzero\"`" + `
}`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	missing, tagged := omitzeroListsInFile(fset, f)
	var names []string
	for _, m := range missing {
		names = append(names, m[strings.LastIndex(m, " ")+1:])
	}
	if want := []string{"Silent", "Deep"}; !reflect.DeepEqual(names, want) || tagged != 4 {
		t.Fatalf("missing = %v (tagged %d), want %v (tagged 4)", names, tagged, want)
	}
}

// omitzeroListsWithoutDocLine scans every non-test Go file under root for
// struct fields of slice type whose json tag has omitzero, and returns those
// without the doc line, plus how many such fields it saw.
func omitzeroListsWithoutDocLine(t *testing.T, root string) ([]string, int) {
	t.Helper()
	var missing []string
	tagged := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (strings.HasPrefix(n, ".") || n == "vendor" || n == "node_modules" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		m, n := omitzeroListsInFile(fset, f)
		for _, s := range m {
			rel, _ := filepath.Rel(root, s)
			missing = append(missing, filepath.ToSlash(rel))
		}
		tagged += n
		return nil
	})
	if err != nil {
		t.Fatalf("reading %s: %v", root, err)
	}
	sort.Strings(missing)
	return missing, tagged
}

func omitzeroListsInFile(fset *token.FileSet, f *ast.File) ([]string, int) {
	var missing []string
	tagged := 0
	ast.Inspect(f, func(n ast.Node) bool {
		st, ok := n.(*ast.StructType)
		if !ok {
			return true
		}
		for _, fld := range st.Fields.List {
			at, ok := fld.Type.(*ast.ArrayType)
			if !ok || at.Len != nil || fld.Tag == nil || !jsonTagHasOmitzero(fld.Tag.Value) {
				continue
			}
			tagged++
			if strings.Contains(fld.Doc.Text(), omitzeroListDocLine) || strings.Contains(fld.Comment.Text(), omitzeroListDocLine) {
				continue
			}
			name := "(embedded)"
			if len(fld.Names) > 0 {
				name = fld.Names[0].Name
			}
			pos := fset.Position(fld.Pos())
			missing = append(missing, fmt.Sprintf("%s:%d %s", pos.Filename, pos.Line, name))
		}
		return true
	})
	return missing, tagged
}

func jsonTagHasOmitzero(lit string) bool {
	tag := reflect.StructTag(strings.Trim(lit, "`"))
	opts := strings.Split(tag.Get("json"), ",")
	for _, o := range opts[1:] {
		if o == "omitzero" {
			return true
		}
	}
	return false
}
