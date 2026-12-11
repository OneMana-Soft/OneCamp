//go:build integration

package business

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	notifyBusiness "github.com/akashc777/OneCamp/business/Notify"
	outboxBusiness "github.com/akashc777/OneCamp/business/Outbox"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Activity"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// The notify sink's retry, through the real Tell (Plan, then Deliver's
// record on Postgres) and the real claims on Redis: a post names two people,
// one's Activity item fails once; the run fails, and its retry, though Deliver
// writes and pushes nobody new, sends that one's item, once, and nobody
// else's (CR-708 F1).
func TestANoticeThatFailedIsSentOnTheRetryThroughTheRealTell(t *testing.T) {
	ctx := context.Background()
	env := integration.ConnectServerPostgres(t)
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)

	ana, sam, jonas, launch, post := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, u := range []struct {
		id   uuid.UUID
		name string
	}{{ana, "ana"}, {sam, "sam"}, {jonas, "jonas"}} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, u.id, u.name+"-"+u.id.String()[:8]+"@example.test", u.name, u.name); err != nil {
			t.Fatal(err)
		}
	}
	const live = "0001-01-01T00:00:00Z"
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:a", "dgraph.type": "User", "user_uuid": ana.String(), "user_name": "ana", "user_deleted_at": live},
		{"uid": "_:s", "dgraph.type": "User", "user_uuid": sam.String(), "user_name": "sam", "user_deleted_at": live},
		{"uid": "_:j", "dgraph.type": "User", "user_uuid": jonas.String(), "user_name": "jonas", "user_deleted_at": live},
		{"uid": "_:l", "dgraph.type": "Channel", "ch_uuid": launch.String(), "ch_name": "launch", "ch_private": false,
			"ch_post_policy": "everyone", "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:a"}, {"uid": "_:s"}, {"uid": "_:j"}}},
	})
	chip := func(id uuid.UUID, uid, name string) string {
		return `<span data-type="mention" data-id="` + id.String() + "@" + uid + `">@` + name + `</span>`
	}
	dg.Mutate(t, []map[string]any{
		{"uid": "_:p", "dgraph.type": "Post", "post_uuid": post.String(), "post_deleted_at": live,
			"post_text": "<p>" + chip(sam, uids["s"], "sam") + " " + chip(jonas, uids["j"], "jonas") + " the plan</p>",
			"post_by":   map[string]any{"uid": uids["a"]}, "post_channel": map[string]any{"uid": uids["l"]},
			"post_mentions": []map[string]any{{"dgraph.type": "Mention",
				"mention_users": []map[string]any{{"uid": uids["s"]}, {"uid": uids["j"]}}}}},
	})
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'launch', false)`, []any{launch}},
		{`INSERT INTO posts (id, post_channel, created_by) VALUES ($1, $2, $3)`, []any{post, launch, ana}},
	} {
		if _, err := env.PG.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	// In the channel: a member has a setting for it from joining.
	for _, id := range []uuid.UUID{ana, sam, jonas} {
		if _, err := env.PG.Exec(`INSERT INTO users_channel_notification (user_id, channel_id, notification_type)
			VALUES ($1, $2, 'mention')`, id, launch); err != nil {
			t.Fatal(err)
		}
	}

	pTell, pSend := tellPost, sendActivityTo
	t.Cleanup(func() { tellPost, sendActivityTo = pTell, pSend })
	var mu sync.Mutex
	var newlyTold [][]string
	var planned []string
	var plans [][]notifyBusiness.Decision
	tellPost = func(ctx context.Context, ev notifyBusiness.Event) (newly, plan []notifyBusiness.Decision) {
		newly, plan = notifyBusiness.TellPlanned(ctx, ev)
		newlyTold = append(newlyTold, notifyBusiness.Told(newly))
		planned = notifyBusiness.By(plan, notifyBusiness.ToInbox)
		plans = append(plans, plan)
		return newly, plan
	}
	sent, failedOnce := map[string]int{}, false
	sendActivityTo = func(_ context.Context, to []string, _ *dgraphModels.UnifiedActivityItem) map[string]error {
		mu.Lock()
		defer mu.Unlock()
		errs := map[string]error{}
		for _, r := range to {
			if r == jonas.String() && !failedOnce {
				failedOnce = true
				errs[r] = errors.New("the broker didn't answer")
				continue
			}
			sent[r]++
		}
		return errs
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := env.PG.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE event_id = $1`,
			"channel:"+launch.String()+":"+post.String()).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	ev := outboxBusiness.Event{EventID: uuid.NewString(), Topic: MessageTopic, Kind: MessageCreated, Key: "channel:" + launch.String(),
		Entities: map[string]string{"message": post.String(), "conversation": launch.String(), "kind": "channel"}, Attempt: 1}
	if err := notifySink(ctx, ev); err == nil {
		t.Fatalf("the run whose send to jonas failed returned nil, so the outbox won't retry it (planned to the Inbox: %v, sent %v; told %d times, plans %+v)", planned, sent, len(plans), plans)
	}
	written := rows()
	if written == 0 {
		t.Fatalf("the first run recorded no deliveries (planned to the Inbox: %v)", planned)
	}
	ev.Attempt = 2
	if err := notifySink(ctx, ev); err != nil {
		t.Fatalf("the retry failed again: %v", err)
	}
	if want := map[string]int{sam.String(): 1, jonas.String(): 1}; !reflect.DeepEqual(sent, want) {
		t.Errorf("sent %v over two runs, want sam and jonas once each: the given-back item on the retry, nobody twice", sent)
	}
	if len(newlyTold) != 2 || len(newlyTold[1]) != 0 {
		t.Errorf("newly told per run %v: the retry must deliver (record, push) to nobody new", newlyTold)
	}
	if n := rows(); n != written {
		t.Errorf("the retry recorded %d deliveries more, want none", n-written)
	}
}
