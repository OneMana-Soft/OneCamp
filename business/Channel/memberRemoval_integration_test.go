//go:build integration

package business

// A removal the graph refuses leaves the person's level row in Postgres as it
// was (CR-608 F1). The real delete and the real put-back run against a real
// Postgres; only the graph write is a stand-in, and it fails as the call's ctx
// goes, so the put-back must outlive that ctx.
//
// Run: go test -tags=integration ./business/Channel/ -run TestAGraphWriteThatFailsPutsTheRealLevelRowBack -v

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	conversationDomain "github.com/akashc777/OneCamp/domain/Conversation"
	ucnDomain "github.com/akashc777/OneCamp/domain/UserChannelNotification"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	conversationModels "github.com/akashc777/OneCamp/models/postgres/Conversation"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestAGraphWriteThatFailsPutsTheRealLevelRowBack(t *testing.T) {
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(context.Background(), env.DSN); err != nil {
		t.Fatal(err)
	}
	mod, sam, launch := uuid.New(), uuid.New(), uuid.New()
	for name, id := range map[string]uuid.UUID{"mod": mod, "sam": sam} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private, created_by) VALUES ($1, 'launch', true, $2)`, launch, mod); err != nil {
		t.Fatal(err)
	}
	ch := launch.String()
	conversationDomain.Added(context.Background(), conversationDomain.KindChannel, ch, conversationModels.RoleMember, sam.String())
	// Sam chose mentions only, some time ago.
	at := time.Date(2026, 3, 2, 9, 30, 0, 0, time.UTC)
	if _, err := env.PG.Exec(`INSERT INTO users_channel_notification (user_id, channel_id, notification_type, updated_at) VALUES ($1, $2, $3, $4)`,
		sam, launch, postgressStruct.NOTIFICATION_TYPE_MENTION, at); err != nil {
		t.Fatal(err)
	}

	oldDrop, oldTell := dropMemberEdge, tellRemoved
	t.Cleanup(func() { dropMemberEdge, tellRemoved = oldDrop, oldTell })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	refused := errors.New("the graph refused the write")
	asked := false
	dropMemberEdge = func(context.Context, string, string) error {
		asked = true
		if rows, _, _ := env.LevelRow(t, sam.String(), ch); rows != 0 {
			t.Error("the graph was asked to drop Sam before his level row went")
		}
		cancel() // the call is gone by the time the graph answers
		return refused
	}
	told := false
	tellRemoved = func(context.Context, string, string, string) { told = true }

	if err := DeleteChannelMemberEdge(ctx, "0x1", "0x2", sam.String(), ch); !errors.Is(err, refused) {
		t.Fatalf("the removal answered %v; want the graph's error", err)
	}
	if !asked {
		t.Fatal("the graph was never asked, so nothing was put back")
	}
	if rows, level, updated := env.LevelRow(t, sam.String(), ch); rows != 1 || level != postgressStruct.NOTIFICATION_TYPE_MENTION || !updated.Equal(at) {
		t.Errorf("Sam's level row after the graph refused: %d rows, %q set at %v; want one, %q set at %v",
			rows, level, updated, postgressStruct.NOTIFICATION_TYPE_MENTION, at)
	}
	ids, _, err := ucnDomain.Members(context.Background(), ch, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ids, sam.String()) {
		t.Error("the graph kept Sam in the channel, but Members() no longer counts him: its posts and calls would skip him")
	}
	if told {
		t.Error("a removal the graph refused was told to caches, the broker and webhooks")
	}
}
