package provider

// V-1493: a priority the import wizard offers, and ApplyPriorityMap applies,
// is one the store keeps. The wizard offers Urgent, High, Medium, Low and No
// priority as a mapping's target, and each provider's DefaultPriorityMap
// prefills urgent and none. import_priority_mappings (migration 60) kept only
// low, medium and high, so the one transaction that saves an import's map
// failed on its first urgent or none row and the whole map was lost.
//
// This reads the check the newest migration gives target_priority; the
// integration guard (tests/integration/import_checks_fit_test.go) reads the
// migrated schema itself.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	taskPriority "github.com/akashc777/OneCamp/business/TaskPriority"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

func TestAnImportSavesEveryPriorityTheWizardOffers(t *testing.T) {
	allowed, from := newestPriorityTargets(t)
	// Every target the application maps to: each priority, and none.
	for _, p := range append(append([]string{}, dgraphStruct.VALID_TASK_PRIORITIES...), "") {
		if !taskPriority.IsOrNone(p) || ApplyPriorityMap("x", map[string]string{"x": p}, nil) != p {
			continue // not a target the application keeps
		}
		if !allowed[p] {
			t.Errorf("priority target %q is applied by ApplyPriorityMap and offered by the import wizard, but import_priority_mappings refuses it (%s allows %v)", p, from, keys(allowed))
		}
	}
}

// newestPriorityTargets is the set the newest migration's check on
// import_priority_mappings.target_priority allows, and that migration's name.
func newestPriorityTargets(t *testing.T) (map[string]bool, string) {
	t.Helper()
	files, err := filepath.Glob("../../../migrations/*.up.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found: %v", err)
	}
	check := regexp.MustCompile(`(?s)target_priority\s+IN\s*\(([^)]*)\)`)
	newest, from := -1, ""
	var values []byte
	for _, f := range files {
		n, err := strconv.Atoi(strings.SplitN(filepath.Base(f), "_", 2)[0])
		if err != nil || n <= newest {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := check.FindSubmatch(b); m != nil {
			newest, from, values = n, filepath.Base(f), m[1]
		}
	}
	if from == "" {
		t.Fatal("found no check on import_priority_mappings.target_priority; the test no longer reads the schema")
	}
	allowed := map[string]bool{}
	for _, v := range strings.Split(string(values), ",") {
		allowed[strings.Trim(strings.TrimSpace(v), "'")] = true
	}
	return allowed, from
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, "'"+k+"'")
	}
	return out
}
