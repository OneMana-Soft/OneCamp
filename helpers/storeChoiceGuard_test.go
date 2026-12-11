package helpers

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Every Postgres table declares its store, and none quietly copies Dgraph.
//
// WHY. The store audit of 2 Dec 2026 (66 days of migrations, 173..629) found
// four features Dgraph already implements built again in Postgres (doc
// mentions, row comments, event files, restricted-task grants), four copies
// of graph data with no sync rule, and ten features that exist twice in code.
// The owner: "we should not implement feature that already exists using
// dgraph ... make sure it does not happen again". So:
//
//  1. HEADER. Every up-migration from storeChoiceFrom on starts with
//     `-- store-choice: <why Postgres> | dgraph-checked: <types/predicates searched>`.
//  2. REGISTRY. migrations/STORE-OWNERSHIP.md lists every live table (every
//     CREATE TABLE, following RENAME TO and DROP TABLE in version order): a
//     table missing from it fails with the line to add, and a listed table
//     that no longer exists fails too.
//  3. DGRAPH MATCH. A table whose name, or a word of it singularised, is a
//     Dgraph type (events -> Event, thread_comments -> Comment), or which has
//     two or more columns that are "<type>_<column>" predicates of one type,
//     is class J with a reason, or a DEBT entry.
//  4. DEBT RATCHET. The DEBT-D/DEBT-P/DEBT-F entries (tables and
//     "table.column" rows) never grow: a head that retires one removes its
//     entry and lowers storeDebtBaseline.
//
// It reads migrations/*.up.sql and initializers/dgraphInit/connectDgraphDB.go,
// as dgraphSchemaGuard_test.go does. No database, no runtime code.

// storeChoiceFrom is the first migration that must carry the store-choice
// header: the first number free in the migration ledger on 2 Dec 2026.
const storeChoiceFrom = 632

// storeDebtBaseline is how many DEBT entries STORE-OWNERSHIP.md holds (MAIN's
// rulings on the store audit, 2 Dec 2026). It only goes down.
const storeDebtBaseline = 14

func TestStoreChoiceHoldsOnTheTree(t *testing.T) {
	migs, err := readStoreMigrations("../migrations")
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 400 {
		t.Fatalf("read only %d up-migrations: the guard is reading the wrong place", len(migs))
	}
	schema, err := os.ReadFile("../initializers/dgraphInit/connectDgraphDB.go")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := os.ReadFile("../migrations/STORE-OWNERSHIP.md")
	if err != nil {
		t.Fatalf("%v: every Postgres table is listed there with its owner, class and reason", err)
	}
	if n := len(parseDgraphTypes(string(schema))); n < 20 {
		t.Fatalf("parsed only %d Dgraph types from connectDgraphDB.go: the parser no longer reads the schema", n)
	}
	for _, p := range storeChoiceProblems(migs, string(registry), string(schema), storeChoiceFrom, storeDebtBaseline) {
		t.Error(p)
	}
}

// The fixtures in testdata/storechoice hold one case per problem the guard
// must find; nothing else in them is wrong.
func TestStoreChoiceFindsEachProblem(t *testing.T) {
	dir := filepath.Join("testdata", "storechoice")
	migs, err := readStoreMigrations(filepath.Join(dir, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(dir, "dgraph-schema.txt"))
	if err != nil {
		t.Fatal(err)
	}
	registry, err := os.ReadFile(filepath.Join(dir, "registry.md"))
	if err != nil {
		t.Fatal(err)
	}
	live := liveStoreTables(migs)
	if _, ok := live["things"]; !ok {
		t.Fatalf("a rename is followed: things (items renamed) is not live: %v", storeSortedKeys(live))
	}
	for _, gone := range []string{"items", "gone"} {
		if _, ok := live[gone]; ok {
			t.Errorf("%s was renamed or dropped but is still live", gone)
		}
	}
	if live["notes"] == nil || live["notes"].cols["pinned"] || !live["notes"].cols["body"] {
		t.Errorf("notes keeps body and loses pinned (added in 4, dropped in 5): %v", live["notes"])
	}
	if !live["things"].cols["colour"] || !live["things"].cols["label"] {
		t.Errorf("things keeps its columns and gains colour: %v", storeSortedKeys(live["things"].cols))
	}
	const from = 4
	cases := []struct {
		name     string
		baseline int
		want     []string
	}{
		{"at the baseline", 3, nil},
		{"one DEBT too many fails", 2, []string{"3 DEBT entries, more than storeDebtBaseline 2"}},
		{"fewer DEBT entries lower the baseline", 4, []string{"lower storeDebtBaseline to 3"}},
	}
	always := []string{
		"comments2 (3_comments2.up.sql) is not in STORE-OWNERSHIP.md",
		"| comments2 | <owner feature> | J | <why Postgres, and what Dgraph already holds> | |",
		"ghost is in STORE-OWNERSHIP.md but no migration leaves it live",
		"4_no_header.up.sql has no `-- store-choice:",
		"5_half_header.up.sql has no `-- store-choice:",
		"post_comments matches Dgraph type Comment",
		"things.shade is a DEBT column that things does not have",
	}
	for _, c := range cases {
		got := storeChoiceProblems(migs, string(registry), string(schema), from, c.baseline)
		want := append(append([]string{}, always...), c.want...)
		for _, w := range want {
			if !storeAnyContains(got, w) {
				t.Errorf("%s: no problem says %q; got:\n  %s", c.name, w, strings.Join(got, "\n  "))
			}
		}
		// The two lines of the missing-table message are one problem.
		if len(got) != len(want)-1 {
			t.Errorf("%s: %d problems, want %d:\n  %s", c.name, len(got), len(want)-1, strings.Join(got, "\n  "))
		}
	}
}

func TestStoreDgraphMatch(t *testing.T) {
	types := map[string][]string{
		"Event":     {"event_title", "event_start_time"},
		"Comment":   {"comment_text", "comment_by"},
		"Recording": {"recording_egress_id", "recording_status"},
		"Mention":   {"mention_users"},
		"Activity":  {"activity_kind"},
		"Status":    {"status_name"},
		"CalEvent":  {"cal_event_uuid", "cal_event_title", "cal_event_kind"},
	}
	cases := []struct {
		table string
		cols  []string
		want  string
	}{
		{"events", nil, "Event"},
		{"thread_comments", nil, "Comment"},
		{"call_recordings", nil, "Recording"},
		{"resource_mentions", nil, "Mention"},
		{"user_activities", nil, "Activity"},
		{"task_statuses", nil, "Status"},
		{"cal_events", nil, "CalEvent"},
		{"notes", []string{"text", "by"}, "Comment"},
		{"notes", []string{"text", "id", "created_at"}, ""},
		{"holds", []string{"title", "kind"}, "CalEvent"},
		{"ledgers", []string{"amount"}, ""},
	}
	for _, c := range cases {
		cols := map[string]bool{}
		for _, col := range c.cols {
			cols[col] = true
		}
		if got := storeDgraphMatch(c.table, cols, types); got != c.want {
			t.Errorf("storeDgraphMatch(%s, %v) = %q, want %q", c.table, c.cols, got, c.want)
		}
	}
}

type storeMigration struct {
	num  int
	name string
	body string
}

var storeMigrationName = regexp.MustCompile(`^(\d+)_.+\.up\.sql$`)

// readStoreMigrations reads dir's up-migrations in version order.
func readStoreMigrations(dir string) ([]storeMigration, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	var migs []storeMigration
	for _, p := range paths {
		m := storeMigrationName.FindStringSubmatch(filepath.Base(p))
		if m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		body, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		migs = append(migs, storeMigration{num: n, name: filepath.Base(p), body: string(body)})
	}
	sort.Slice(migs, func(i, j int) bool { return migs[i].num < migs[j].num })
	return migs, nil
}

var storeChoiceHeader = regexp.MustCompile(`(?m)^--\s*store-choice:(.*)\|\s*dgraph-checked:(.*)$`)

// missingStoreHeaders names each migration from `from` on without a
// store-choice header whose two parts are both filled in.
func missingStoreHeaders(migs []storeMigration, from int) []string {
	var out []string
	for _, m := range migs {
		if m.num < from {
			continue
		}
		h := storeChoiceHeader.FindStringSubmatch(m.body)
		if h == nil || storeFilled(h[1]) == "" || storeFilled(h[2]) == "" {
			out = append(out, fmt.Sprintf("%s has no `-- store-choice: <why Postgres> | dgraph-checked: <types/predicates searched>` line with both parts filled in (every migration from %d on): grep connectDgraphDB.go, models/dgraph and domain for the entity first, and reuse the feature that holds it", m.name, from))
		}
	}
	return out
}

// storeFilled is s trimmed, or "" when s is still the <placeholder>.
func storeFilled(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") {
		return ""
	}
	return s
}

type storeTable struct {
	from string // the migration that created it
	cols map[string]bool
}

var (
	sqlDDL         = regexp.MustCompile(`(?is)\b(create\s+table\s+(?:if\s+not\s+exists\s+)?"?([a-z_][a-z0-9_]*)"?\s*\(|alter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?"?([a-z_][a-z0-9_]*)"?\s+([^;]*)|drop\s+table\s+(?:if\s+exists\s+)?([a-z_][a-z0-9_]*(?:\s*,\s*[a-z_][a-z0-9_]*)*))`)
	sqlRenameTable = regexp.MustCompile(`(?is)^rename\s+to\s+"?([a-z_][a-z0-9_]*)`)
	sqlRenameCol   = regexp.MustCompile(`(?is)^rename\s+(?:column\s+)?"?([a-z_][a-z0-9_]*)"?\s+to\s+"?([a-z_][a-z0-9_]*)`)
	sqlAddCol      = regexp.MustCompile(`(?is)^add\s+(?:column\s+)?(?:if\s+not\s+exists\s+)?"?([a-z_][a-z0-9_]*)`)
	sqlDropCol     = regexp.MustCompile(`(?is)^drop\s+(?:column\s+)?(?:if\s+exists\s+)?"?([a-z_][a-z0-9_]*)`)
)

// Words that open a table constraint, not a column.
var sqlNotColumn = map[string]bool{"constraint": true, "primary": true, "unique": true, "foreign": true, "check": true, "exclude": true, "like": true}

// liveStoreTables replays every CREATE TABLE, ALTER TABLE and DROP TABLE in
// version order (DO blocks included) and returns the tables left, with
// their columns.
func liveStoreTables(migs []storeMigration) map[string]*storeTable {
	live := map[string]*storeTable{}
	for _, m := range migs {
		body := sqlLineComment.ReplaceAllString(m.body, "")
		for _, ix := range sqlDDL.FindAllStringSubmatchIndex(body, -1) {
			group := func(i int) string {
				if ix[2*i] < 0 {
					return ""
				}
				return strings.ToLower(body[ix[2*i]:ix[2*i+1]])
			}
			switch {
			case group(2) != "":
				name := group(2)
				if _, ok := live[name]; ok {
					continue // IF NOT EXISTS on a live table changes nothing
				}
				live[name] = &storeTable{from: m.name, cols: sqlCreateColumns(body[ix[1]:])}
			case group(3) != "":
				t, ok := live[group(3)]
				if !ok {
					continue
				}
				for _, action := range sqlSplitTopLevel(group(4)) {
					action = strings.TrimSpace(action)
					if r := sqlRenameTable.FindStringSubmatch(action); r != nil {
						delete(live, group(3))
						live[strings.ToLower(r[1])] = t
						continue
					}
					first := strings.ToLower(strings.Fields(action + " x x")[1])
					if sqlNotColumn[first] {
						continue
					}
					if r := sqlRenameCol.FindStringSubmatch(action); r != nil && strings.ToLower(r[1]) != "constraint" {
						delete(t.cols, strings.ToLower(r[1]))
						t.cols[strings.ToLower(r[2])] = true
					} else if r := sqlAddCol.FindStringSubmatch(action); r != nil {
						t.cols[strings.ToLower(r[1])] = true
					} else if r := sqlDropCol.FindStringSubmatch(action); r != nil {
						delete(t.cols, strings.ToLower(r[1]))
					}
				}
			case group(5) != "":
				for _, name := range strings.Split(group(5), ",") {
					delete(live, strings.TrimSpace(name))
				}
			}
		}
	}
	return live
}

// sqlCreateColumns reads the column names of a CREATE TABLE body; rest starts
// just after its opening parenthesis.
func sqlCreateColumns(rest string) map[string]bool {
	depth, end := 1, len(rest)
	for i, r := range rest {
		if r == '(' {
			depth++
		} else if r == ')' {
			depth--
			if depth == 0 {
				end = i
				break
			}
		}
	}
	cols := map[string]bool{}
	for _, item := range sqlSplitTopLevel(rest[:end]) {
		f := strings.Fields(item)
		if len(f) == 0 {
			continue
		}
		name := strings.ToLower(strings.Trim(f[0], `"`))
		if !sqlNotColumn[name] {
			cols[name] = true
		}
	}
	return cols
}

// sqlSplitTopLevel splits s on the commas outside parentheses.
func sqlSplitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

var (
	dgraphTypeBlock = regexp.MustCompile(`(?m)^\s*type\s+([A-Z][A-Za-z0-9_]*)\s*\{([^}]*)\}`)
	dgraphTypeField = regexp.MustCompile(`(?m)^\s*([a-z][a-z0-9_.]*)`)
)

// parseDgraphTypes returns each Dgraph type with its predicates.
func parseDgraphTypes(schema string) map[string][]string {
	types := map[string][]string{}
	for _, b := range dgraphTypeBlock.FindAllStringSubmatch(schema, -1) {
		for _, f := range dgraphTypeField.FindAllStringSubmatch(b[2], -1) {
			types[b[1]] = append(types[b[1]], f[1])
		}
	}
	return types
}

// Columns nearly every table has, which say nothing about what it stores.
var storeBookkeepingCols = map[string]bool{"id": true, "uuid": true, "created_at": true, "updated_at": true, "deleted_at": true}

// storeDgraphMatch returns the Dgraph type a table looks like, or "".
func storeDgraphMatch(table string, cols map[string]bool, types map[string][]string) string {
	names := storeSortedKeys(types)
	words := append(strings.Split(table, "_"), strings.ReplaceAll(table, "_", ""))
	for _, ty := range names {
		for _, w := range words {
			if w == strings.ToLower(ty) || storeSingular(w) == strings.ToLower(ty) {
				return ty
			}
		}
	}
	for _, ty := range names {
		preds := map[string]bool{}
		for _, p := range types[ty] {
			preds[p] = true
		}
		n := 0
		for c := range cols {
			if storeBookkeepingCols[c] {
				continue
			}
			if preds[strings.ToLower(ty)+"_"+c] || preds[storeSnake(ty)+"_"+c] {
				n++
			}
		}
		if n >= 2 {
			return ty
		}
	}
	return ""
}

func storeSingular(w string) string {
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 3:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "uses"), strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"), strings.HasSuffix(w, "shes"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss"):
		return w[:len(w)-1]
	}
	return w
}

// storeSnake turns CalEvent into cal_event.
func storeSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

type storeRow struct {
	name, owner, class, reason, item string
	line                             int
}

var storeClasses = map[string]bool{"J": true, "DEBT-D": true, "DEBT-P": true, "DEBT-F": true}

// parseStoreRegistry reads the rows of STORE-OWNERSHIP.md's table:
// | table | owner feature | class | reason | item |
func parseStoreRegistry(text string) ([]storeRow, []string) {
	var rows []storeRow
	var bad []string
	seen := map[string]int{}
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "| table ") || strings.HasPrefix(line, "|---") || strings.HasPrefix(line, "| ---") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		if len(cells) != 5 {
			bad = append(bad, fmt.Sprintf("STORE-OWNERSHIP.md:%d has %d cells, want 5 (| table | owner feature | class | reason | item |)", i+1, len(cells)))
			continue
		}
		r := storeRow{line: i + 1}
		for j, p := range []*string{&r.name, &r.owner, &r.class, &r.reason, &r.item} {
			*p = strings.TrimSpace(cells[j])
		}
		switch {
		case r.name == "" || r.owner == "":
			bad = append(bad, fmt.Sprintf("STORE-OWNERSHIP.md:%d names no table or no owner feature", r.line))
		case !storeClasses[r.class]:
			bad = append(bad, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s has class %q, want J, DEBT-D, DEBT-P or DEBT-F", r.line, r.name, r.class))
		case strings.HasPrefix(r.class, "DEBT-") && (r.reason == "" || r.item == ""):
			bad = append(bad, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s is %s with no reason or no audit item", r.line, r.name, r.class))
		case seen[r.name] > 0:
			bad = append(bad, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s is listed again (first at line %d)", r.line, r.name, seen[r.name]))
		default:
			seen[r.name] = r.line
			rows = append(rows, r)
		}
	}
	return rows, bad
}

// storeChoiceProblems runs the four rules and returns one line per problem.
func storeChoiceProblems(migs []storeMigration, registry, schema string, from, debtBaseline int) []string {
	problems := missingStoreHeaders(migs, from)
	live := liveStoreTables(migs)
	types := parseDgraphTypes(schema)
	rows, bad := parseStoreRegistry(registry)
	problems = append(problems, bad...)

	listed := map[string]storeRow{}
	debts := 0
	for _, r := range rows {
		if strings.HasPrefix(r.class, "DEBT-") {
			debts++
		}
		if table, col, ok := strings.Cut(r.name, "."); ok {
			if t := live[table]; t == nil || !t.cols[col] {
				problems = append(problems, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s is a DEBT column that %s does not have: remove the row (and lower storeDebtBaseline) once it is gone", r.line, r.name, table))
			} else if !strings.HasPrefix(r.class, "DEBT-") {
				problems = append(problems, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s: a table.column row is a DEBT entry", r.line, r.name))
			}
			continue
		}
		listed[r.name] = r
		if live[r.name] == nil {
			problems = append(problems, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s is in STORE-OWNERSHIP.md but no migration leaves it live: remove the row", r.line, r.name))
		}
	}
	for _, name := range storeSortedKeys(live) {
		t := live[name]
		match := storeDgraphMatch(name, t.cols, types)
		r, ok := listed[name]
		if !ok {
			msg := fmt.Sprintf("%s (%s) is not in STORE-OWNERSHIP.md: add the line\n  | %s | <owner feature> | J | <why Postgres, and what Dgraph already holds> | |", name, t.from, name)
			if match != "" {
				msg += fmt.Sprintf("\n  It matches Dgraph type %s (connectDgraphDB.go): if the feature exists there, reuse it instead of a table", match)
			}
			problems = append(problems, msg)
			continue
		}
		if match != "" && r.class == "J" && r.reason == "" {
			problems = append(problems, fmt.Sprintf("STORE-OWNERSHIP.md:%d %s matches Dgraph type %s: as class J it needs a reason (why Postgres, what the graph holds), or it is a DEBT entry", r.line, name, match))
		}
	}
	switch {
	case debts > debtBaseline:
		problems = append(problems, fmt.Sprintf("%d DEBT entries, more than storeDebtBaseline %d: a new table or column does not copy Dgraph or build a feature twice", debts, debtBaseline))
	case debts < debtBaseline:
		problems = append(problems, fmt.Sprintf("%d DEBT entries now, fewer than %d: lower storeDebtBaseline to %d", debts, debtBaseline, debts))
	}
	return problems
}

func storeSortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func storeAnyContains(lines []string, want string) bool {
	for _, l := range lines {
		if strings.Contains(l, want) {
			return true
		}
	}
	return false
}
