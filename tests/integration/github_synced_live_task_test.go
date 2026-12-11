//go:build integration
// +build integration

package integration_test

// A GitHub event the sync itself caused is skipped by comparing its time with
// the task's last sync (business/GitHub handleIssueEvent, handlePullRequest
// Event). That time was read from any task with the issue's or pull request's
// address, deleted ones too, and from whichever row the scan met first: a
// deleted task synced later than the live one made a person's real change on
// GitHub look like the sync's own echo, and the live task never heard of it.
// The read takes live tasks alone, the latest sync among them.

import (
	"context"
	"testing"
	"time"

	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestGitHubLastSyncedReadsLiveTasksOnly(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	who, project := uuid.New(), uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, 'synced@example.test', 'synced', 'Synced', NOW(), NOW())`, who); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PG.Exec(`INSERT INTO projects (id, project_name, created_by) VALUES ($1, 'Synced', $2)`, project, who); err != nil {
		t.Fatal(err)
	}
	issue, pr := "https://github.com/acme/app/issues/9", "https://github.com/acme/app/pull/10"
	live := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	later := live.Add(30 * time.Minute)
	// In the order a scan meets them: the deleted task synced later, a live
	// task never synced, then the live task's own sync.
	for _, row := range []struct {
		synced  any
		deleted any
	}{{later, later}, {nil, nil}, {live, nil}} {
		if _, err := env.PG.Exec(`INSERT INTO tasks (id, project_id, created_by, github_issue_url, github_pr_url, github_last_synced_at, deleted_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, uuid.New(), project, who, issue, pr, row.synced, row.deleted); err != nil {
			t.Fatal(err)
		}
	}
	for name, read := range map[string]func() (*time.Time, error){
		"GetTaskLastSyncedAtByIssueURL": func() (*time.Time, error) { return taskDomain.GetTaskLastSyncedAtByIssueURL(ctx, issue) },
		"GetTaskLastSyncedAtByPRURL":    func() (*time.Time, error) { return taskDomain.GetTaskLastSyncedAtByPRURL(ctx, pr) },
	} {
		got, err := read()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got == nil || !got.Equal(live) {
			t.Errorf("%s answers %v, want the live task's last sync %v (not the deleted task's %v, nor a live task's none)", name, got, live, later)
		}
	}
}
