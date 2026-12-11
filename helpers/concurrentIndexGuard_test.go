package helpers

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// V-1359. A migration that builds an index CONCURRENTLY runs outside a
// transaction, so a build that stops half way leaves the index INVALID, and the
// rerun's IF NOT EXISTS skips it while sqlx records the migration as applied.
// migrate_up (Makefile-distribute: the install and every update) and
// migrate_server_up (Makefile: our servers) end in invalidIndexCheck, which
// stops on any INVALID index and names the migration that builds it.
// tests/integration/invalid_index_test.go runs it against a real one; this
// holds every CONCURRENTLY migration to a shape it can name, and both migrate
// targets to ending in it.
const invalidIndexCheck = "other-services/postgres/invalid_indexes.sh"

// withInvalidIndexCheck puts the check into a scratch install or checkout at
// its path, as the archive and the checkout carry it, for the tests that run
// a migrate target there. Their stand-in docker answers its psql with the
// marker line a clean database gives ("checked").
func withInvalidIndexCheck(t *testing.T, dir string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", invalidIndexCheck))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(invalidIndexCheck)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, invalidIndexCheck), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// standInDocker returns a directory holding a stand-in docker for the tests
// that run a migrate target or the check. It answers migrate_up's network
// lookups, records each `docker run` (its arguments, and the DATABASE_URL it
// was given by name) in run.log and each `docker compose` command line in
// compose.log, and answers psql with psqlOut ("checked" alone is a clean
// database); answerPsql changes the answer.
func standInDocker(t *testing.T, psqlOut ...string) string {
	t.Helper()
	bin := t.TempDir()
	answerPsql(t, bin, psqlOut...)
	fake := `#!/bin/sh
case "$1" in
  compose) printf '%s\n' "$*" >> "` + filepath.Join(bin, "compose.log") + `"
           case " $* " in *" psql "*) cat "` + filepath.Join(bin, "psql.out") + `";; *" ps "*) echo cid0123;; esac; exit 0;;
  inspect) echo "onecamp_onecamp-shared-net "; exit 0;;
  run) for a in "$@"; do printf 'ARG %s\n' "$a"; done > "` + filepath.Join(bin, "run.log") + `"
       printf 'ENV DATABASE_URL=%s\n' "$DATABASE_URL" >> "` + filepath.Join(bin, "run.log") + `"; exit 0;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// answerPsql sets what the stand-in's psql prints, one row per line; none at
// all is a psql that exits 0 having read nothing.
func answerPsql(t *testing.T, bin string, lines ...string) {
	t.Helper()
	body := strings.Join(lines, "\n")
	if body != "" {
		body += "\n"
	}
	if err := os.WriteFile(filepath.Join(bin, "psql.out"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// composeKeepsTheDatabaseAway fails if a docker compose command line the
// stand-in recorded holds a secret or a database URL (CR-636 D1: a URL on
// psql's command line is in the process list), or if none ran psql, which
// would mean the check never ran.
func composeKeepsTheDatabaseAway(t *testing.T, bin, what string, secrets ...string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(bin, "compose.log"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ranPsql := false
	for _, l := range strings.Split(string(raw), "\n") {
		ranPsql = ranPsql || strings.Contains(" "+l+" ", " psql ")
		for _, s := range append([]string{"postgres://"}, secrets...) {
			if strings.Contains(l, s) {
				t.Errorf("%s put a secret or a database URL on a docker compose command line: %s", what, l)
			}
		}
	}
	if !ranPsql {
		t.Errorf("%s never ran psql through docker compose, so the index check did not run:\n%s", what, raw)
	}
}

// migrateStopsOnAnInvalidIndex runs `make <args>` (a migrate target) in dir
// against a stand-in psql that answers one INVALID index. make must stop
// (CR-635 R1: a recipe that swallowed the check's exit passed every test),
// name the index, and print neither psql's command line nor a secret or
// database URL (CR-636 D1: a repair line that printed the command put a URL
// on it on the terminal); no compose command line may carry one either.
//
// The repair line is a make command, run here exactly as printed (and its
// target bare, as an operator opens psql): it must exist in this Makefile,
// hand psql the SQL (also for quotedIndex), and keep the URL off psql's
// command line even with one in its environment, as migrate_up exports it
// (CR-635 FIX-6), and make must not echo that command line. Its stdin is not
// a terminal, so even the bare target runs psql with -T (CR-647 FIX-2). Both
// Makefiles' secrets guards run it in their scratch.
func migrateStopsOnAnInvalidIndex(t *testing.T, dir string, args []string, dbPassword string, secrets ...string) {
	t.Helper()
	secrets = append([]string{dbPassword}, secrets...)
	bin := standInDocker(t, "public.idx_x idx_x t -", quotedIndex+" Idx'$q t -", "checked")
	what := "make " + strings.Join(args, " ")
	cmd := exec.Command("make", append([]string{"--no-print-directory"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Errorf("%s passed with an INVALID index, so a half-built index goes through as applied:\n%s", what, out)
	}
	if !strings.Contains(string(out), "FAIL  index public.idx_x on t is INVALID") {
		t.Errorf("%s with an INVALID index does not name it:\n%s", what, out)
	}
	for _, l := range strings.Split(string(out), "\n") {
		for _, s := range append([]string{"postgres://", "exec -T postgres"}, secrets...) {
			if strings.Contains(l, s) {
				t.Errorf("%s printed psql's command line, a secret or a database URL: %s", what, l)
			}
		}
	}
	composeKeepsTheDatabaseAway(t, bin, what, secrets...)

	const sql = "REINDEX INDEX CONCURRENTLY public.idx_x;"
	m := regexp.MustCompile(`(?m)repair:   (make [^\n]*) SQL='` + regexp.QuoteMeta(sql) + `'$`).FindStringSubmatch(string(out))
	if m == nil {
		t.Errorf("%s prints no repair line runnable as printed (repair:   make <target> SQL='%s'):\n%s", what, sql, out)
		return
	}
	d := regexp.MustCompile(`(?m)repair:   (make [^\n]* SQL='REINDEX INDEX CONCURRENTLY public\."Idx[^\n]*)$`).FindStringSubmatch(string(out))
	if d == nil {
		t.Errorf("%s prints no repair line for the index %s:\n%s", what, quotedIndex, out)
		return
	}
	for _, r := range []struct{ line, sql string }{
		{m[0][len("repair:   "):], sql},
		{d[1], "REINDEX INDEX CONCURRENTLY " + quotedIndex + ";"},
		{m[1], ""},
	} {
		rbin := standInDocker(t, "REINDEX")
		cmd := exec.Command("sh", "-c", r.line)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "PATH="+rbin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"DATABASE_URL=postgres://onecamp:"+dbPassword+"@postgres:5432/onecamp?sslmode=disable")
		rout, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("the printed repair %q does not run in this Makefile: %v\n%s", r.line, err, rout)
			continue
		}
		composeKeepsTheDatabaseAway(t, rbin, r.line, secrets...)
		if strings.Contains(string(rout), "postgres psql") {
			t.Errorf("the printed repair %q echoed psql's command line (a recipe line without @):\n%s", r.line, rout)
		}
		raw, _ := os.ReadFile(filepath.Join(rbin, "compose.log"))
		if !strings.Contains(string(raw), "exec -T postgres psql") {
			t.Errorf("the printed repair %q asked docker for a terminal with stdin not one (no -T):\n%s", r.line, raw)
		}
		if r.sql != "" && !strings.Contains(string(raw), " -c "+r.sql) {
			t.Errorf("the printed repair %q did not hand psql the SQL %s:\n%s", r.line, r.sql, raw)
		}
	}
}

// quotedIndex is an INVALID index whose name holds a ' and a $ (CR-647
// FIX-1): its repair line must quote the ' for the shell and double the $
// for make, which expands a command-line value before the recipe gets it.
const quotedIndex = `public."Idx'$q"`

// The repair for each kind of INVALID index, with no database. A REINDEX
// CONCURRENTLY's leftover copy is dropped (CR-635 R2), and only a name that
// ends like one Postgres gives (NOTE-1); an index being built is waited for,
// never repaired; an index a migration builds is rebuilt and named with that
// migration; a psql that exits 0 printing nothing is a failure. No line holds
// psql's command line (CR-636 F1, and R2-2 for the none-checked line): a
// repair is the make command REPAIR_IN names, given the SQL, or without
// REPAIR_IN the SQL alone.
func TestTheInvalidIndexCheckNamesTheRepairForEachKind(t *testing.T) {
	const fk = "idx_fk_event_instance_answers_user_id"
	bin := standInDocker(t,
		"public.idx_y_ccnew idx_y_ccnew t -",
		"public.idx_w_ccnew_v idx_w_ccnew_v t -",
		"public.idx_z idx_z t 4242",
		"public."+fk+" "+fk+" event_instance_answers -",
		"checked")
	check := func(env ...string) (string, int) {
		t.Helper()
		cmd := exec.Command("sh", invalidIndexCheck, "migrations")
		cmd.Dir = repoRoot(t)
		cmd.Env = append(append(os.Environ(), "PSQL="+filepath.Join(bin, "docker")+" compose exec -T postgres psql -U onecamp -d onecamp", "RECHECK=make check_indexes"), env...)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return string(out), exit.ExitCode()
		case err != nil:
			t.Fatalf("the check did not run: %v\n%s", err, out)
		}
		return string(out), 0
	}
	out, code := check("REPAIR_IN=make psql")
	if code != 1 {
		t.Errorf("four INVALID indexes: exit %d, want 1\n%s", code, out)
	}
	for _, want := range []string{
		"repair:   make psql SQL='DROP INDEX CONCURRENTLY public.idx_y_ccnew;'",
		"repair:   make psql SQL='REINDEX INDEX CONCURRENTLY public.idx_w_ccnew_v;'",
		"index public.idx_z on t is being built now (pid 4242)",
		"built by: migrations/463_" + fk + ".up.sql",
		"repair:   make psql SQL='REINDEX INDEX CONCURRENTLY public." + fk + ";'",
		"then run the check again: make check_indexes",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the check does not print %q:\n%s", want, out)
		}
	}
	for _, never := range []string{"REINDEX INDEX CONCURRENTLY public.idx_y_ccnew;", "DROP INDEX CONCURRENTLY public.idx_w_ccnew_v;", "public.idx_z;", bin} {
		if strings.Contains(out, never) {
			t.Errorf("the check prints %q (a wrong repair, a repair for an index being built, or psql's command line):\n%s", never, out)
		}
	}
	if out, _ := check(); !strings.Contains(out, "REINDEX INDEX CONCURRENTLY public."+fk+";") || strings.Contains(out, bin) {
		t.Errorf("without REPAIR_IN the repair is not the SQL alone:\n%s", out)
	}
	answerPsql(t, bin)
	if out, code := check("REPAIR_IN=make psql"); code != 1 || !strings.Contains(out, "none was checked") || strings.Contains(out, bin) {
		t.Errorf("a psql that prints nothing: exit %d, want 1 and none checked, with no command line\n%s", code, out)
	}
	answerPsql(t, bin, "checked")
	if out, code := check("REPAIR_IN=make psql"); code != 0 || !strings.Contains(out, "ok    no INVALID index") || strings.Contains(out, bin) {
		t.Errorf("no INVALID index: exit %d, want 0 and ok, with no command line\n%s", code, out)
	}
}

var (
	concurrentIndexBuild = regexp.MustCompile(`(?i)\bCREATE\s+(UNIQUE\s+)?INDEX\s+CONCURRENTLY\b`)
	sqlLineComment       = regexp.MustCompile(`--[^\n]*`)
)

// uncheckedIndexMigrations returns why the check could not cover each
// migrations file in dir that builds an index CONCURRENTLY, and how many such
// files there are. The check's own --list says which index a file builds.
func uncheckedIndexMigrations(t *testing.T, root, dir string) (map[string]string, int) {
	t.Helper()
	listed, err := exec.Command("sh", filepath.Join(root, invalidIndexCheck), "--list", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("%s --list %s: %v\n%s", invalidIndexCheck, dir, err, listed)
	}
	named := map[string]bool{}
	for _, line := range strings.Split(string(listed), "\n") {
		if file, index, ok := strings.Cut(line, " "); ok && index != "" {
			named[filepath.Base(file)] = true
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	bad, builds := map[string]string{}, 0
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !concurrentIndexBuild.MatchString(sqlLineComment.ReplaceAllString(string(body), "")) {
			continue
		}
		builds++
		name := filepath.Base(f)
		if first, _, _ := strings.Cut(string(body), "\n"); strings.TrimSpace(first) != "-- no-transaction" {
			bad[name] = "its first line is not -- no-transaction, which sqlx reads to run it outside a transaction"
		} else if !named[name] {
			bad[name] = "the invalid-index check cannot read which index it builds (CREATE INDEX CONCURRENTLY [IF NOT EXISTS] <name> ON), so a half-built one could not be traced to this file"
		}
	}
	return bad, builds
}

func TestEveryConcurrentIndexMigrationIsCoveredByTheInvalidIndexCheck(t *testing.T) {
	root := repoRoot(t)
	bad, builds := uncheckedIndexMigrations(t, root, filepath.Join(root, "migrations"))
	if builds == 0 {
		t.Fatal("no migration builds an index CONCURRENTLY; this guard is watching nothing")
	}
	for file, why := range bad {
		t.Errorf("migrations/%s: %s", file, why)
	}
}

// The guard's own proof: a migration that names no index, and one that is
// not -- no-transaction, are each caught; a named one and a comment are not.
func TestTheConcurrentIndexGuardCatchesWhatTheCheckCouldNotName(t *testing.T) {
	root := repoRoot(t)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"1_named.up.sql":   "-- no-transaction\nCREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS idx_a\n  ON a (b);\n",
		"2_unnamed.up.sql": "-- no-transaction\nCREATE INDEX CONCURRENTLY ON a (b);\n",
		"3_in_tx.up.sql":   "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_c ON c (d);\n",
		"4_comment.up.sql": "-- once: CREATE INDEX CONCURRENTLY idx_e ON e (f);\nSELECT 1;\n",
		"5_plain.up.sql":   "CREATE INDEX IF NOT EXISTS idx_g ON g (h);\n",
		"6_down.down.sql":  "-- no-transaction\nCREATE INDEX CONCURRENTLY ON a (b);\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bad, builds := uncheckedIndexMigrations(t, root, dir)
	if builds != 3 || len(bad) != 2 || bad["2_unnamed.up.sql"] == "" || !strings.Contains(bad["3_in_tx.up.sql"], "no-transaction") {
		t.Fatalf("over the fixture: %d builds, %v; want 3 builds, 2_unnamed and 3_in_tx caught", builds, bad)
	}
}

// Both migrate targets end in their check target, the check targets run the
// script, and the script ships: other-services/ is in the customer archive.
func TestEveryMigrateEndsInTheInvalidIndexCheck(t *testing.T) {
	root := repoRoot(t)
	if !strings.Contains(releaseArchive[strings.SplitN(invalidIndexCheck, "/", 2)[0]], "other-services") {
		t.Errorf("%s is not in the customer archive (releaseArchive), so migrate_up could not run it", invalidIndexCheck)
	}
	for _, c := range []struct{ makefile, migrate, check string }{
		{"Makefile", "migrate_server_up", "migrate_server_check_indexes"},
		{"Makefile-distribute", "migrate_up", "check_indexes"},
	} {
		raw, err := os.ReadFile(filepath.Join(root, c.makefile))
		if err != nil {
			t.Fatal(err)
		}
		mk := string(raw)
		lines := strings.Split(strings.TrimSpace(recipeOf(t, mk, c.migrate)), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); !strings.HasPrefix(last, "@$(MAKE) ") || !strings.HasSuffix(last, " "+c.check) {
			t.Errorf("%s: %s ends in %q, not in %s, so a half-built index passes as applied", c.makefile, c.migrate, last, c.check)
		}
		if !strings.Contains(recipeOf(t, mk, c.check), "sh "+invalidIndexCheck+" migrations") {
			t.Errorf("%s: %s does not run %s over migrations", c.makefile, c.check, invalidIndexCheck)
		}
		// An update stopped by the check has its backup taken and its schema
		// migrated with the old version still running, so it must say to run
		// make update again, which finishes it; "run the check again" alone
		// leaves the release unbuilt (CR-636 F2). And it must STOP there: a
		// handler that only says so lets the update go on to build, verify and
		// record the version over the INVALID index (CR-635 R6).
		if c.makefile == "Makefile-distribute" {
			said := false
			for _, l := range strings.Split(recipeOf(t, mk, "update_apply"), "\n") {
				if strings.Contains(l, "--no-print-directory migrate_up") {
					l = strings.TrimSpace(l)
					prefix := l[:len(l)-len(strings.TrimLeft(l, "@+-"))]
					said = strings.Contains(l, "make update again") && strings.HasSuffix(l, "; exit 1; }") && !strings.Contains(prefix, "-")
				}
			}
			if !said {
				t.Errorf("%s: update_apply's migrate_up line does not stop (`|| { echo ...; exit 1; }`, no `-` prefix that ignores its exit) saying to run make update again", c.makefile)
			}
		}
	}
	// The check reads the database through PSQL alone: a script that loaded
	// the install's settings would hold every secret in them (CR-636 B3).
	script, err := os.ReadFile(filepath.Join(root, invalidIndexCheck))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(script), ".env") {
		t.Errorf("%s mentions .env; it reads the database through PSQL and loads no settings", invalidIndexCheck)
	}
}
