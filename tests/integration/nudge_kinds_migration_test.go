//go:build integration
// +build integration

package integration_test

// Migration 609 (V-1283) lets workspace_nudges store an agent's regression
// nudge (kind agent_regression). Its down must leave a database the binary
// before it runs on: migration 75's kind check, validated, and every row 609
// let in still writable by that binary. A row the old check refuses can't be
// dismissed by its owner (Postgres checks every row an UPDATE writes), and the
// old binary's hourly memory pass, one UPDATE across every owner's nudges,
// fails whole on it. So the down keeps such a nudge and shows it as generic.
//
// Run: go test -tags=integration ./tests/integration/ -run TestNudgeKindsMigrationUpDownUp -v

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	"github.com/google/uuid"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	nudgeModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceNudge"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestNudgeKindsMigrationUpDownUp(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}

	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(file), "..", "..", "migrations")
	matches, err := filepath.Glob(filepath.Join(dir, "*_workspace_nudges_agent_regression_kind.up.sql"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("the migration: %v %v", matches, err)
	}
	n, err := strconv.Atoi(strings.SplitN(filepath.Base(matches[0]), "_", 2)[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(strings.TrimSuffix(matches[0], ".up.sql") + ".down.sql"); err != nil {
		t.Fatal(err)
	}

	owner := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, $2, 'owner', 'owner', NOW(), NOW())`, owner, owner.String()+"@example.test"); err != nil {
		t.Fatal(err)
	}
	// store writes an open nudge the way its writers do (the model's Upsert).
	store := func(kind, sourceType, source string) uuid.UUID {
		t.Helper()
		id, created, err := nudgeModels.Upsert(ctx, nudgeModels.UpsertInput{
			UserID: owner, Kind: kind, Title: "A " + kind + " nudge", Body: "Something to look at.",
			SourceType: sourceType, SourceID: source, Priority: 1, DedupKey: kind + ":" + source,
		})
		if err != nil || !created {
			t.Fatalf("store a %s nudge: created %v, %v", kind, created, err)
		}
		return id
	}
	regression := store(nudgeModels.KindAgentRegression, "agent", uuid.NewString())
	memory := store(nudgeModels.KindOverdueCommitment, "memory", uuid.NewString())
	// A regression nudge its owner already dismissed: the old check refuses it
	// as much as an open one, so the down converts it too (V-1278 review note
	// 466 N1: a down converting only open rows fails its own validated ADD).
	closed := store(nudgeModels.KindAgentRegression, "agent", uuid.NewString())
	if err := nudgeModels.SetStatus(ctx, closed, owner, nudgeModels.StatusDismissed); err != nil {
		t.Fatalf("dismiss a regression nudge before the down: %v", err)
	}

	rows := func() (count int) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT COUNT(*) FROM workspace_nudges WHERE user_id = $1`, owner).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	check := func() (validated bool, def string) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT convalidated, pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conname = 'workspace_nudges_kind_check' AND conrelid = 'workspace_nudges'::regclass`).Scan(&validated, &def); err != nil {
			t.Fatal(err)
		}
		return validated, def
	}
	kindOf := func(id uuid.UUID) (kind, status string) {
		t.Helper()
		if err := env.PG.QueryRow(`SELECT kind, status FROM workspace_nudges WHERE id = $1`, id).Scan(&kind, &status); err != nil {
			t.Fatal(err)
		}
		return kind, status
	}
	before := rows()

	m, err := migrate.New("file://"+dir, env.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for v, _, _ := m.Version(); v >= uint(n); v, _, _ = m.Version() {
		if err := m.Steps(-1); err != nil {
			t.Fatal(err)
		}
	}

	// The binary before 609 dismisses the nudge with the statement it shipped
	// (the model's SetStatus is unchanged across the two binaries).
	if err := nudgeModels.SetStatus(ctx, regression, owner, nudgeModels.StatusDismissed); err != nil {
		t.Errorf("down: the owner can't dismiss the regression nudge stored before it: %v", err)
	}
	if kind, status := kindOf(regression); kind != nudgeModels.KindGeneric || status != nudgeModels.StatusDismissed {
		t.Errorf("down: the regression nudge is %s and %s, want generic and dismissed", kind, status)
	}
	if kind, status := kindOf(closed); kind != nudgeModels.KindGeneric || status != nudgeModels.StatusDismissed {
		t.Errorf("down: the dismissed regression nudge is %s and %s, want generic and still dismissed", kind, status)
	}
	if kind, status := kindOf(memory); kind != nudgeModels.KindOverdueCommitment || status != nudgeModels.StatusOpen {
		t.Errorf("down: the memory nudge is %s and %s, want it untouched", kind, status)
	}
	if validated, def := check(); !validated || strings.Contains(def, nudgeModels.KindAgentRegression) {
		t.Errorf("down: the kind check is not migration 75's, validated: validated %v, %s", validated, def)
	}
	if after := rows(); after != before {
		t.Errorf("down: %d nudges, want the %d stored before it (nothing deleted)", after, before)
	}

	if err := m.Up(); err != nil {
		t.Fatal(err)
	}
	if validated, def := check(); !validated || !strings.Contains(def, nudgeModels.KindAgentRegression) {
		t.Errorf("up again: the kind check doesn't admit agent_regression, validated: validated %v, %s", validated, def)
	}
	store(nudgeModels.KindAgentRegression, "agent", uuid.NewString())
	if after := rows(); after != before+1 {
		t.Errorf("up again: %d nudges, want %d", after, before+1)
	}
}
