//go:build integration

package business

import (
	"context"
	"testing"

	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// slack-23 H1, end to end: the outbox runs a message's events again until they
// are queued, and a second run of the same event row leaves the webhook one
// delivery, not two (the sink queues it as the event's own id; business/Hooks
// keeps one delivery per webhook and event).
func TestARerunOfAPostsEventsLeavesOneWebhookDelivery(t *testing.T) {
	ctx := context.Background()
	env := integration.ConnectServerPostgres(t)
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	owner, launch, post := uuid.New(), uuid.New(), uuid.New()
	if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, $2, 'ana', 'Ana', NOW(), NOW())`, owner, "ana-"+owner.String()[:8]+"@example.test"); err != nil {
		t.Fatal(err)
	}
	const live = "0001-01-01T00:00:00Z"
	dg.Mutate(t, []map[string]any{
		{"uid": "_:a", "dgraph.type": "User", "user_uuid": owner.String(), "user_name": "Ana", "user_deleted_at": live},
		{"uid": "_:l", "dgraph.type": "Channel", "ch_uuid": launch.String(), "ch_name": "launch", "ch_private": false,
			"ch_post_policy": "everyone", "ch_deleted_at": live, "ch_members": []map[string]any{{"uid": "_:a"}}},
		{"uid": "_:p", "dgraph.type": "Post", "post_uuid": post.String(), "post_text": "<p>the plan</p>", "post_deleted_at": live,
			"post_by": map[string]any{"uid": "_:a"}, "post_channel": map[string]any{"uid": "_:l"}},
	})
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'launch', false)`, []any{launch}},
		{`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, []any{post, launch, owner}},
		{`INSERT INTO webhooks (id, name, type, token_hash, target_url, events, created_by, scope_type)
			VALUES ($1, 'posts', 'outgoing', $2, $3, '["post.created"]', $4, 'org')`,
			[]any{uuid.New(), "hash-" + post.String(), "https://hooks.example.com/" + post.String(), owner}},
	} {
		if _, err := env.PG.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	webhookBusiness.ForgetDispatchCacheForTest()

	ev := outboxBusiness.Event{EventID: uuid.NewString(), Topic: MessageTopic, Kind: MessageCreated, Key: "channel:" + launch.String(),
		Entities: map[string]string{"message": post.String(), "conversation": launch.String(), "kind": "channel"}, Attempt: 1}
	deliveries := func() int {
		t.Helper()
		var n int
		if err := env.PG.QueryRow(`SELECT count(*) FROM webhook_deliveries d JOIN webhooks w ON w.id = d.webhook_id
			WHERE w.target_url = $1`, "https://hooks.example.com/"+post.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for run := 1; run <= 2; run++ {
		if err := eventsSink(ctx, ev); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if n := deliveries(); run == 1 && n != 1 {
			t.Fatalf("the first run queued %d deliveries, want 1 (the webhook should be sent the post)", n)
		}
	}
	if n := deliveries(); n != 1 {
		t.Fatalf("two runs of one event row queued %d webhook deliveries, want 1", n)
	}
}
