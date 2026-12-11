//go:build integration
// +build integration

package integration_test

// A doc's activity as its owner reads it (GET /doc/getInsights, its "events"):
// the doc's own rows in the "docs" record, newest first, each with what was
// done, its summary, who did it by name, their kind and when; none of another
// doc's, none retention redacted. The rows come from the record's shared item
// read (models/postgres/AdminAudit itemEvents, ListDocEvents) with its
// predicate in domain/Doc, and this answers as it did before that move.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	docController "github.com/akashc777/OneCamp/controllers/Doc"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	customMiddleware "github.com/akashc777/OneCamp/middleware"
	auditModels "github.com/akashc777/OneCamp/models/postgres/AdminAudit"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestADocsActivityIsItsOwnRowsNewestFirst(t *testing.T) {
	t.Setenv("JWT_SECRET", "doc-activity-secret")
	t.Setenv("ALLOWED_USERS", "")
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("wire the project pool at the test database: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	owner := uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, $2, $3, $4, NOW(), NOW())`, owner, owner.String()+"@activity.test", "maya-"+owner.String()[:8], "Maya Rao"); err != nil {
		t.Fatalf("seed the owner: %v", err)
	}
	doc, other := uuid.NewString(), uuid.NewString()
	dg.Mutate(t, []map[string]any{
		{"uid": "_:owner", "dgraph.type": "User", "user_uuid": owner.String(), "user_name": "Maya Rao"},
		{"uid": "_:doc", "dgraph.type": "Doc", "doc_uuid": doc, "doc_title": "Launch notes", "doc_body": "<p>Launch notes</p>",
			"doc_private": true, "doc_deleted_at": "0001-01-01T00:00:00Z", "doc_created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"doc_created_by": map[string]any{"uid": "_:owner"}, "doc_editing_users": []map[string]any{{"uid": "_:owner"}}},
	})

	row := func(action, resource string) {
		t.Helper()
		meta := fmt.Sprintf(`{"resource_kind":"doc","resource_uuid":%q}`, resource)
		if err := auditModels.Insert(ctx, &auditModels.AuditEntry{Action: action, Category: auditModels.CategoryDocs, Summary: action + " by Maya",
			Metadata: &meta, ActorKind: "human", ActorID: &owner}); err != nil {
			t.Fatalf("record %s: %v", action, err)
		}
	}
	row("doc.shared", doc)
	row("doc.locked", other)
	row("doc.published", doc)
	row("doc.exported", doc)
	if res, err := env.PG.Exec(`UPDATE admin_audit_log SET redacted_at = NOW() WHERE action = 'doc.exported' AND metadata->>'resource_uuid' = $1`, doc); err != nil {
		t.Fatalf("redact the newest row: %v", err)
	} else if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("redacted %d rows, want 1", n)
	}

	r := chi.NewRouter()
	r.Use(customMiddleware.VerifyAuth)
	r.Get("/doc/getInsights", docController.GetDocInsights)
	token, err := helpers.SignSessionToken(owner.String(), helpers.TokenTypeAccess, time.Now().Add(5*time.Minute).Unix())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/doc/getInsights?doc_uuid="+doc, nil)
	req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
	req.AddCookie(&http.Cookie{Name: "DeviceId", Value: "device-1"})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the owner reads the doc's activity: %d %s", rec.Code, rec.Body)
	}
	var got struct {
		Data struct {
			Events []map[string]any `json:"events"`
		} `json:"data"`
	}
	if err := json.NewDecoder(bytes.NewReader(rec.Body.Bytes())).Decode(&got); err != nil {
		t.Fatalf("the answer: %v %s", err, rec.Body)
	}
	events := got.Data.Events
	if len(events) != 2 {
		t.Fatalf("the doc's activity: %d rows %v, want its two live rows (none of another doc's, none redacted)", len(events), events)
	}
	for i, want := range []string{"doc.published", "doc.shared"} {
		e := events[i]
		if e["action"] != want || e["summary"] != want+" by Maya" || e["actor"] != "Maya Rao" || e["actor_kind"] != "human" {
			t.Errorf("row %d: %v, want %s by Maya Rao, a person", i, e, want)
		}
		if at, _ := e["at"].(string); at == "" || at < "1970" {
			t.Errorf("row %d has no time: %v", i, e["at"])
		}
		if len(e) != 5 {
			t.Errorf("row %d answers %d fields %v, want action, summary, actor, actor_kind and at", i, len(e), e)
		}
	}
}
