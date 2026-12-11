//go:build integration

package business

// NOTIF-H5: the daily memory-digest email quoted memory items from a private
// channel, a project or a DM its reader could no longer read: the digest
// gathered each person's items by owner and never asked, at send time,
// whether they still belonged where each item lives. A member removed from a
// private channel kept getting its text by email. Now the digest (the daily
// one and the test one), like the home's attention list, keeps only what its
// reader can read at send time, through the one check memory items have
// (memoryItemVisibleTo, in its batch form).
//
// Run: go test -tags=integration ./business/AI/ -run TestTheDigestQuotesOnlyWhatItsReaderCanRead -v

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	redisInit "github.com/akashc777/OneCamp/initializers/redis"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestTheDigestQuotesOnlyWhatItsReaderCanRead(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t) // the run takes its day's lock
	dg := integration.SetupDgraph(t)
	integration.StubMqttClient(t)

	member, peer, ann, bob := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for name, id := range map[string]uuid.UUID{"member": member, "peer": peer, "ann": ann, "bob": bob} {
		if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, id.String()+"@example.test", name, name); err != nil {
			t.Fatal(err)
		}
	}
	// The member wants a digest every day.
	if _, err := env.PG.Exec(`INSERT INTO users_notification_preferences (user_id, email_digest_frequency, unsubscribe_token)
		VALUES ($1, 'daily', $2)`, member, uuid.NewString()); err != nil {
		t.Fatal(err)
	}

	// Where the member is now: #general and the website project, and a DM
	// with peer. They were removed from #private and left the launch
	// project; ann and bob's DM was never theirs.
	general, private := uuid.New(), uuid.New()
	website, launch := uuid.New(), uuid.New()
	ourDM := member.String() + " " + peer.String()
	theirDM := ann.String() + " " + bob.String()
	zero := "0001-01-01T00:00:00Z"
	dg.Mutate(t, []map[string]any{{"uid": "_:member", "dgraph.type": "User", "user_uuid": member.String(), "user_name": "member",
		"user_channels": []map[string]any{{"uid": "_:general", "dgraph.type": "Channel", "ch_uuid": general.String(), "ch_name": "general", "ch_deleted_at": zero}},
		"user_projects": []map[string]any{{"uid": "_:website", "dgraph.type": "Project", "project_uuid": website.String(), "project_name": "website", "project_deleted_at": zero}},
		"user_dms": []map[string]any{{"uid": "_:dm", "dgraph.type": "Dm", "dm_grouping_id": ourDM,
			"dm_participants": []map[string]any{{"uid": "_:member"}, {"uid": "_:peer", "dgraph.type": "User", "user_uuid": peer.String(), "user_name": "peer"}}}},
	}})

	// The member's overdue commitments, one in each place, by what it says.
	write := func(content, column, scope string) {
		t.Helper()
		if _, err := env.PG.Exec(`INSERT INTO workspace_memory_items
			(kind, content, status, owner_user_id, `+column+`, due_at, dedup_hash)
			VALUES ('commitment', $1, 'open', $2, $3, NOW() - interval '1 day', $4)`, content, member, scope, uuid.NewString()); err != nil {
			t.Fatal(err)
		}
	}
	write("Send the general numbers", "channel_uuid", general.String())
	write("Send the private salary sheet", "channel_uuid", private.String())
	write("Review the website copy", "project_uuid", website.String())
	write("Ship the launch plan", "project_uuid", launch.String())
	write("Call peer about the venue", "chat_grp_id", ourDM)
	write("Book ann and bob's flights", "chat_grp_id", theirDM)
	readable := []string{"Call peer about the venue", "Review the website copy", "Send the general numbers"}
	unreadable := []string{"Book ann and bob's flights", "Send the private salary sheet", "Ship the launch plan"}

	// says lists which of the six commitments a text quotes.
	says := func(text string) []string {
		var got []string
		for _, c := range append(slices.Clone(readable), unreadable...) {
			if strings.Contains(text, c) {
				got = append(got, c)
			}
		}
		slices.Sort(got)
		return got
	}

	t.Run("the daily digest quotes only what its reader can read now", func(t *testing.T) {
		var mu sync.Mutex
		sent := map[string]string{}
		was := sendMemoryDigest
		sendMemoryDigest = func(to, subject, body string) { mu.Lock(); sent[to] += subject + "\n" + body; mu.Unlock() }
		t.Cleanup(func() { sendMemoryDigest = was })

		runDigest(ctx, time.Now())

		mu.Lock()
		defer mu.Unlock()
		if got := says(sent[member.String()]); !slices.Equal(got, readable) {
			t.Errorf("the member's digest quotes %q; want only %q: they were removed from #private, left the launch project and were never in ann and bob's DM", got, readable)
		}
		if !strings.Contains(sent[member.String()], "You have 3 open items") {
			t.Errorf("the member's digest counts what it can't show: %q", firstLine(sent[member.String()]))
		}
	})

	t.Run("the test digest quotes only what its reader can read now", func(t *testing.T) {
		if _, err := env.PG.Exec(`UPDATE ai_settings SET enabled = true, memory_layer_enabled = true`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = env.PG.Exec(`UPDATE ai_settings SET enabled = false, memory_layer_enabled = false`) })
		var body string
		was := sendMemoryDigestNow
		sendMemoryDigestNow = func(_ context.Context, _ string, subject, b string) int { body = subject + "\n" + b; return 1 }
		t.Cleanup(func() { sendMemoryDigestNow = was })

		if err := SendTestMemoryDigest(ctx, member.String()); err != nil {
			t.Fatal(err)
		}
		if got := says(body); !slices.Equal(got, readable) {
			t.Errorf("the member's test digest quotes %q; want only %q", got, readable)
		}
	})

	t.Run("the home's attention list shows only what its reader can read now", func(t *testing.T) {
		profile, err := userDomain.GetActiveDgraphUserInfoByUUID(ctx, member.String())
		if err != nil || profile == nil {
			t.Fatalf("the member's profile: %v", err)
		}
		me := &userModels.UserInfo{UserDgraphInfo: *profile}
		me.UserPostgresInfo.Id = member
		var titles []string
		for _, it := range gatherMemoryAttentionItems(ctx, me) {
			titles = append(titles, it.Title)
		}
		if got := says(strings.Join(titles, "\n")); !slices.Equal(got, readable) {
			t.Errorf("the member's attention list shows %q; want only %q", got, readable)
		}
	})
}

// firstLine is a text's first line.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// V-1294: the nudge pass's read is bounded by age to what it can nudge of;
// the digest shares the read and lists every open item however old, as it
// did: a commitment 40 days overdue, one with no due date untouched for 30
// days, and a question untouched for 60.
func TestTheDigestListsItemsPastTheNudgeAgeBound(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t) // the run takes its day's lock
	dg := integration.SetupDgraph(t)
	integration.StubMqttClient(t)
	member, channel := nudgeMember(t, env, dg, "member")
	if _, err := env.PG.Exec(`INSERT INTO users_notification_preferences (user_id, email_digest_frequency, unsubscribe_token)
		VALUES ($1, 'daily', $2)`, member, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	old := []string{"Book the caterer", "Draft the seating plan", "Who signs the lease?"}
	memoryItemFor(t, env, member, channel, "commitment", old[0], "1 day", "NOW() - interval '40 days'")
	memoryItemFor(t, env, member, channel, "commitment", old[1], "30 days", "NULL")
	memoryItemFor(t, env, member, channel, "question", old[2], "60 days", "NULL")

	var mu sync.Mutex
	sent := map[string]string{}
	was := sendMemoryDigest
	sendMemoryDigest = func(to, subject, body string) { mu.Lock(); sent[to] += subject + "\n" + body; mu.Unlock() }
	t.Cleanup(func() { sendMemoryDigest = was })
	runDigest(ctx, time.Now())
	mu.Lock()
	defer mu.Unlock()
	for _, item := range old {
		if !strings.Contains(sent[member.String()], item) {
			t.Errorf("the member's digest leaves out %q: %q", item, sent[member.String()])
		}
	}
}

// V-1330: the digest's read is capped (maxDigestRowsPerPage) and ordered by
// owner. It was one read: on a workspace over the cap every owner past the
// cut never got a digest, run after run, and the owner it was cut in got
// part of theirs; the test digest read everyone's capped rows and kept its
// person's, so a person past the cut got an empty one. Now a run walks the
// read a page at a time, each owner whole in one page, and the test digest
// reads only its person. A second run the same day sends nobody a second.
func TestTheDigestReachesEveryOwnerOfAWorkspaceOverItsCap(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	integration.SetupRedis(t)
	dg := integration.SetupDgraph(t)
	integration.StubMqttClient(t)

	type owner struct{ id, channel uuid.UUID }
	var owners []owner
	for _, name := range []string{"ann", "bob", "cat"} {
		id, channel := nudgeMember(t, env, dg, name)
		if _, err := env.PG.Exec(`INSERT INTO users_notification_preferences (user_id, email_digest_frequency, unsubscribe_token)
			VALUES ($1, 'daily', $2)`, id, uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		owners = append(owners, owner{id, channel})
	}
	// The read goes by owner uuid: first, second and third in its order.
	slices.SortFunc(owners, func(a, b owner) int { return bytes.Compare(a.id[:], b.id[:]) })
	first, second, third := owners[0], owners[1], owners[2]

	// The first owner fills the read but one row, in one write.
	if _, err := env.PG.Exec(`INSERT INTO workspace_memory_items
		(kind, content, status, owner_user_id, channel_uuid, due_at, dedup_hash)
		SELECT 'commitment', 'Bulk commitment ' || g, 'open', $1, $2, NOW() - interval '1 day', $3::text || g::text
		FROM generate_series(1, $4::int) g`, first.id, first.channel, uuid.NewString()+"-", maxDigestRowsPerPage-1); err != nil {
		t.Fatal(err)
	}
	// The read is cut in the second owner: one of theirs fits, one doesn't.
	// The third is past the cut.
	secondItems := []string{"Send the venue deposit", "Confirm the caterer"}
	for _, c := range secondItems {
		memoryItemFor(t, env, second.id, second.channel, "commitment", c, "1 day", "NOW() - interval '1 day'")
	}
	thirdItem := "Who signs the lease?"
	memoryItemFor(t, env, third.id, third.channel, "question", thirdItem, "8 days", "NULL")

	t.Run("every owner gets one digest a day, whole", func(t *testing.T) {
		var mu sync.Mutex
		sent := map[uuid.UUID][]string{}
		was := sendMemoryDigest
		sendMemoryDigest = func(to, subject, body string) {
			mu.Lock()
			sent[uuid.MustParse(to)] = append(sent[uuid.MustParse(to)], subject+"\n"+body)
			mu.Unlock()
		}
		t.Cleanup(func() { sendMemoryDigest = was })
		// pages counts each run's reads, and what each read.
		var pages []int
		listActionable = func(ctx context.Context, r memoryModels.ActionableRead) ([]memoryModels.DigestItem, error) {
			items, err := memoryModels.ListActionableForDigest(ctx, r)
			pages = append(pages, len(items))
			return items, err
		}
		t.Cleanup(func() { listActionable = memoryModels.ListActionableForDigest })

		now := time.Now()
		runDigest(ctx, now)
		firstRun := slices.Clone(pages)
		runDigest(ctx, now) // a second run the same day
		t.Logf("the run read %d page(s) of %v rows", len(firstRun), firstRun)
		if len(firstRun) < 2 {
			t.Errorf("the run read %d page(s) %v; want a second past the cut", len(firstRun), firstRun)
		}
		if len(pages) != len(firstRun) {
			t.Errorf("the second run the same day read %d page(s); want none: the day's run is done", len(pages)-len(firstRun))
		}

		mu.Lock()
		defer mu.Unlock()
		for _, o := range []struct {
			name string
			id   uuid.UUID
		}{{"first", first.id}, {"second", second.id}, {"third", third.id}} {
			if got := len(sent[o.id]); got != 1 {
				t.Errorf("the %s owner got %d digests from two runs the same day; want exactly one", o.name, got)
			}
		}
		for _, c := range secondItems {
			if !strings.Contains(strings.Join(sent[second.id], "\n"), c) {
				t.Errorf("the second owner's digest leaves out %q: the read was cut in their items, and the next page reads them whole", c)
			}
		}
		if !strings.Contains(strings.Join(sent[third.id], "\n"), thirdItem) {
			t.Errorf("the third owner's digest leaves out %q: they are past the read's cut", thirdItem)
		}
	})

	t.Run("the test digest of an owner past the cut lists theirs", func(t *testing.T) {
		if _, err := env.PG.Exec(`UPDATE ai_settings SET enabled = true, memory_layer_enabled = true`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = env.PG.Exec(`UPDATE ai_settings SET enabled = false, memory_layer_enabled = false`) })
		var body string
		was := sendMemoryDigestNow
		sendMemoryDigestNow = func(_ context.Context, _ string, subject, b string) int { body = subject + "\n" + b; return 1 }
		t.Cleanup(func() { sendMemoryDigestNow = was })
		var reads int
		var others []uuid.UUID
		listActionable = func(ctx context.Context, r memoryModels.ActionableRead) ([]memoryModels.DigestItem, error) {
			items, err := memoryModels.ListActionableForDigest(ctx, r)
			reads++
			for _, di := range items {
				if di.OwnerID != third.id {
					others = append(others, di.OwnerID)
				}
			}
			return items, err
		}
		t.Cleanup(func() { listActionable = memoryModels.ListActionableForDigest })

		if err := SendTestMemoryDigest(ctx, third.id.String()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, thirdItem) {
			t.Errorf("the third owner's test digest leaves out %q: %q", thirdItem, firstLine(body))
		}
		if reads != 1 || len(others) > 0 {
			t.Errorf("the test digest made %d read(s), with %d item(s) of other people; want one read of its person's alone", reads, len(others))
		}
	})

	t.Run("a run whose day lock can't be checked sends nothing", func(t *testing.T) {
		client := redisInit.RedisClient
		redisInit.RedisClient = nil // Redis is down
		t.Cleanup(func() { redisInit.RedisClient = client })
		sends := 0
		was := sendMemoryDigest
		sendMemoryDigest = func(string, string, string) { sends++ }
		t.Cleanup(func() { sendMemoryDigest = was })

		runDigest(ctx, time.Now().AddDate(0, 0, 1)) // a day whose lock is free
		if sends != 0 {
			t.Errorf("a run without its day lock sent %d digest(s); want none: another instance may be walking too", sends)
		}
	})
}
