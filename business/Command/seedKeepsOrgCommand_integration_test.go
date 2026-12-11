//go:build integration

package business

// slack-11 H5 FIX (CR-VERDICT-H5 3), against Postgres: the built-ins H5 added
// (/join /leave /invite /topic /rename /archive /mute) are names a workspace
// may already have given its own app's command. Seeding the catalog at boot
// never takes such a command over: the app's row keeps its app, its handler
// and how it runs, so the command keeps doing what the workspace set it up to
// do; and seeding twice changes nothing more. The other built-ins are seeded.
// Run: go test -tags=integration ./business/Command/ -run TestSeedingNeverTakesOverAWorkspacesOwnCommand -v

import (
	"context"
	"testing"

	"github.com/akashc777/OneCamp/initializers/postgresInit"
	slashModel "github.com/akashc777/OneCamp/models/postgres/SlashCommand"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestSeedingNeverTakesOverAWorkspacesOwnCommand(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	app := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO apps (id, slug, name) VALUES ($1, 'standups', 'Standups')`, app); err != nil {
		t.Fatal(err)
	}
	const handler = "https://standups.example.test/slash/join"
	if _, err := env.PG.Exec(`INSERT INTO slash_commands (command, app_id, description, exec_mode, handler_url,
			scope_type, response_type, is_builtin, is_enabled)
		VALUES ('join', $1, 'Join today''s standup', $2, $3, 'org', 'ephemeral', false, true)`,
		app, slashModel.ExecExternal, handler); err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		SeedBuiltinCommands(ctx)
		var rows int
		var appID, url, mode, description string
		if err := env.PG.QueryRow(`SELECT count(*) OVER (), COALESCE(app_id::text, ''), COALESCE(handler_url, ''), exec_mode, description
			FROM slash_commands WHERE command = 'join' AND deleted_at IS NULL`).Scan(&rows, &appID, &url, &mode, &description); err != nil {
			t.Fatalf("seed %d: reading /join: %v", run, err)
		}
		if rows != 1 || appID != app.String() || url != handler || mode != slashModel.ExecExternal || description != "Join today's standup" {
			t.Errorf("seed %d: the workspace's /join is now %d row(s): app %q, handler %q, %s, %q; want its own app's, as it was",
				run, rows, appID, url, mode, description)
		}
		var leave bool
		if err := env.PG.QueryRow(`SELECT is_builtin AND app_id IS NULL FROM slash_commands
			WHERE command = 'leave' AND deleted_at IS NULL`).Scan(&leave); err != nil || !leave {
			t.Errorf("seed %d: /leave, which no app has, isn't the built-in (%v, %v)", run, leave, err)
		}
	}
}
