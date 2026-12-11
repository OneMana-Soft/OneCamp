//go:build integration

package integration

// Helpers the AI edition keeps in mcp_secret_binding_test.go, a test of its MCP
// servers that this edition leaves out; admin_deactivate_route_test.go and
// invalid_index_test.go call them here too.

import (
	"testing"
	"time"

	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func seedPerson(t *testing.T, env *Env, admin bool) userModels.UserInfo {
	t.Helper()
	id := uuid.New()
	email := "p-" + id.String()[:8] + "@example.com"
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id) VALUES ($1, $2)`, id, email); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if admin {
		if _, err := env.PG.Exec(`INSERT INTO admin_users (email_id) VALUES ($1)`, email); err != nil {
			t.Fatalf("seed admin: %v", err)
		}
	}
	return userModels.UserInfo{UserPostgresInfo: userModels.User{Id: id, EmailID: email, IsAdmin: admin}}
}
