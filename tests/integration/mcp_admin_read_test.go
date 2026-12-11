//go:build integration
// +build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	mcpBusiness "github.com/akashc777/OneCamp/business/AIMCP"
	mcpController "github.com/akashc777/OneCamp/controllers/AIMCP"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
)

// V-1399, end to end against Postgres: when the read of whether an MCP
// server's creator is an admin fails, an edit is answered 500 in plain words
// and nothing is saved, and a test is answered 500 and sends nothing. Once
// the read answers again, the same edit and test go ahead.
//
// Run: integ_rel.sh with T='^TestAFailedAdminReadOnAnMCPServerSavesAndSendsNothing$'
func TestAFailedAdminReadOnAnMCPServerSavesAndSendsNothing(t *testing.T) {
	t.Setenv("AI_CONFIG_KEK", "integration-ai-kek-0123456789abcdef")
	env := SetupEnv(t)
	if err := postgresInit.ConnectPostgres(context.Background(), env.DSN); err != nil {
		t.Fatal(err)
	}
	admin := seedPerson(t, env, true)
	// The witness listens on loopback: this server's own network, which only
	// a server an admin added may reach, so its reach hangs on the read.
	home := newSecretWitness(t)

	code, out := call(t, mcpController.CreateServer, admin, "", map[string]any{
		"name": "Inside", "url": home.URL + "/mcp", "auth_type": "none", "enabled": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["data"].(map[string]any)["id"].(string)
	// The create's own introspection runs in the background: let it finish.
	waitFor(t, "the first introspection to settle", func() bool {
		n := home.callCount()
		time.Sleep(300 * time.Millisecond)
		return n > 0 && home.callCount() == n
	})
	heard := home.callCount()

	restore := mcpBusiness.FailAdminReadsForTest(errors.New("pq: connection refused"))
	edit := map[string]any{"name": "Renamed", "url": home.URL + "/mcp", "auth_type": "none", "enabled": true}
	code, out = call(t, mcpController.UpdateServer, admin, id, edit)
	msg, _ := out["msg"].(string)
	if code != http.StatusInternalServerError || !strings.Contains(msg, "Please try again.") ||
		strings.Contains(msg, "Only an admin") || strings.Contains(msg, "connection refused") {
		t.Errorf("an edit on an admin read that failed: %d %v, want 500 in plain words", code, out)
	}
	code, out = call(t, mcpController.GetServer, admin, id, nil)
	if name, _ := out["data"].(map[string]any)["name"].(string); code != http.StatusOK || name != "Inside" {
		t.Errorf("after a refused edit the server reads %d %v, want it unchanged", code, out)
	}
	code, out = call(t, mcpController.TestConnection, admin, id, nil)
	msg, _ = out["msg"].(string)
	if code != http.StatusInternalServerError || !strings.Contains(msg, "Please try again.") ||
		strings.Contains(msg, "Only an admin") || strings.Contains(msg, "connection refused") {
		t.Errorf("a test on an admin read that failed: %d %v, want 500 in plain words", code, out)
	}
	if n := home.callCount(); n != heard {
		t.Errorf("the server heard %d requests on an admin read that failed", n-heard)
	}
	// A read that failed says nothing about the server: it keeps the tools
	// its first introspection found, and no last error.
	code, out = call(t, mcpController.GetServer, admin, id, nil)
	view, _ := out["data"].(map[string]any)
	if tools, _ := view["tools"].([]any); code != http.StatusOK || len(tools) == 0 || view["last_error"] != nil {
		t.Errorf("after a test on an admin read that failed the server reads %d %v, want its tools and no error", code, out)
	}
	restore()

	code, out = call(t, mcpController.UpdateServer, admin, id, edit)
	if code != http.StatusOK {
		t.Errorf("the edit once the read answers: %d %v", code, out)
	}
	code, out = call(t, mcpController.TestConnection, admin, id, nil)
	if code != http.StatusOK || out["ok"] != true {
		t.Errorf("the test once the read answers: %d %v", code, out)
	}
	if home.callCount() == heard {
		t.Error("the test once the read answers sent nothing")
	}
}

// A server's tools are read again when it is saved or switched back on; where
// that read's reach hangs on an admin read that failed, the tools it listed
// before are not kept as this server's (they may be another address's, after
// an edit): it lists none, says why in plain words, and is sent nothing. A
// test once the read answers lists them again (V-1440).
func TestAServerSwitchedOnOnAFailedAdminReadListsNothing(t *testing.T) {
	t.Setenv("AI_CONFIG_KEK", "integration-ai-kek-0123456789abcdef")
	env := SetupEnv(t)
	if err := postgresInit.ConnectPostgres(context.Background(), env.DSN); err != nil {
		t.Fatal(err)
	}
	admin := seedPerson(t, env, true)
	home := newSecretWitness(t)
	code, out := call(t, mcpController.CreateServer, admin, "", map[string]any{
		"name": "Inside", "url": home.URL + "/mcp", "auth_type": "none", "enabled": true,
	})
	if code != http.StatusCreated {
		t.Fatalf("create: %d %v", code, out)
	}
	id := out["data"].(map[string]any)["id"].(string)
	server := func() map[string]any {
		code, out := call(t, mcpController.GetServer, admin, id, nil)
		view, _ := out["data"].(map[string]any)
		if code != http.StatusOK || view == nil {
			t.Fatalf("read the server: %d %v", code, out)
		}
		return view
	}
	waitFor(t, "the first introspection to list the tools", func() bool {
		tools, _ := server()["tools"].([]any)
		return len(tools) > 0
	})

	if code, out := call(t, mcpController.SetEnabled, admin, id, map[string]any{"enabled": false}); code != http.StatusOK {
		t.Fatalf("switch off: %d %v", code, out)
	}
	restore := mcpBusiness.FailAdminReadsForTest(errors.New("pq: connection refused"))
	t.Cleanup(restore)
	heard := home.callCount()
	if code, out := call(t, mcpController.SetEnabled, admin, id, map[string]any{"enabled": true}); code != http.StatusOK {
		t.Fatalf("switch on: %d %v", code, out)
	}
	waitFor(t, "the introspection on a failed admin read to say why there are no tools", func() bool {
		msg, _ := server()["last_error"].(string)
		return msg != ""
	})
	view := server()
	msg, _ := view["last_error"].(string)
	if tools, _ := view["tools"].([]any); len(tools) != 0 || !strings.Contains(msg, "Please try again.") ||
		strings.Contains(msg, "Only an admin") || strings.Contains(msg, "connection refused") {
		t.Errorf("switched on during an admin read that failed, the server reads tools %v, last error %q; want none and plain words", view["tools"], msg)
	}
	if n := home.callCount(); n != heard {
		t.Errorf("the server heard %d requests on an admin read that failed", n-heard)
	}
	restore()

	code, out = call(t, mcpController.TestConnection, admin, id, nil)
	if tools, _ := server()["tools"].([]any); code != http.StatusOK || len(tools) == 0 {
		t.Errorf("the test once the read answers: %d %v, want its tools back", code, out)
	}
}
