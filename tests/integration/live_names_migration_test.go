//go:build integration
// +build integration

package integration_test

// Migration 619 goes up, down and up again on Postgres 12: up keeps a
// project's name unique in its team, and a team's name, among live rows only,
// so a deleted one frees its name; down puts the whole-name keys back, and
// refuses, naming them, while an archived project or team shares its name
// with another row (renaming one is its owner's call, not a migration's).
//
// Run: go test -tags=integration ./tests/integration/ -run TestLiveNamesMigrationUpDownUp -v

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/akashc777/OneCamp/tests/integration"
)

func TestLiveNamesMigrationUpDownUp(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(here), "..", "..", "migrations")
	read := func(direction string) string {
		b, err := os.ReadFile(filepath.Join(dir, "619_live_names."+direction+".sql"))
		if err != nil {
			t.Fatalf("migration 619 %s: %v", direction, err)
		}
		return string(b)
	}
	up, down := read("up"), read("down")

	env := integration.SetupEnv(t)
	team := func(name string, deleted bool) error {
		_, err := env.PG.Exec(`INSERT INTO teams (team_name, deleted_at) VALUES ($1, CASE WHEN $2 THEN NOW() END)`, name, deleted)
		return err
	}
	var teamID string
	if err := env.PG.QueryRow(`INSERT INTO teams (team_name) VALUES ('mig619 home') RETURNING id`).Scan(&teamID); err != nil {
		t.Fatal(err)
	}
	project := func(name string, deleted bool) error {
		_, err := env.PG.Exec(`INSERT INTO projects (project_name, team_id, deleted_at) VALUES ($1, $2, CASE WHEN $3 THEN NOW() END)`, name, teamID, deleted)
		return err
	}
	// A project with no team never clashed, before or after.
	if _, err := env.PG.Exec(`INSERT INTO projects (project_name) VALUES ('mig619 loose'), ('mig619 loose')`); err != nil {
		t.Fatalf("up: two projects with no team: %v", err)
	}
	for round := 0; round < 2; round++ {
		ops, website := fmt.Sprintf("mig619 Ops %d", round), fmt.Sprintf("mig619 Website %d", round)
		// Up: a deleted name is free; a live one is still taken.
		if err := team(ops, true); err != nil {
			t.Fatalf("up %d: an archived Ops: %v", round, err)
		}
		if err := team(ops, false); err != nil {
			t.Errorf("up %d: a live Ops beside the archived one: %v", round, err)
		}
		if err := team(ops, false); err == nil {
			t.Errorf("up %d: a second live Ops was let in", round)
		}
		if err := project(website, true); err != nil {
			t.Fatalf("up %d: an archived Website: %v", round, err)
		}
		if err := project(website, false); err != nil {
			t.Errorf("up %d: a live Website beside the archived one: %v", round, err)
		}
		if err := project(website, false); err == nil {
			t.Errorf("up %d: a second live Website in the team was let in", round)
		}

		// Down refuses while the twins are there, and names them.
		_, err := env.PG.Exec(down)
		if err == nil || !strings.Contains(err.Error(), "team '"+ops+"'") || !strings.Contains(err.Error(), "project '"+website+"' in team "+teamID) || strings.Contains(err.Error(), "mig619 loose") {
			t.Fatalf("down %d with twins: %v; want a refusal naming team %q and project %q, not the teamless one", round, err, ops, website)
		}
		// With the archived twins renamed, it goes down.
		if _, err := env.PG.Exec(`UPDATE teams SET team_name = team_name || ' old' WHERE team_name = $1 AND deleted_at IS NOT NULL`, ops); err != nil {
			t.Fatal(err)
		}
		if _, err := env.PG.Exec(`UPDATE projects SET project_name = project_name || ' old' WHERE project_name = $1 AND deleted_at IS NOT NULL`, website); err != nil {
			t.Fatal(err)
		}
		if _, err := env.PG.Exec(down); err != nil {
			t.Fatalf("down %d: %v", round, err)
		}
		// Down: a deleted row keeps its name taken again.
		if err := team(ops+" old", false); err == nil {
			t.Errorf("down %d: a live team took an archived team's name", round)
		}
		if err := project(website+" old", false); err == nil {
			t.Errorf("down %d: a live project took an archived project's name", round)
		}
		if _, err := env.PG.Exec(up); err != nil {
			t.Fatalf("up %d: %v", round, err)
		}
	}
}
