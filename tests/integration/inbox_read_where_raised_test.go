//go:build integration
// +build integration

package integration_test

// Notifications M6: reading a thing clears every badge it raised. One reply
// raises the Threads badge and the Inbox's; reading the thread clears both.
// A notice about a doc is read when its person opens the doc, from its push,
// the Inbox or anywhere, even with "Don't record my views" on; and only their
// own notices, and only a doc they may open.

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	activityBusiness "github.com/akashc777/OneCamp/business/Activity"
	boardBusiness "github.com/akashc777/OneCamp/business/Board" // and hands the feed the board read rule
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	_ "github.com/akashc777/OneCamp/business/Follow" // hands the feed its notices
	readStateDomain "github.com/akashc777/OneCamp/domain/ReadState"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	threadModels "github.com/akashc777/OneCamp/models/postgres/Thread"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestReadingAThreadOrOpeningADocClearsWhatItRaisedInTheInbox(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.UseMqttClient(t, &noticeBroker{})
	dg := integration.SetupDgraph(t)

	// quiet has no feed item at all: only notices.
	reader, maya, quiet := uuid.New(), uuid.New(), uuid.New()
	for name, id := range map[string]uuid.UUID{"reader": reader, "maya": maya, "quiet": quiet} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, id.String()+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.PG.Exec(`INSERT INTO last_seen_activity (user_id, user_last_seen) VALUES ($1, NOW() - interval '1 hour'), ($2, NOW() - interval '1 hour')`, reader, quiet); err != nil {
		t.Fatal(err)
	}
	const live = "0001-01-01T00:00:00Z"
	now := time.Now().UTC()
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339Nano) }
	launch, design, root := uuid.NewString(), uuid.NewString(), uuid.New()
	plan, notes, secret := uuid.NewString(), uuid.NewString(), uuid.NewString()
	roadmap, hiring := uuid.NewString(), uuid.NewString()
	uids := dg.Mutate(t, []map[string]any{
		{"uid": "_:reader", "dgraph.type": "User", "user_uuid": reader.String(), "user_name": "reader"},
		{"uid": "_:maya", "dgraph.type": "User", "user_uuid": maya.String(), "user_name": "maya"},
		{"uid": "_:quiet", "dgraph.type": "User", "user_uuid": quiet.String(), "user_name": "quiet"},
		{"uid": "_:launch", "dgraph.type": "Channel", "ch_uuid": launch, "ch_name": "launch", "ch_private": false, "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:reader"}, {"uid": "_:maya"}}},
		// The reader's post in #launch, and Maya's reply in its thread since
		// the last look: the Inbox's COMMENT and the Threads badge's reply.
		{"uid": "_:post", "dgraph.type": "Post", "post_uuid": root.String(), "post_text": "launch numbers",
			"post_by": map[string]any{"uid": "_:reader"}, "post_channel": map[string]any{"uid": "_:launch"},
			"post_created_at": at(2 * time.Hour), "post_deleted_at": live},
		{"uid": "_:reply", "dgraph.type": "Comment", "comment_uuid": uuid.NewString(), "comment_text": "up 12%",
			"comment_post": map[string]any{"uid": "_:post"}, "comment_by": map[string]any{"uid": "_:maya"},
			"comment_on_content_added_by": map[string]any{"uid": "_:reader"}, "comment_created_at": at(20 * time.Minute), "comment_deleted_at": live},
		// The reader's post in #design and Maya's reply to it, read in the
		// channel since: on the same page as the #launch reply, whose thread
		// marker is NULL (never read), which must not lose this read.
		{"uid": "_:design", "dgraph.type": "Channel", "ch_uuid": design, "ch_name": "design", "ch_private": false, "ch_deleted_at": live,
			"ch_members": []map[string]any{{"uid": "_:reader"}, {"uid": "_:maya"}}},
		{"uid": "_:designPost", "dgraph.type": "Post", "post_uuid": uuid.NewString(), "post_text": "logo drafts",
			"post_by": map[string]any{"uid": "_:reader"}, "post_channel": map[string]any{"uid": "_:design"},
			"post_created_at": at(3 * time.Hour), "post_deleted_at": live},
		{"uid": "_:designReply", "dgraph.type": "Comment", "comment_uuid": uuid.NewString(), "comment_text": "the blue one",
			"comment_post": map[string]any{"uid": "_:designPost"}, "comment_by": map[string]any{"uid": "_:maya"},
			"comment_on_content_added_by": map[string]any{"uid": "_:reader"}, "comment_created_at": at(25 * time.Minute), "comment_deleted_at": live},
		// Two docs the reader may open, and Maya's private one they may not.
		{"uid": "_:plan", "dgraph.type": "Doc", "doc_uuid": plan, "doc_title": "Plan", "doc_private": false, "doc_deleted_at": live,
			"doc_created_by": map[string]any{"uid": "_:maya"}},
		{"uid": "_:notes", "dgraph.type": "Doc", "doc_uuid": notes, "doc_title": "Notes", "doc_private": false, "doc_deleted_at": live,
			"doc_created_by": map[string]any{"uid": "_:maya"}},
		{"uid": "_:secret", "dgraph.type": "Doc", "doc_uuid": secret, "doc_title": "Secret", "doc_private": true, "doc_deleted_at": live,
			"doc_created_by": map[string]any{"uid": "_:maya"}},
		// A board the reader may open, and Maya's private one they may not.
		{"uid": "_:roadmap", "dgraph.type": "Board", "board_uuid": roadmap, "board_title": "Roadmap", "board_private": false, "board_deleted_at": live,
			"board_created_by": map[string]any{"uid": "_:maya"}},
		{"uid": "_:hiring", "dgraph.type": "Board", "board_uuid": hiring, "board_title": "Hiring", "board_private": true, "board_deleted_at": live,
			"board_created_by": map[string]any{"uid": "_:maya"}},
	})
	if _, err := env.PG.Exec(`INSERT INTO channels (id, ch_name, ch_private) VALUES ($1, 'launch', false), ($2, 'design', false)`, launch, design); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PG.Exec(`INSERT INTO last_seen_channel (user_id, channel_id, user_last_seen) VALUES ($1, $2, NOW())`, reader, design); err != nil {
		t.Fatal(err)
	}
	// The thread, as a reply makes it: the reader is its author, with no
	// read; Maya, who replied, has read it to now, which reads nothing of the
	// reader's.
	if _, err := env.PG.Exec(`INSERT INTO threads (id, resource_kind, resource_uuid, created_by, last_reply_at) VALUES ($1, 'channel', $2, $3, $4)`,
		root, launch, reader, now.Add(-20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := env.PG.Exec(`INSERT INTO thread_participants (thread_id, user_uuid, role, last_read_at) VALUES ($1, $2, 'author', NULL), ($1, $3, 'replier', NOW())`,
		root, reader, maya); err != nil {
		t.Fatal(err)
	}
	noticeOn := func(who uuid.UUID, kind, id string, ago time.Duration) {
		t.Helper()
		if _, err := env.PG.Exec(`INSERT INTO resource_notices (id, user_uuid, kind, resource_kind, resource_uuid, reason, dedup_key, created_at)
			VALUES ($1, $2, $3 || '.mentioned', $3, $4, 'subject', $5, $6)`, uuid.New(), who, kind, id, uuid.NewString(), now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	notice := func(who uuid.UUID, doc string, ago time.Duration) { t.Helper(); noticeOn(who, "doc", doc, ago) }
	notice(reader, plan, 15*time.Minute)
	notice(reader, plan, 10*time.Minute)
	notice(reader, notes, 12*time.Minute)
	notice(reader, secret, 8*time.Minute)
	notice(maya, plan, 9*time.Minute)
	// One that lands after the open (written as the reader opens the doc):
	// the open read what had come, not this.
	notice(reader, plan, -time.Hour)

	badgeOf := func(t *testing.T, who uuid.UUID, name string) uint64 {
		t.Helper()
		n, err := activityBusiness.UnreadActivityCount(ctx, who, uids[name])
		if err != nil {
			t.Fatalf("counting %s's badge: %v", name, err)
		}
		return n
	}
	badge := func(t *testing.T) uint64 { t.Helper(); return badgeOf(t, reader, "reader") }
	// marked is what the Inbox's first page lists, by type, and what it
	// draws a dot on ("unread " and the type).
	marked := func(t *testing.T) map[string]int {
		t.Helper()
		p, err := activityBusiness.GetUnifiedActivity(ctx, activityBusiness.FeedQuery{User: reader, DgraphID: uids["reader"], Before: time.Now().Add(time.Minute), Limit: 50})
		if err != nil {
			t.Fatalf("reading the Inbox: %v", err)
		}
		out := map[string]int{}
		for _, it := range p.Activities {
			out[it.ActivityType]++
			if it.Unread {
				out["unread "+it.ActivityType]++
			}
		}
		return out
	}
	unreadNotices := func(t *testing.T, who uuid.UUID, doc string) int {
		t.Helper()
		var n int
		if err := env.PG.QueryRow(`SELECT COUNT(*) FROM resource_notices WHERE user_uuid = $1 AND resource_uuid = $2 AND read_at IS NULL`, who, doc).Scan(&n); err != nil {
			t.Errorf("reading the notices' read marks: %v", err)
		}
		return n
	}

	if got := badge(t); got != 5 {
		t.Fatalf("before any read the badge says %d; want 5: the #launch reply and the four notices, not the #design reply read in its channel", got)
	}
	t.Run("reading the thread clears its reply from the Inbox as well as from Threads", func(t *testing.T) {
		if ok, err := threadModels.MarkRead(ctx, root, reader, time.Now()); err != nil || !ok {
			t.Fatalf("reading the thread: %v %v", ok, err)
		}
		if got := badge(t); got != 4 {
			t.Errorf("after reading the thread the badge says %d; want 4: the reply was read where it is", got)
		}
		// The sidebar counts the badge at the marks it read itself
		// (readStateDomain.Sidebar): the thread's mark comes in that one
		// statement too, so both badges say the same.
		s, err := readStateDomain.Sidebar(ctx, reader, nil, nil)
		if err != nil {
			t.Fatalf("the sidebar's marks: %v", err)
		}
		if got, err := activityBusiness.UnreadActivityCountAt(ctx, reader, uids["reader"], s); err != nil || got != 4 {
			t.Errorf("after reading the thread the sidebar's badge says %d (%v); want 4, as the badge says", got, err)
		}
		if got := marked(t); got["COMMENT"] != 2 || got["unread COMMENT"] != 0 {
			t.Errorf("the Inbox lists %v; want both replies listed, and no dot on either: one was read in its thread, one in its channel", got)
		}
	})
	t.Run("opening a doc reads its person's notices on it, and nobody else's", func(t *testing.T) {
		if err := docBusiness.RecordDocView(ctx, plan, uids["reader"], reader.String()); err != nil {
			t.Fatalf("opening the plan: %v", err)
		}
		if got := badge(t); got != 2 {
			t.Errorf("after opening the plan the badge says %d; want 2: its two notices are read", got)
		}
		if got := unreadNotices(t, reader, plan); got != 1 {
			t.Errorf("the reader's notices on the plan still unread: %d, want 1: the one that came after the open", got)
		}
		if got := unreadNotices(t, maya, plan); got != 1 {
			t.Errorf("Maya's notice on the plan unread: %d, want 1: the reader's open reads only their own", got)
		}
	})
	t.Run("with Don't record my views on, opening a doc still reads its notices", func(t *testing.T) {
		if _, err := env.PG.Exec(`INSERT INTO users_notification_preferences (user_id, unsubscribe_token, record_views) VALUES ($1, 'unsub-reader', false)`, reader); err != nil {
			t.Fatal(err)
		}
		if err := docBusiness.RecordDocView(ctx, notes, uids["reader"], reader.String()); err != nil {
			t.Fatalf("opening the notes: %v", err)
		}
		if got := badge(t); got != 1 {
			t.Errorf("after opening the notes the badge says %d; want 1: its notice is read, views recorded or not", got)
		}
		var viewed int
		if err := env.PG.QueryRow(`SELECT COUNT(*) FROM resource_views WHERE resource_uuid = $1`, notes).Scan(&viewed); err != nil || viewed != 0 {
			t.Errorf("the notes' recorded views: %d (%v), want none: the reader chose not to be recorded", viewed, err)
		}
	})
	t.Run("a doc they may not open reads nothing", func(t *testing.T) {
		if err := docBusiness.RecordDocView(ctx, secret, uids["reader"], reader.String()); err == nil {
			t.Error("the reader opened Maya's private doc")
		}
		if got := unreadNotices(t, reader, secret); got != 1 {
			t.Errorf("the reader's notice on the private doc unread: %d, want 1: only a doc they may open reads it", got)
		}
		if got := badge(t); got != 1 {
			t.Errorf("the badge says %d; want 1, the private doc's notice", got)
		}
	})
	t.Run("opening a board reads its notices, and only a board they may open", func(t *testing.T) {
		noticeOn(reader, "board", roadmap, 7*time.Minute)
		noticeOn(reader, "board", hiring, 6*time.Minute)
		if err := boardBusiness.RecordBoardView(ctx, roadmap, uids["reader"], reader.String()); err != nil {
			t.Fatalf("opening the roadmap: %v", err)
		}
		if got := unreadNotices(t, reader, roadmap); got != 0 {
			t.Errorf("the reader's notice on the roadmap unread: %d, want 0: opening the board reads it", got)
		}
		if err := boardBusiness.RecordBoardView(ctx, hiring, uids["reader"], reader.String()); err == nil {
			t.Error("the reader opened Maya's private board")
		}
		if got := unreadNotices(t, reader, hiring); got != 1 {
			t.Errorf("the reader's notice on the private board unread: %d, want 1: it is read only after the board's access check passes", got)
		}
	})
	t.Run("an unread notice older than the ones an open reads stays on the badge", func(t *testing.T) {
		// No feed item pads the badge's bound: the newer notices read by the
		// open must not hide the older unread one.
		notice(quiet, notes, 30*time.Minute)
		notice(quiet, plan, 10*time.Minute)
		notice(quiet, plan, 5*time.Minute)
		if got := badgeOf(t, quiet, "quiet"); got != 3 {
			t.Fatalf("before any open quiet's badge says %d; want 3, the three notices", got)
		}
		if err := docBusiness.RecordDocView(ctx, plan, uids["quiet"], quiet.String()); err != nil {
			t.Fatalf("opening the plan: %v", err)
		}
		if got := badgeOf(t, quiet, "quiet"); got != 1 {
			t.Errorf("after opening the plan quiet's badge says %d; want 1: the notes' older notice is still unread", got)
		}
	})
}
