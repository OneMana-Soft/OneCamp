//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	schedulerBusiness "github.com/akashc777/OneCamp/business/Scheduler"
	activityDomain "github.com/akashc777/OneCamp/domain/Activity"
	jobDomain "github.com/akashc777/OneCamp/domain/ScheduledJob"
	"github.com/akashc777/OneCamp/helpers"
	jobModel "github.com/akashc777/OneCamp/models/postgres/ScheduledJob"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// linear-45 P2 (MAIN 30 Nov). The Inbox folds one person's mentions in one
// thread into one row; snoozing that row snoozes all of it (N1): one Later
// entry for the row, one due job, and every notice in it back together. A
// snooze that comes back is unread on the server, on every device, until the
// Inbox is looked at again or the notice read (N2). Later's Done list keeps
// the last 30 days of ended snoozes (N5).

// laterEntry is one entry of Later as the app reads it.
type laterEntry struct {
	ID       string     `json:"id"`
	ItemType string     `json:"item_type"`
	ItemID   string     `json:"item_id"`
	Keys     []string   `json:"keys"`
	RemindAt *time.Time `json:"remind_at"`
	DoneAt   *time.Time `json:"done_at"`
}

// snoozeKeys is who snoozing a folded row, by the keys folded into it, until
// `until`: the status and the Later entry answered.
func (p *priorityAPI) snoozeKeys(t *testing.T, who string, until time.Time, keys ...string) (int, laterEntry) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"item_type": "inbox", "keys": keys, "link": "/app/activity",
		"title": "Ben mentioned you 2 times in #launch", "context": "Snoozed from Inbox", "remind_at": until.UTC().Format(time.RFC3339)})
	code, body := p.call(t, who, http.MethodPost, "/later/save", string(b))
	var out struct {
		Data laterEntry `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if code != http.StatusOK {
		t.Logf("%s's POST /later/save of a folded row: %d %s", who, code, body)
	}
	return code, out.Data
}

// later is who's Later list, open or done: its Inbox snoozes, and the open count.
func (p *priorityAPI) later(t *testing.T, who string, done bool) ([]laterEntry, int) {
	t.Helper()
	path := "/later"
	if done {
		path += "?state=done"
	}
	code, body := p.call(t, who, http.MethodGet, path, "")
	var out struct {
		Data struct {
			Items []laterEntry `json:"items"`
			Open  int          `json:"open"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("%s's Later: %d %s", who, code, body)
	}
	return out.Data.Items, out.Data.Open
}

// dueJobs is who's Later jobs whose time has come.
func (p *priorityAPI) dueJobs(t *testing.T, who string) []*jobModel.ScheduledJob {
	t.Helper()
	jobs, err := jobDomain.ListByUser(context.Background(), p.w.people[who], jobModel.JobTypeSavedItem, []string{jobModel.StatusPending}, 25)
	if err != nil {
		t.Fatalf("%s's Later jobs: %v", who, err)
	}
	return slices.DeleteFunc(jobs, func(j *jobModel.ScheduledJob) bool { return j.RunAt.After(time.Now()) })
}

// look is who opening their Inbox (POST /activity/seen): what is in it is read.
func (p *priorityAPI) look(t *testing.T, who string) {
	t.Helper()
	if code, body := p.call(t, who, http.MethodPost, "/activity/seen", "{}"); code < 200 || code > 299 {
		t.Fatalf("%s looks at the Inbox: %d %s", who, code, body)
	}
}

// badgeOn is who's Inbox badge read from another of their devices: a session
// that never had a toast or a local mark, so it shows what the server holds.
func (p *priorityAPI) badgeOn(t *testing.T, who, device string) int {
	t.Helper()
	token, err := helpers.SignSessionToken(p.w.people[who].String(), helpers.TokenTypeAccess, time.Now().Add(10*time.Minute).Unix())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/activity/unread", strings.NewReader(""))
	req.AddCookie(&http.Cookie{Name: "Authorization", Value: token})
	req.AddCookie(&http.Cookie{Name: "DeviceId", Value: device})
	rec := httptest.NewRecorder()
	p.routes.ServeHTTP(rec, req)
	var out struct {
		Data struct {
			Count int `json:"count"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%s's badge on %s: %d %s", who, device, rec.Code, rec.Body.String())
	}
	return out.Data.Count
}

// unreadIn is whether the message post asked of who shows unread in their Inbox.
func (p *priorityAPI) unreadIn(t *testing.T, who, post string) bool {
	t.Helper()
	code, body := p.call(t, who, http.MethodGet, "/activity/unified?notices=1&limit=50", "")
	var feed struct {
		Data struct {
			Activities []struct {
				priorityItem
				Unread bool `json:"unread"`
			} `json:"activities"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &feed) != nil {
		t.Fatalf("%s's feed: %d %s", who, code, body)
	}
	for _, it := range feed.Data.Activities {
		if it.Mention != nil && it.Mention.Post != nil && it.Mention.Post.Uuid == post {
			return it.Unread
		}
	}
	t.Fatalf("the message %s isn't in %s's Inbox", post, who)
	return false
}

// snoozeRows is who's Inbox snoozes as stored: rows, groups, and ended rows.
func (p *priorityAPI) snoozeRows(t *testing.T, who string) (rows, groups, ended int) {
	t.Helper()
	if err := p.w.env.PG.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT group_id), COUNT(*) FILTER (WHERE done_at IS NOT NULL AND remind_at IS NULL)
		FROM saved_items WHERE user_id = $1 AND item_type = 'inbox'`, p.w.people[who]).Scan(&rows, &groups, &ended); err != nil {
		t.Fatalf("%s's snoozes: %v", who, err)
	}
	return
}

func sameKeys(got []string, want ...string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

// twoAsks is ben asking ana twice in one channel: the Inbox folds them into
// one row; their posts and ana's keys for them.
func (p *priorityAPI) twoAsks(t *testing.T, also ...string) (first, second, k1, k2 string) {
	t.Helper()
	ch := p.channel(t, "launch", append([]string{"ana", "ben"}, also...)...)
	mention := "@ana"
	for _, who := range also {
		mention += " @" + who
	}
	asked := append([]string{"ana"}, also...)
	first = p.ask(t, "ben", ch, mention+" could you check the rollback steps?", 40*time.Minute, asked...)
	second = p.ask(t, "ben", ch, mention+" and the release notes too?", 30*time.Minute, asked...)
	feed := p.asks(t, "ana")
	k1, k2 = feed[first].Key, feed[second].Key
	if k1 == "" || k2 == "" || k1 == k2 {
		t.Fatalf("ben's two asks aren't in ana's feed with two keys: %q %q", k1, k2)
	}
	return
}

func TestAFoldedRowSnoozesAsOneEntry(t *testing.T) {
	p := newPriorityAPI(t)
	first, second, k1, k2 := p.twoAsks(t)
	before := p.badge(t, "ana")

	code, entry := p.snoozeKeys(t, "ana", time.Now().Add(time.Hour), k1, k2)
	if code != http.StatusOK || entry.ID == "" {
		t.Fatalf("ana snoozes the folded row of ben's two asks: %d, entry %q; want 200 and one entry", code, entry.ID)
	}
	if !sameKeys(entry.Keys, k1, k2) {
		t.Errorf("the snooze's entry carries keys %v; want both of the row's (%s, %s)", entry.Keys, k1, k2)
	}
	open, count := p.later(t, "ana", false)
	if len(open) != 1 || open[0].ID != entry.ID || !sameKeys(open[0].Keys, k1, k2) {
		t.Errorf("ana's Later lists %d entries (%+v); want ONE, the folded row's, with both keys", len(open), open)
	}
	if count != 1 {
		t.Errorf("ana's Later counts %d open; want 1 for one snoozed row", count)
	}
	feed := p.asks(t, "ana")
	for _, post := range []string{first, second} {
		if _, still := feed[post]; still {
			t.Errorf("ben's ask %s is still in ana's Inbox while the row is snoozed", post)
		}
	}
	if got := p.badge(t, "ana"); got != before-2 {
		t.Errorf("ana's badge reads %d while the row is snoozed; want %d (both of its asks out)", got, before-2)
	}
	if rows, groups, _ := p.snoozeRows(t, "ana"); rows != 2 || groups != 1 {
		t.Errorf("stored %d snoozes in %d groups; want 2 sharing one group", rows, groups)
	}
}

func TestAFoldedSnoozeComesBackTogether(t *testing.T) {
	p := newPriorityAPI(t)
	first, second, k1, k2 := p.twoAsks(t)

	// Snoozed to a time that has just come.
	if code, _ := p.snoozeKeys(t, "ana", time.Now().Add(-30*time.Second), k1, k2); code != http.StatusOK {
		t.Fatalf("ana snoozes the folded row: %d; want 200", code)
	}
	jobs := p.dueJobs(t, "ana")
	if len(jobs) != 1 {
		t.Fatalf("ana's folded snooze has %d due jobs; want ONE (one toast and one push for the row)", len(jobs))
	}
	ctx := context.Background()
	schedulerBusiness.RunClaimed(ctx, jobs[0])
	if rows, _, ended := p.snoozeRows(t, "ana"); rows != 2 || ended != 2 {
		t.Errorf("after the row's due job %d of %d snoozes ended; want both kept and ended", ended, rows)
	}
	feed := p.asks(t, "ana")
	for _, post := range []string{first, second} {
		if _, back := feed[post]; !back {
			t.Errorf("ben's ask %s isn't back in ana's Inbox with the rest of its row", post)
		}
	}
	if open, count := p.later(t, "ana", false); len(open) != 0 || count != 0 {
		t.Errorf("ana's Later still lists %d open (%d counted) after the row came back; want none", len(open), count)
	}
	if done, _ := p.later(t, "ana", true); len(done) != 1 || !sameKeys(done[0].Keys, k1, k2) {
		t.Errorf("ana's Done lists %d entries (%+v); want ONE, the row's, with both keys", len(done), done)
	}
	// The same job again sends nothing and changes nothing.
	var was time.Time
	_ = p.w.env.PG.QueryRow(`SELECT MAX(reminded_at) FROM saved_items WHERE user_id = $1`, p.w.people["ana"]).Scan(&was)
	schedulerBusiness.RunClaimed(ctx, jobs[0])
	var now time.Time
	_ = p.w.env.PG.QueryRow(`SELECT MAX(reminded_at) FROM saved_items WHERE user_id = $1`, p.w.people["ana"]).Scan(&now)
	if !now.Equal(was) {
		t.Errorf("the row's due job ran twice: came back at %v, then at %v", was, now)
	}
}

func TestAReturnedSnoozeIsUnreadOnEverySession(t *testing.T) {
	p := newPriorityAPI(t)
	ch := p.channel(t, "launch", "ana", "ben")
	post := p.ask(t, "ben", ch, "@ana could you check the rollback steps?", 30*time.Minute, "ana")
	key := p.asks(t, "ana")[post].Key
	// ana looks at her Inbox: ben's ask is read.
	p.look(t, "ana")
	if p.unreadIn(t, "ana", post) {
		t.Fatalf("ben's ask is unread after ana looked at her Inbox")
	}
	read := p.badgeOn(t, "ana", "device-2")

	if code, _ := p.snooze(t, "ana", key, time.Now().Add(-30*time.Second)); code != http.StatusOK {
		t.Fatalf("ana snoozes ben's ask: %d; want 200", code)
	}
	for _, j := range p.dueJobs(t, "ana") {
		schedulerBusiness.RunClaimed(context.Background(), j)
	}
	// Back, and unread on the server: her other device, which had no toast,
	// counts it, and her Inbox marks it.
	if got := p.badgeOn(t, "ana", "device-2"); got != read+1 {
		t.Errorf("ana's badge on her second device reads %d once the snooze came back; want %d (it comes back unread)", got, read+1)
	}
	if !p.unreadIn(t, "ana", post) {
		t.Errorf("ben's ask came back read; want unread, as a new arrival")
	}
	// A look at the Inbox after it came back reads it, as any arrival.
	p.look(t, "ana")
	if got := p.badgeOn(t, "ana", "device-2"); got != read {
		t.Errorf("ana's badge reads %d after she looked at her Inbox; want %d", got, read)
	}
}

func TestLaterDoneKeepsThirtyDaysOfSnoozes(t *testing.T) {
	p := newPriorityAPI(t)
	ana := p.w.people["ana"]
	ended := func(itemType, itemID string, daysAgo int) {
		t.Helper()
		if _, err := p.w.env.PG.Exec(`INSERT INTO saved_items (id, user_id, item_type, item_id, link, title, done_at, created_at)
			VALUES ($1, $2, $3, $4, '/app/activity', 'Ended', NOW() - make_interval(days => $5::int), NOW() - make_interval(days => $5::int))`,
			uuid.New(), ana, itemType, itemID, daysAgo); err != nil {
			t.Fatal(err)
		}
	}
	ended("inbox", "MENTION|id|0x31", 31)
	ended("inbox", "MENTION|id|0x29", 29)
	ended("task", "task-40", 40)

	done, _ := p.later(t, "ana", true)
	var got []string
	for _, e := range done {
		got = append(got, e.ItemID)
	}
	if !sameKeys(got, "MENTION|id|0x29", "task-40") {
		t.Errorf("ana's Done lists %v; want the snooze ended 29 days ago and the task, not the snooze ended 31 days ago", got)
	}
}

func TestASnoozeNeverTouchesAnothersKeys(t *testing.T) {
	p := newPriorityAPI(t)
	first, _, k1, k2 := p.twoAsks(t, "cy")
	c1 := p.asks(t, "cy")[first].Key
	// cy holds two snoozes: her own ask, and ana's key (a key is an opaque
	// string; it only ever matches inside its own person's feed).
	cyIDs := []string{}
	for _, k := range []string{c1, k1} {
		code, id := p.snooze(t, "cy", k, time.Now().Add(2*time.Hour))
		if code != http.StatusOK {
			t.Fatalf("cy snoozes %s: %d", k, code)
		}
		cyIDs = append(cyIDs, id)
	}

	code, entry := p.snoozeKeys(t, "ana", time.Now().Add(time.Hour), k1, k2)
	if code != http.StatusOK || entry.ID == "" {
		t.Fatalf("ana snoozes her folded row: %d; want 200", code)
	}
	cyRows := func() string {
		var s string
		if err := p.w.env.PG.QueryRow(`SELECT string_agg(item_id || ' ' || COALESCE(remind_at::text, '-') || ' ' || COALESCE(reminded_at::text, '-')
			|| ' ' || COALESCE(done_at::text, '-') || ' ' || COALESCE(group_id::text, '-'), ', ' ORDER BY item_id)
			FROM saved_items WHERE user_id = $1`, p.w.people["cy"]).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	was := cyRows()

	// ana's own entry: moved, come back, removed.
	b, _ := json.Marshal(map[string]any{"id": entry.ID, "remind_at": time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)})
	if code, body := p.call(t, "ana", http.MethodPost, "/later/update", string(b)); code != http.StatusOK {
		t.Fatalf("ana moves her snooze to now: %d %s", code, body)
	}
	for _, j := range p.dueJobs(t, "ana") {
		schedulerBusiness.RunClaimed(context.Background(), j)
	}
	if code, body := p.call(t, "ana", http.MethodPost, "/later/delete", `{"id":"`+entry.ID+`"}`); code != http.StatusOK {
		t.Fatalf("ana removes her snooze: %d %s", code, body)
	}
	// cy's entries, named by ana: not found, nothing changed.
	for _, id := range cyIDs {
		b, _ := json.Marshal(map[string]any{"id": id, "remind_at": time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)})
		if code, _ := p.call(t, "ana", http.MethodPost, "/later/update", string(b)); code != http.StatusNotFound {
			t.Errorf("ana moving cy's snooze %s answered %d; want 404", id, code)
		}
		if code, _ := p.call(t, "ana", http.MethodPost, "/later/delete", `{"id":"`+id+`"}`); code != http.StatusNotFound {
			t.Errorf("ana removing cy's snooze %s answered %d; want 404", id, code)
		}
	}
	// A due job under ana's name that names cy's snooze and its group.
	var group string
	var remind time.Time
	if err := p.w.env.PG.QueryRow(`SELECT COALESCE(group_id, id)::text, remind_at FROM saved_items WHERE id = $1`, cyIDs[1]).Scan(&group, &remind); err != nil {
		t.Fatal(err)
	}
	payload := fmt.Sprintf(`{"id":%q,"remind_at":%q,"group":%q}`, cyIDs[1], remind.UTC().Format(time.RFC3339Nano), group)
	if _, err := schedulerBusiness.Enqueue(context.Background(), schedulerBusiness.EnqueueInput{JobType: jobModel.JobTypeSavedItem,
		UserUUID: p.w.people["ana"], PayloadJSON: payload, RunAt: time.Now().Add(-time.Second), MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	for _, j := range p.dueJobs(t, "ana") {
		schedulerBusiness.RunClaimed(context.Background(), j)
	}
	if now := cyRows(); now != was {
		t.Errorf("ana's snoozing changed cy's:\n was %s\n now %s", was, now)
	}
	if _, back := p.asks(t, "cy")[first]; back {
		t.Errorf("cy's snoozed ask came back into her Inbox through ana's snoozing")
	}
}

// Migration 627 down, up, up again, down, up, with a folded row's snoozes
// stored (postgres:12-alpine): the rows are kept through every step; with the
// column gone, the statements the binary before it (P1, aa6e8a15d) runs on
// Later work: its column list, its save, its end of a snooze. Up again, every
// row is its own group until it is snoozed again.
func TestSavedItemsGroupMigrationUpDownUp(t *testing.T) {
	pg := integration.SetupEnv(t).PG
	user, group := uuid.New(), uuid.New()
	for _, k := range []string{"MENTION|id|0xa1", "MENTION|id|0xa2"} {
		if _, err := pg.Exec(`INSERT INTO saved_items (id, user_id, item_type, item_id, link, title, remind_at, group_id)
			VALUES ($1, $2, 'inbox', $3, '/app/activity', 'Folded row', NOW() + interval '1 hour', $4)`, uuid.New(), user, k, group); err != nil {
			t.Fatal(err)
		}
	}
	// has reports whether 627's column and its index of returned snoozes are
	// there: both or neither.
	has := func() bool {
		var column, index bool
		if err := pg.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'saved_items' AND column_name = 'group_id'),
			EXISTS (SELECT 1 FROM pg_indexes WHERE tablename = 'saved_items' AND indexname = 'saved_items_returned_idx')`).Scan(&column, &index); err != nil {
			t.Fatal(err)
		}
		if column != index {
			t.Fatalf("saved_items.group_id exists %v, saved_items_returned_idx exists %v; want both or neither", column, index)
		}
		return column
	}
	kept := func() int {
		var n int
		if err := pg.QueryRow(`SELECT COUNT(*) FROM saved_items WHERE user_id = $1`, user).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if !has() {
		t.Fatalf("saved_items.group_id and saved_items_returned_idx missing after every migration on a blank DB")
	}
	for i, dir := range []string{"down", "up", "up", "down"} {
		if _, err := pg.Exec(migrationSQL(t, "saved_items_group", dir)); err != nil {
			t.Fatalf("step %d %s: %v", i, dir, err)
		}
		if has() != (dir == "up") {
			t.Fatalf("step %d %s: group_id and its index exist %v", i, dir, !(dir == "up"))
		}
		if n := kept(); n != 2 {
			t.Fatalf("step %d %s: %d of the row's 2 snoozes kept", i, dir, n)
		}
	}
	const p1Columns = `id, user_id, item_type, item_id, link, title, context, remind_at, reminded_at, done_at, created_at, updated_at`
	var listed int
	if err := pg.QueryRow(`SELECT COUNT(*) FROM (SELECT `+p1Columns+` FROM saved_items WHERE user_id = $1 AND done_at IS NULL) l`, user).Scan(&listed); err != nil || listed != 2 {
		t.Errorf("P1's Later on the downed table: %d listed (%v); want the row's 2 snoozes, one entry each", listed, err)
	}
	if _, err := pg.Exec(`INSERT INTO saved_items (id, user_id, item_type, item_id, link, title, context, remind_at)
		VALUES ($1, $2, 'inbox', 'MENTION|id|0xa1', '/app/activity', 'Again', '', NOW() + interval '2 hours')
		ON CONFLICT (user_id, item_type, item_id) DO UPDATE SET link = EXCLUDED.link, title = EXCLUDED.title, context = EXCLUDED.context,
			remind_at = EXCLUDED.remind_at, reminded_at = NULL, done_at = NULL, updated_at = NOW()
		RETURNING `+p1Columns, uuid.New(), user); err != nil {
		t.Errorf("P1's snooze on the downed table: %v", err)
	}
	if _, err := pg.Exec(`UPDATE saved_items SET done_at = NOW(), remind_at = NULL, updated_at = NOW()
		WHERE user_id = $1 AND item_id = 'MENTION|id|0xa2' RETURNING `+p1Columns, user); err != nil {
		t.Errorf("P1's end of a snooze on the downed table: %v", err)
	}
	if _, err := pg.Exec(migrationSQL(t, "saved_items_group", "up")); err != nil || !has() {
		t.Fatalf("up after down: %v (group_id exists %v)", err, has())
	}
	var alone int
	if err := pg.QueryRow(`SELECT COUNT(*) FROM saved_items WHERE user_id = $1 AND group_id IS NULL`, user).Scan(&alone); err != nil || alone != 2 {
		t.Errorf("after down and up, %d of the 2 snoozes are their own group (%v); want both", alone, err)
	}
}

// feedNotice is who's one Inbox notice as the app reads it.
type feedNotice struct {
	ActivityType string `json:"activity_type"`
	Key          string `json:"key"`
	Unread       bool   `json:"unread"`
}

// noticeIn is who's only notice in their Inbox feed.
func (p *priorityAPI) noticeIn(t *testing.T, who string) feedNotice {
	t.Helper()
	out := p.noticesIn(t, who)
	if len(out) != 1 {
		t.Fatalf("%s's feed has %d notices; want 1 (%+v)", who, len(out), out)
	}
	return out[0]
}

// noticesIn is who's notices in their Inbox feed, as the app reads them.
func (p *priorityAPI) noticesIn(t *testing.T, who string) []feedNotice {
	t.Helper()
	code, body := p.call(t, who, http.MethodGet, "/activity/unified?notices=1&limit=50", "")
	var feed struct {
		Data struct {
			Activities []feedNotice `json:"activities"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &feed) != nil {
		t.Fatalf("%s's feed: %d %s", who, code, body)
	}
	var out []feedNotice
	for _, it := range feed.Data.Activities {
		if it.ActivityType == "NOTICE" {
			out = append(out, it)
		}
	}
	return out
}

// aNoticeComesBack is ana's doc notice (read before the snooze when
// readBefore) looked at, snoozed and come back at its time: the doc it is
// about, and ana's badge before the snooze.
func aNoticeComesBack(t *testing.T, p *priorityAPI, readBefore bool) (doc string, before int) {
	t.Helper()
	ana := p.w.people["ana"]
	doc = uuid.NewString()
	readAt := any(nil)
	if readBefore {
		readAt = time.Now().Add(-20 * time.Minute)
	}
	if _, err := p.w.env.PG.Exec(`INSERT INTO resource_notices (id, user_uuid, kind, resource_kind, resource_uuid, reason, dedup_key, created_at, read_at)
		VALUES ($1, $2, 'doc.shared', 'doc', $3, 'subject', $4, NOW() - interval '30 minutes', $5)`,
		uuid.New(), ana, doc, uuid.NewString(), readAt); err != nil {
		t.Fatal(err)
	}
	p.look(t, "ana")
	n := p.noticeIn(t, "ana")
	if n.Unread || n.Key == "" {
		t.Fatalf("the notice before the snooze: %+v; want read, with a key", n)
	}
	before = p.badgeOn(t, "ana", "device-2")
	if code, _ := p.snooze(t, "ana", n.Key, time.Now().Add(-30*time.Second)); code != http.StatusOK {
		t.Fatalf("ana snoozes the notice: %d", code)
	}
	for _, j := range p.dueJobs(t, "ana") {
		schedulerBusiness.RunClaimed(context.Background(), j)
	}
	return doc, before
}

// backUnread checks a notice that came back is unread in ana's Inbox and
// counted by her badge on another device (N2; the badge counts what the
// Inbox marks).
func backUnread(t *testing.T, p *priorityAPI, before int) {
	t.Helper()
	if !p.noticeIn(t, "ana").Unread {
		t.Errorf("the notice came back read in the Inbox; want unread (N2)")
	}
	if got := p.badgeOn(t, "ana", "device-2"); got != before+1 {
		t.Errorf("ana's badge reads %d once the notice came back; want %d, as the Inbox marks it unread", got, before+1)
	}
}

func TestAnUnreadNoticeThatComesBackRaisesTheBadge(t *testing.T) {
	p := newPriorityAPI(t)
	_, before := aNoticeComesBack(t, p, false)
	backUnread(t, p, before)
}

func TestAReadNoticeThatComesBackRaisesTheBadge(t *testing.T) {
	p := newPriorityAPI(t)
	_, before := aNoticeComesBack(t, p, true)
	backUnread(t, p, before)
}

// Opening the doc after the notice came back reads it again: its dot clears
// in the Inbox and on the badge, as opening it did before the snooze.
func TestAReturnedNoticeIsReadWhenItsDocOpensAgain(t *testing.T) {
	p := newPriorityAPI(t)
	doc, before := aNoticeComesBack(t, p, true)
	if _, err := activityDomain.ReadNotices(context.Background(), p.w.people["ana"], "doc", doc, time.Now()); err != nil {
		t.Fatal(err)
	}
	if p.noticeIn(t, "ana").Unread {
		t.Errorf("the notice is still unread after ana opened its doc again; want read")
	}
	if got := p.badgeOn(t, "ana", "device-2"); got != before {
		t.Errorf("ana's badge reads %d after she opened the doc again; want %d", got, before)
	}
}

// A job queued before 627 went down and up again names a group that no
// longer exists: its entry still comes back at its time.
func TestASnoozeWhoseGroupIsGoneStillComesBack(t *testing.T) {
	p := newPriorityAPI(t)
	ch := p.channel(t, "launch", "ana", "ben")
	post := p.ask(t, "ben", ch, "@ana could you check the rollback steps?", 30*time.Minute, "ana")
	key := p.asks(t, "ana")[post].Key
	code, entry := p.snoozeKeys(t, "ana", time.Now().Add(-30*time.Second), key)
	if code != http.StatusOK {
		t.Fatalf("ana snoozes ben's ask: %d; want 200", code)
	}
	if _, err := p.w.env.PG.Exec(`UPDATE saved_items SET group_id = NULL WHERE user_id = $1`, p.w.people["ana"]); err != nil {
		t.Fatal(err)
	}
	for _, j := range p.dueJobs(t, "ana") {
		schedulerBusiness.RunClaimed(context.Background(), j)
	}
	var back bool
	if err := p.w.env.PG.QueryRow(`SELECT done_at IS NOT NULL AND reminded_at IS NOT NULL FROM saved_items WHERE id = $1`, entry.ID).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if !back {
		t.Errorf("the entry whose group is gone didn't come back at its time; want it ended and returned")
	}
	if !p.unreadIn(t, "ana", post) {
		t.Errorf("ben's ask isn't back unread in ana's Inbox")
	}
}

// docNotice is a doc notice of who's from 30 minutes ago, read 20 minutes
// ago when read: its feed key and its doc.
func (p *priorityAPI) docNotice(t *testing.T, who string, read bool) (key, doc string) {
	t.Helper()
	id, doc := uuid.New(), uuid.NewString()
	readAt := any(nil)
	if read {
		readAt = time.Now().Add(-20 * time.Minute)
	}
	if _, err := p.w.env.PG.Exec(`INSERT INTO resource_notices (id, user_uuid, kind, resource_kind, resource_uuid, reason, dedup_key, created_at, read_at)
		VALUES ($1, $2, 'doc.shared', 'doc', $3, 'subject', $4, NOW() - interval '30 minutes', $5)`,
		id, p.w.people[who], doc, uuid.NewString(), readAt); err != nil {
		t.Fatal(err)
	}
	return "NOTICE|id|" + id.String(), doc
}

// laterSeen is what who sees of their snoozes and notices: Later's open and
// due counts, the badge on another device, each Inbox notice's key and dot,
// and each of their notices' read marks.
func (p *priorityAPI) laterSeen(t *testing.T, who string) string {
	t.Helper()
	code, body := p.call(t, who, http.MethodGet, "/later", "")
	var later struct {
		Data struct {
			Open int `json:"open"`
			Due  int `json:"due"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &later) != nil {
		t.Fatalf("%s's Later: %d %s", who, code, body)
	}
	var dots []string
	for _, n := range p.noticesIn(t, who) {
		dots = append(dots, fmt.Sprintf("%s unread=%v", n.Key, n.Unread))
	}
	slices.Sort(dots)
	var marks string
	if err := p.w.env.PG.QueryRow(`SELECT string_agg('NOTICE|id|' || id || ' read=' || (read_at IS NOT NULL), ', ' ORDER BY id)
		FROM resource_notices WHERE user_uuid = $1`, p.w.people[who]).Scan(&marks); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("later open=%d due=%d; badge %d; inbox %s; marks %s",
		later.Data.Open, later.Data.Due, p.badgeOn(t, who, "device-2"), strings.Join(dots, ", "), marks)
}

// comesBack is who's Later entry moved to now and its due job run: the
// snooze comes back at its time.
func (p *priorityAPI) comesBack(t *testing.T, who string, entry laterEntry) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"id": entry.ID, "remind_at": time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)})
	if code, body := p.call(t, who, http.MethodPost, "/later/update", string(b)); code != http.StatusOK {
		t.Fatalf("%s moves her snooze to now: %d %s", who, code, body)
	}
	for _, j := range p.dueJobs(t, who) {
		schedulerBusiness.RunClaimed(context.Background(), j)
	}
}

// Two people snooze the same notice keys (a key is an opaque string; a
// comment's is the same in every follower's feed). Each one's snooze, its
// save and its comeback leave the other's Later counts, badge, Inbox dots and
// read marks as they were: Counts, SnoozeMarks, ReturnedMarks and the read
// mark's reset are each the person's own.
func TestASnoozeOfTheSameKeysLeavesTheOtherPersonAlone(t *testing.T) {
	p := newPriorityAPI(t)
	a1, _ := p.docNotice(t, "ana", false)
	a2, _ := p.docNotice(t, "ana", true)
	c1, _ := p.docNotice(t, "cy", false)
	c2, docC2 := p.docNotice(t, "cy", true)
	keys := []string{a1, a2, c1, c2}
	p.look(t, "ana")
	p.look(t, "cy")
	ana := p.laterSeen(t, "ana")
	if !strings.Contains(ana, a1+" unread=false") || !strings.Contains(ana, a2+" unread=false") {
		t.Fatalf("ana before: %s; want both her notices in her Inbox, read", ana)
	}

	code, cyEntry := p.snoozeKeys(t, "cy", time.Now().Add(2*time.Hour), keys...)
	if code != http.StatusOK || cyEntry.ID == "" {
		t.Fatalf("cy snoozes the keys: %d; want 200", code)
	}
	if now := p.laterSeen(t, "ana"); now != ana {
		t.Errorf("cy's snooze changed ana's:\n was %s\n now %s", ana, now)
	}
	p.comesBack(t, "cy", cyEntry)
	if cy := p.laterSeen(t, "cy"); !strings.Contains(cy, c2+" unread=true") {
		t.Fatalf("cy after her snooze came back: %s; want her read notice back unread", cy)
	}
	if now := p.laterSeen(t, "ana"); now != ana {
		t.Errorf("cy's snooze coming back changed ana's:\n was %s\n now %s", ana, now)
	}

	if _, err := activityDomain.ReadNotices(context.Background(), p.w.people["cy"], "doc", docC2, time.Now()); err != nil {
		t.Fatal(err)
	}
	p.look(t, "cy")
	cy := p.laterSeen(t, "cy")
	code, anaEntry := p.snoozeKeys(t, "ana", time.Now().Add(2*time.Hour), keys...)
	if code != http.StatusOK || anaEntry.ID == "" {
		t.Fatalf("ana snoozes the same keys: %d; want 200", code)
	}
	if now := p.laterSeen(t, "cy"); now != cy {
		t.Errorf("ana's snooze changed cy's:\n was %s\n now %s", cy, now)
	}
	p.comesBack(t, "ana", anaEntry)
	if now := p.laterSeen(t, "ana"); !strings.Contains(now, a2+" unread=true") {
		t.Fatalf("ana after her snooze came back: %s; want her read notice back unread", now)
	}
	if now := p.laterSeen(t, "cy"); now != cy {
		t.Errorf("ana's snooze coming back changed cy's:\n was %s\n now %s", cy, now)
	}
}
