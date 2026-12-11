//go:build integration
// +build integration

package integration_test

// Can a person's client subscribe to a table's live topics only when that
// person may open the table (notion-db-16, Live Rows)? The broker asks
// business/MqttAccess before every subscription; its unit tests decide
// against fakes, and this runs the real lookup (business/DataTable
// ViewableBy) against Postgres 12 with every migration: a private table's
// rows and who is on it reach its owner and no other member, a table the
// workspace reads reaches every member, and a table in the trash reaches
// no one. A table's live messages name ids alone; a reader reads the rows
// again with its own access, so the topic is the one door to check.
//
// Run: integ_rel.sh <worktree> <log> '^TestATablesLiveTopicsReachOnlyItsReaders$' with PKGS='./tests/integration/'

import (
	"context"
	"testing"

	"github.com/google/uuid"

	dataTable "github.com/akashc777/OneCamp/business/DataTable"
	mqttAccess "github.com/akashc777/OneCamp/business/MqttAccess"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestATablesLiveTopicsReachOnlyItsReaders(t *testing.T) {
	t.Setenv("JWT_SECRET", "mqtt-table-access-integration-secret")
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the project pool at the test database: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	integration.SetupDgraph(t)

	owner, member := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{owner, member} {
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
			INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, id.String()+"@example.test", "p-"+id.String()[:8], "p"); err != nil {
			t.Fatalf("seed a person: %v", err)
		}
	}
	by := dataTable.Actor{UserID: owner}
	private, err := dataTable.CreateTable(ctx, dataTable.TableInput{Name: "Salaries", Visibility: "private"}, by)
	if err != nil {
		t.Fatalf("a private table: %v", err)
	}
	open, err := dataTable.CreateTable(ctx, dataTable.TableInput{Name: "Roadmap", Visibility: "workspace"}, by)
	if err != nil {
		t.Fatalf("a workspace table: %v", err)
	}
	trashed, err := dataTable.CreateTable(ctx, dataTable.TableInput{Name: "Old plan", Visibility: "workspace"}, by)
	if err != nil {
		t.Fatalf("a table to trash: %v", err)
	}
	if err := dataTable.DeleteTable(ctx, trashed.Id, by); err != nil {
		t.Fatalf("trash a table: %v", err)
	}

	ask := func(who uuid.UUID, topic string) bool {
		return mqttAccess.Allowed(ctx, mqttAccess.Request{Username: "user_" + who.String(), Topic: topic, Action: "subscribe"})
	}
	rows := func(id uuid.UUID) string { return helpers.GetMqttTopicForTable(id.String()) }
	here := func(id uuid.UUID) string { return helpers.GetMqttTopicForTablePresence(id.String()) }
	for _, c := range []struct {
		name  string
		who   uuid.UUID
		topic string
		want  bool
	}{
		{"a private table's rows, its owner", owner, rows(private.Id), true},
		{"who is on a private table, its owner", owner, here(private.Id), true},
		{"a private table's rows, another member", member, rows(private.Id), false},
		{"who is on a private table, another member", member, here(private.Id), false},
		{"a workspace table's rows, a member", member, rows(open.Id), true},
		{"who is on a workspace table, a member", member, here(open.Id), true},
		{"a table in the trash, a member", member, rows(trashed.Id), false},
		{"a table that doesn't exist", owner, rows(uuid.New()), false},
		{"a workspace table's rows, someone with no account", uuid.New(), rows(open.Id), false},
	} {
		if got := ask(c.who, c.topic); got != c.want {
			t.Errorf("%s: allowed=%v, want %v", c.name, got, c.want)
		}
	}
}
