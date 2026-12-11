//go:build integration

package integration_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	notification "github.com/akashc777/OneCamp/business/Notification"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	"github.com/akashc777/OneCamp/tests/integration"
)

// scardTrips counts the round trips to Redis that carry an SCARD: the command
// alone, or a pipeline with one or more in it.
type scardTrips struct {
	mu sync.Mutex
	n  int
}

func (s *scardTrips) DialHook(next redis.DialHook) redis.DialHook { return next }

func (s *scardTrips) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "scard" {
			s.mu.Lock()
			s.n++
			s.mu.Unlock()
		}
		return next(ctx, cmd)
	}
}

func (s *scardTrips) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			if cmd.Name() == "scard" {
				s.mu.Lock()
				s.n++
				s.mu.Unlock()
				break
			}
		}
		return next(ctx, cmds)
	}
}

func (s *scardTrips) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.n
}

// An email event to several people who want email only while they're away
// reads all their device sets in one round trip, not one per person (H2-E1,
// MAIN's condition 4: one SCARD pipeline per request). Who is emailed is as
// before: the one with a device connected is not, the ones with none are,
// someone who set themselves offline with the app open is, and someone who
// wants email whether or not they're online is emailed.
func TestAnEmailEventReadsItsPeoplesDeviceSetsInOneRoundTrip(t *testing.T) {
	w := seedWorkWorld(t)
	integration.SetupRedis(t)
	ctx := context.Background()
	// Notification email on, as an install with a sending key has it; nothing
	// is sent, the queue is read.
	t.Setenv("RESEND_API_KEY", "re_test")
	t.Setenv("EMAIL_ESSENTIAL_ONLY", "")
	t.Setenv("FRONTEND_DOMAIN", "https://team.example.test")
	// gus has set himself offline in the graph.
	gus := uuid.New()
	w.people["gus"] = gus
	w.exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'gus@acme.test', 'gus', 'gus', NOW(), NOW())`, gus)
	w.dg.Mutate(t, []map[string]any{{"uid": "_:gus", "dgraph.type": "User", "user_uuid": gus.String(), "user_name": "gus",
		"user_deleted_at": "0001-01-01T00:00:00Z", "user_status": "offline"}})
	// ben, cy, dee, eve and gus want email only while away (the default); fay
	// wants it always.
	for _, name := range []string{"ben", "cy", "dee", "eve", "gus"} {
		w.exec(`INSERT INTO users_notification_preferences (user_id, unsubscribe_token) VALUES ($1, $2)`, w.people[name], uuid.NewString())
	}
	w.exec(`INSERT INTO users_notification_preferences (user_id, unsubscribe_token, email_only_when_offline) VALUES ($1, $2, false)`, w.people["fay"], uuid.NewString())
	// ben, fay and gus have the app open.
	for _, name := range []string{"ben", "fay", "gus"} {
		if _, err := userDomain.ConnectDevice(ctx, w.people[name].String(), "web-1"); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"ben", "cy", "dee", "eve", "fay", "gus"}
	var to []notification.Recipient
	for _, name := range names {
		to = append(to, notification.Recipient{UserUUID: w.people[name]})
	}

	countRedis(t)
	scard := &scardTrips{}
	redisInit.RedisClient.AddHook(integration.OwnRedisHook(scard))
	enqueued := notification.Dispatch(ctx, notification.Event{
		Type:          notification.EventChannelMention,
		ActorName:     "ana",
		ActorUUID:     w.people["ana"].String(),
		SubjectLine:   "ana mentioned you in #web",
		Title:         "ana mentioned you",
		Body:          "the launch list",
		CTAURL:        "https://team.example.test/app/chat",
		DedupKeyParts: []string{uuid.NewString()},
		Recipients:    to,
	})
	if got := scard.count(); got != 1 {
		t.Errorf("an email event to 5 people who want email only while away read their device sets in %d round trips, want 1", got)
	}

	emailed := map[string]bool{}
	rows, err := w.env.PG.Query(`SELECT user_id::text FROM notification_email_queue`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		emailed[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"ben": false, "cy": true, "dee": true, "eve": true, "fay": true, "gus": true}
	for _, name := range names {
		if emailed[w.people[name].String()] != want[name] {
			t.Errorf("%s emailed: %v, want %v", name, emailed[w.people[name].String()], want[name])
		}
	}
	if enqueued != 5 {
		t.Errorf("Dispatch enqueued %d, want 5", enqueued)
	}
}
