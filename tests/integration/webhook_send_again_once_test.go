//go:build integration
// +build integration

package integration_test

// A webhook's failed delivery is sent again once, and every reader of its log
// and its deliveries is answered with the credentials in them hidden
// (business/Hooks Replay and MaskSecrets; Admin › Webhooks), through the
// admin routes, against real Postgres 12 with every migration:
//   - a far end that echoes the webhook's signing secret (plain and base64)
//     and a token in a URL, and an address that couldn't be reached with the
//     secret in its query (its error is written without the address): the
//     log (one webhook's and every webhook's) and the deliveries list answer
//     none of it, and the log answers none of it after the webhook is removed;
//   - Send again of a failed delivery goes, a second Send again is refused
//     with 409 and sends nothing, and one that arrived is never sent again.
//
// Test strings only. Run: go test -tags=integration ./tests/integration/ -run TestAFailedWebhookDeliveryIsSentAgainOnce -v

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	hooksBusiness "github.com/akashc777/OneCamp/business/Hooks"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	webhookController "github.com/akashc777/OneCamp/controllers/Webhook"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestAFailedWebhookDeliveryIsSentAgainOnceAndNoReaderSeesItsSecrets(t *testing.T) {
	t.Setenv("JWT_SECRET", "webhook-send-again-integration-secret")
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	integration.SetupDgraph(t)
	defer hooksBusiness.SendToThisNetworkForTest()()
	db := postgresInit.DBConn.SqlDB

	adminID, _, err := userBusiness.CreateUserWithMethod(ctx, "again-admin@example.test", "Again Admin", nil, userModels.AuthMethodEmail, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := userBusiness.CreateAdminUser(ctx, "again-admin@example.test"); err != nil {
		t.Fatal(err)
	}
	pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, adminID)
	if err != nil || pg == nil {
		t.Fatalf("the admin: %v", err)
	}
	gr, err := userDomain.GetDgraphUserInfoByUUID(ctx, adminID.String())
	if err != nil || gr == nil {
		t.Fatalf("the admin's graph info: %v", err)
	}
	asAdmin := context.WithValue(ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: *pg, UserDgraphInfo: *gr})

	public := "https://93.184.216.34/hooks"
	hook, err := webhookBusiness.CreateWebhook(ctx, webhookBusiness.WebhookCreateInput{
		Name: "Echoes", Type: "outgoing", TargetUrl: &public, Events: []string{"task.created"}, BotName: "Echoes", ScopeType: "org",
	}, adminID)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := webhookBusiness.RegenerateSecret(ctx, hook.Id)
	if err != nil || len(secret) < 6 {
		t.Fatalf("the signing secret: %d chars, %v", len(secret), err)
	}
	const token = "TESTSECRETzz9"

	// The endpoint: while failing, answers 500 with the signing secret echoed
	// (plain and base64) and a token in a URL; then 200.
	var mu sync.Mutex
	got, failing := 0, true
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		got++
		fail := failing
		mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"error":"try later","echo":%q,"b64":%q,"url":"https://x.test/h?token=%s"}`,
				secret, base64.StdEncoding.EncodeToString([]byte(secret)), token)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer endpoint.Close()
	count := func() int { mu.Lock(); defer mu.Unlock(); return got }
	waitFor := func(n int, why string) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); count() < n; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the endpoint has %d requests, not %d", why, count(), n)
			}
		}
	}
	stays := func(n int, why string) {
		t.Helper()
		time.Sleep(700 * time.Millisecond)
		if c := count(); c != n {
			t.Fatalf("%s: the endpoint has %d requests, not %d", why, c, n)
		}
	}
	pointAt := func(u string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, `UPDATE webhooks SET target_url = $1 WHERE id = $2`, u, hook.Id); err != nil {
			t.Fatal(err)
		}
	}
	var delivery int64
	stateOf := func() string {
		t.Helper()
		var s string
		if err := db.QueryRowContext(ctx, `SELECT state FROM webhook_deliveries WHERE id = $1`, delivery).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// 1. The first try: the far end echoes the secret and a token.
	pointAt(endpoint.URL)
	webhookBusiness.DispatchEvent(ctx, "task.created", map[string]interface{}{"task_uuid": uuid.NewString()})
	waitFor(1, "the first try")
	if err := db.QueryRowContext(ctx, `SELECT id FROM webhook_deliveries WHERE webhook_id = $1 ORDER BY id DESC LIMIT 1`, hook.Id).Scan(&delivery); err != nil {
		t.Fatal(err)
	}

	// 2. The second can't reach an address with the secret in its query.
	pointAt("http://127.0.0.1:1/h?sig=" + secret)
	if _, err := db.ExecContext(ctx, `UPDATE webhook_deliveries SET next_at = NOW() WHERE id = $1`, delivery); err != nil {
		t.Fatal(err)
	}
	if err := hooksBusiness.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhook_logs WHERE webhook_id = $1 AND error_message LIKE 'Couldn''t reach it%'`, hook.Id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the unreachable try was never logged")
		}
	}
	// What the server keeps holds the echoed secret (the test is of what it
	// answers), and the unreachable try's error never held it: it is written
	// without the address (reachError).
	var kept, said int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FILTER (WHERE response_body LIKE '%' || $2 || '%'), COUNT(*) FILTER (WHERE error_message LIKE '%' || $2 || '%' OR error_message LIKE '%127.0.0.1:1/h%') FROM webhook_logs WHERE webhook_id = $1`, hook.Id, secret).Scan(&kept, &said); err != nil || kept != 1 || said != 0 {
		t.Fatalf("the log keeps the echoed secret in %d tries and an error with the address in %d (%v)", kept, said, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE webhook_deliveries SET state = 'dead', finished_at = NOW() WHERE id = $1`, delivery); err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	router.Get("/webhooks/{webhookId}/logs", webhookController.HandleGetWebhookLogs)
	router.Get("/webhook-logs", webhookController.HandleGetGlobalWebhookLogs)
	router.Get("/webhooks/{webhookId}/deliveries", webhookController.HandleGetDeliveries)
	router.Post("/webhooks/{webhookId}/deliveries/{deliveryId}/replay", webhookController.HandleReplayDelivery)
	call := func(method, path string) (int, string) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, nil).WithContext(asAdmin))
		return w.Code, w.Body.String()
	}

	// 3. No reader is answered the secret, its base64, or the token.
	for _, path := range []string{
		"/webhooks/" + hook.Id.String() + "/logs?page=1&page_size=20",
		"/webhook-logs?webhook_id=" + hook.Id.String(),
		"/webhooks/" + hook.Id.String() + "/deliveries?state=dead&limit=10",
	} {
		code, body := call(http.MethodGet, path)
		if code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		// Said without the body: a failure here would print the secret.
		for i, leak := range []string{secret, base64.StdEncoding.EncodeToString([]byte(secret)), token} {
			if strings.Contains(body, leak) {
				t.Fatalf("%s answers secret %d of 3 (the signing secret, its base64, the token)", path, i+1)
			}
		}
		// A log hides the far end's echo; a delivery's error has nothing to
		// hide, its address never written.
		if strings.Contains(path, "logs") && !strings.Contains(body, hooksBusiness.Mask) && !strings.Contains(body, `•`) {
			t.Fatalf("%s hides nothing: %s", path, body)
		}
		if !strings.Contains(body, "connection refused") || strings.Contains(body, "127.0.0.1:1/h") {
			t.Fatalf("%s lost the error's cause or said its address: %s", path, body)
		}
	}

	// 4. Send again goes once: the second is refused with 409 and sends nothing.
	pointAt(endpoint.URL)
	mu.Lock()
	failing = false
	mu.Unlock()
	replay := "/webhooks/" + hook.Id.String() + "/deliveries/" + fmt.Sprint(delivery) + "/replay"
	if code, body := call(http.MethodPost, replay); code != http.StatusOK {
		t.Fatalf("Send again of a failed delivery: %d %s", code, body)
	}
	if code, body := call(http.MethodPost, replay); code != http.StatusConflict {
		t.Fatalf("a second Send again: %d %s", code, body)
	}
	waitFor(2, "the Send again")
	stays(2, "after a second Send again")

	// 5. One that arrived is never sent again.
	for deadline := time.Now().Add(15 * time.Second); stateOf() != "done"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the Send again never arrived: %s", stateOf())
		}
	}
	if code, body := call(http.MethodPost, replay); code != http.StatusConflict {
		t.Fatalf("Send again of a delivery that arrived: %d %s", code, body)
	}
	stays(2, "after a Send again of one that arrived")
	if code, _ := call(http.MethodPost, "/webhooks/"+hook.Id.String()+"/deliveries/999999999/replay"); code != http.StatusNotFound {
		t.Fatalf("Send again of no such delivery: %d", code)
	}

	// 6. Removed, its log still hides its signing secret: the far end isn't
	// told, so it goes on trusting that secret (CR 5014 item 1).
	if err := webhookBusiness.DeleteWebhook(ctx, hook.Id); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/webhooks/" + hook.Id.String() + "/logs?page=1&page_size=20",
		"/webhook-logs?webhook_id=" + hook.Id.String(),
	} {
		code, body := call(http.MethodGet, path)
		if code != http.StatusOK || !strings.Contains(body, "try later") {
			t.Fatalf("a removed webhook's log, %s: %d, its echo answered %v", path, code, strings.Contains(body, "try later"))
		}
		for i, leak := range []string{secret, base64.StdEncoding.EncodeToString([]byte(secret)), token} {
			if strings.Contains(body, leak) {
				t.Fatalf("a removed webhook's log, %s, answers secret %d of 3 (the signing secret, its base64, the token)", path, i+1)
			}
		}
	}
}
