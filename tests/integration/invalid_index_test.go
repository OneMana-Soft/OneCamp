//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// V-1359. An index migration is `-- no-transaction` + CREATE INDEX CONCURRENTLY
// IF NOT EXISTS. A build that stops half way leaves the index INVALID, the
// rerun's IF NOT EXISTS skips it, sqlx records the migration as applied, and no
// query uses the index. migrate_up and migrate_server_up end in
// other-services/postgres/invalid_indexes.sh, which must stop there, naming the
// index, the migration that builds it and the repair, and pass once the repair
// has run. This stops 463's build half way, as a lock wait does, and runs the
// script as the Makefiles do, against this test's own database.
func TestAnIndexBuildThatStoppedHalfWayStopsTheMigrate(t *testing.T) {
	env := SetupEnv(t)
	ctx := context.Background()
	migrations := filepath.Join("..", "..", "migrations")
	script := filepath.Join("..", "..", "other-services", "postgres", "invalid_indexes.sh")
	const index = "idx_fk_event_instance_answers_user_id"
	stmt, err := os.ReadFile(filepath.Join(migrations, "463_"+index+".up.sql"))
	if err != nil {
		t.Fatal(err)
	}

	// psql inside the harness's Postgres container, as the Makefiles' compose exec.
	dsn, err := url.Parse(env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	psqlTo := func(db string) string {
		return fmt.Sprintf("docker exec -i %s psql -U %s -d %s",
			env.server.container.GetContainerID(), dsn.User.Username(), db)
	}
	psql := psqlTo(strings.TrimPrefix(dsn.Path, "/"))
	check := func(psql string) (string, int) {
		t.Helper()
		cmd := exec.Command("sh", script, migrations)
		cmd.Env = append(os.Environ(), "PSQL="+psql, "REPAIR_IN=make psql", "RECHECK=make check_indexes")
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
	invalid := func() bool {
		t.Helper()
		var valid bool
		if err := env.PG.QueryRowContext(ctx,
			`SELECT indisvalid FROM pg_index WHERE indexrelid = $1::regclass`, index).Scan(&valid); err != nil {
			t.Fatal(err)
		}
		return !valid
	}

	if out, code := check(psql); code != 0 || !strings.Contains(out, "ok    no INVALID index") {
		t.Fatalf("a database every migration reached: exit %d, want 0 and ok\n%s", code, out)
	}

	// A writer holds the table, so the build waits for it after making the index.
	if _, err := env.PG.ExecContext(ctx, "DROP INDEX "+index); err != nil {
		t.Fatal(err)
	}
	holder, err := env.PG.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	if _, err := holder.ExecContext(ctx, "LOCK TABLE event_instance_answers IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	builder, err := env.PG.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer builder.Close()
	// Defers run last first, and Close waits for the build, which waits for
	// the writer: release the writer first, or a failure below hangs to the
	// runner's timeout (CR-635). A second Rollback is a harmless ErrTxDone.
	defer holder.Rollback()
	var pid int
	if err := builder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	built := make(chan error, 1)
	go func() { _, err := builder.ExecContext(ctx, string(stmt)); built <- err }()
	waitFor(t, "463's build to wait for the writer", func() bool {
		var n int
		_ = env.PG.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_progress_create_index p
			JOIN pg_class c ON c.oid = p.index_relid WHERE p.pid = $1 AND c.relname = $2`, pid, index).Scan(&n)
		return n == 1
	})

	out, code := check(psql)
	if code == 0 || !strings.Contains(out, fmt.Sprintf("public.%s on event_instance_answers is being built now (pid %d)", index, pid)) ||
		strings.Contains(out, "REINDEX") {
		t.Fatalf("while the build runs: exit %d, want non-zero naming it as being built by %d, with no repair\n%s", code, pid, out)
	}

	// The build is cancelled half way: the index stays, INVALID.
	if _, err := env.PG.ExecContext(ctx, "SELECT pg_cancel_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	if err := <-built; err == nil {
		t.Fatal("the cancelled build reported success")
	}
	if !invalid() {
		t.Fatal("the cancelled build left a valid index; the case proves nothing")
	}

	// The bug: the rerun succeeds and the index is still INVALID.
	if _, err := env.PG.ExecContext(ctx, string(stmt)); err != nil {
		t.Fatalf("the rerun of 463 failed (%v); IF NOT EXISTS used to skip the INVALID index", err)
	}
	if !invalid() {
		t.Fatal("the rerun of 463 repaired the index; the case proves nothing")
	}

	out, code = check(psql)
	for _, want := range []string{
		"index public." + index + " on event_instance_answers is INVALID",
		"built by: " + filepath.Join(migrations, "463_"+index+".up.sql"),
		"REINDEX INDEX CONCURRENTLY public." + index + ";",
		"then run the check again: make check_indexes",
	} {
		if code != 1 || !strings.Contains(out, want) {
			t.Fatalf("after the rerun: exit %d, want 1 and %q\n%s", code, want, out)
		}
	}

	// Fail closed: a psql that cannot read the database is never "clean".
	if out, code := check(psqlTo("no_such_database")); code == 0 || !strings.Contains(out, "none was checked") {
		t.Fatalf("a psql that cannot connect: exit %d, want non-zero and none checked\n%s", code, out)
	}

	// The printed repair, run exactly as printed once the writer is gone:
	// `make psql SQL='...'` in an install holding the customer Makefile. Its
	// compose exec into postgres reaches the harness's container through a
	// stand-in `docker compose` (the install's compose project is not there);
	// every other docker call is the real one. Then the re-check.
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	var repair string
	for _, line := range strings.Split(out, "\n") {
		if _, after, ok := strings.Cut(line, "repair:"); ok {
			repair = strings.TrimSpace(after)
		}
	}
	install := t.TempDir()
	mk, err := os.ReadFile(filepath.Join("..", "..", "Makefile-distribute"))
	if err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf("DB_USER=%s\nDB_NAME=%s\n", dsn.User.Username(), strings.TrimPrefix(dsn.Path, "/"))
	if err := os.WriteFile(filepath.Join(install, "Makefile"), mk, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, ".env"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	shim := "#!/bin/sh\n[ \"$1\" = compose ] || exec " + docker + " \"$@\"\n" +
		"while [ $# -gt 0 ] && [ \"$1\" != exec ]; do shift; done\n" +
		"shift; [ \"$1\" = -T ] && shift; shift\n" +
		"exec " + docker + " exec -i " + env.server.container.GetContainerID() + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	run := exec.Command("sh", "-c", repair)
	run.Dir = install
	run.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("the printed repair %q failed: %v\n%s", repair, err, out)
	}
	if invalid() {
		t.Fatal("the printed repair left the index INVALID")
	}
	if out, code := check(psql); code != 0 {
		t.Fatalf("the re-check after the repair: exit %d, want 0\n%s", code, out)
	}
}
