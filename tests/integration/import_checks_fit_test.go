//go:build integration
// +build integration

package integration_test

// Every value the code can write into an import table fits that table's
// check. V-1493: the import wizard and every provider's defaults map a
// priority to urgent or to none, but import_priority_mappings' check (migration
// 60) kept only low, medium and high, so the map was refused whole and lost.
// A check and the Go values written into it are kept in two places; this
// reads every check on an import_* table from the migrated schema and holds
// it to the one Go source of truth each is written from. A check with no
// source here fails, unless it is listed in unmapped with why.
//
// Run: go test -tags=integration ./tests/integration/ -run TestEveryValueAnImportWritesFitsItsCheck -v

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	importProvider "github.com/akashc777/OneCamp/business/Import/provider"
	_ "github.com/akashc777/OneCamp/business/Import/providers"
	taskPriority "github.com/akashc777/OneCamp/business/TaskPriority"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/tests/integration"
)

// importChecksFloor is how many checks the import tables had when this was
// written (24 Nov 2026): fewer found means the query has gone blind.
const importChecksFloor = 12

func TestEveryValueAnImportWritesFitsItsCheck(t *testing.T) {
	env := integration.SetupEnv(t)

	// The Go source of truth each check is written from.
	const models = "../../models/postgres/"
	sources := map[string]func(t *testing.T) []string{
		// What KeepChoices accepts: taskPriority.IsOrNone.
		"import_priority_mappings_target_priority_check": func(t *testing.T) []string {
			out := append(slices.Clone(dgraphStruct.VALID_TASK_PRIORITIES), "")
			for _, p := range out {
				if !taskPriority.IsOrNone(p) {
					t.Errorf("%q is listed as a priority but taskPriority.IsOrNone refuses it", p)
				}
			}
			return out
		},
		// What KeepChoices accepts, and ApplyStatusMap applies.
		"import_status_mappings_target_status_check": func(*testing.T) []string { return dgraphStruct.VALID_TASK_STATUSES },
		"import_jobs_status_check": func(t *testing.T) []string {
			return append(goConsts(t, models+"Import", "Status"), goConsts(t, models+"SlackImport", "Status")...)
		},
		"import_jobs_source_check": func(t *testing.T) []string {
			return append(goConsts(t, models+"Import", "Source"), goConsts(t, models+"SlackImport", "Source")...)
		},
		"import_chunks_status_check":          func(t *testing.T) []string { return goConsts(t, models+"Import", "ChunkStatus") },
		"import_errors_severity_check":        func(t *testing.T) []string { return goConsts(t, models+"Import", "Severity") },
		"import_access_changes_kind_check":    func(t *testing.T) []string { return goConsts(t, models+"ImportReview", "Change") },
		"import_access_reviews_gap_check":     func(t *testing.T) []string { return goConsts(t, models+"ImportReview", "Gap") },
		"import_access_reviews_state_check":   func(t *testing.T) []string { return goConsts(t, models+"ImportReview", "State") },
		"import_member_reviews_outcome_check": func(t *testing.T) []string { return goConsts(t, models+"ImportReview", "Outcome") },
		"import_member_reviews_reason_check":  func(t *testing.T) []string { return goConsts(t, models+"ImportReview", "Reason") },
		// A connection is saved under its provider's name: the providers that
		// take one (business/Import SaveConnection, through Discover or a
		// sign-in).
		"import_oauth_tokens_provider_check": func(*testing.T) []string {
			var out []string
			for _, name := range importProvider.Names() {
				p := importProvider.Get(name)
				typ := reflect.TypeOf(p)
				if typ.Kind() == reflect.Pointer {
					typ = typ.Elem() // a pointer type has no package path of its own
				}
				if !strings.HasPrefix(typ.PkgPath(), "github.com/akashc777/OneCamp/business/Import/providers/") {
					continue // a test's stand-in
				}
				_, discovers := p.(importProvider.Discoverer)
				_, signsIn := p.(importProvider.OAuthConnector)
				if discovers || signsIn {
					out = append(out, name)
				}
			}
			return out
		},
	}
	// Checks written from no Go list, and why. None today.
	unmapped := map[string]string{}

	rows, err := env.PG.Query(`SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint
		WHERE contype = 'c' AND conrelid::regclass::text LIKE 'import\_%' ORDER BY conname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	quoted := regexp.MustCompile(`'((?:[^']|'')*)'`)
	seen := map[string]bool{}
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			t.Fatal(err)
		}
		seen[name] = true
		source, ok := sources[name]
		if !ok {
			if _, listed := unmapped[name]; !listed {
				t.Errorf("%s (%s) has no Go source of truth here: map it, or list it in unmapped with why", name, def)
			}
			continue
		}
		allowed := map[string]bool{}
		for _, m := range quoted.FindAllStringSubmatch(def, -1) {
			allowed[strings.ReplaceAll(m[1], "''", "'")] = true
		}
		values := source(t)
		if len(values) == 0 {
			t.Errorf("%s: its Go source lists no values; the guard has gone blind", name)
		}
		for _, v := range values {
			if !allowed[v] {
				t.Errorf("%s refuses %q, which the code can write (the check: %s)", name, v, def)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seen) < importChecksFloor {
		t.Errorf("found %d checks on the import tables, want at least %d: the query no longer sees them", len(seen), importChecksFloor)
	}
	for name := range sources {
		if !seen[name] {
			t.Errorf("%s is mapped here but the schema has no such check: rename or drop its entry", name)
		}
	}
}

// goConsts is every string constant of the package in dir whose name starts
// with prefix and an upper-case letter after it (Status matches StatusDone,
// not Statuses): a const block, read from its source, as Go can't list one.
func goConsts(t *testing.T, dir, prefix string) []string {
	t.Helper()
	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pkg := range pkgs {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.CONST {
					continue
				}
				for _, s := range g.Specs {
					vs := s.(*ast.ValueSpec)
					for i, n := range vs.Names {
						rest := strings.TrimPrefix(n.Name, prefix)
						if rest == n.Name || rest == "" || rest[0] < 'A' || rest[0] > 'Z' || i >= len(vs.Values) {
							continue
						}
						lit, ok := vs.Values[i].(*ast.BasicLit)
						if !ok || lit.Kind != token.STRING {
							continue
						}
						if v, err := strconv.Unquote(lit.Value); err == nil {
							out = append(out, v)
						}
					}
				}
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}
