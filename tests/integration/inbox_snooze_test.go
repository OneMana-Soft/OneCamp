//go:build integration
// +build integration

package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	schedulerBusiness "github.com/akashc777/OneCamp/business/Scheduler"
	jobDomain "github.com/akashc777/OneCamp/domain/ScheduledJob"
	jobModel "github.com/akashc777/OneCamp/models/postgres/ScheduledJob"
)

// linear-45 #1: H snoozes a notice. A snooze is the notice's own Later entry
// (POST /later/save, item_type "inbox", item_id the key the feed sends with
// it, remind_at when it comes back): the notice leaves its person's Inbox and
// badge while that time is ahead, nobody else's, and is back in its place when
// it comes. Later's due job tells them and ends the snooze; removing it from
// Later ends it at once. Every end is soft: the entry is kept, done.

// snooze is who snoozing the item of key until `until`; it answers the
// status and the Later entry's id.
func (p *priorityAPI) snooze(t *testing.T, who, key string, until time.Time) (int, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"item_type": "inbox", "item_id": key, "link": "/app/activity",
		"title": "Ben asked about the rollback steps", "context": "Snoozed from Inbox", "remind_at": until.UTC().Format(time.RFC3339)})
	code, body := p.call(t, who, http.MethodPost, "/later/save", string(b))
	var out struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	if code != http.StatusOK {
		t.Logf("%s's POST /later/save of an inbox snooze: %d %s", who, code, body)
	}
	return code, out.Data.ID
}

// badge is who's Inbox badge, as GET /activity/unread answers it.
func (p *priorityAPI) badge(t *testing.T, who string) int {
	t.Helper()
	code, body := p.call(t, who, http.MethodGet, "/activity/unread", "")
	var out struct {
		Data struct {
			Count int `json:"count"`
		} `json:"data"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("%s's badge: %d %s", who, code, body)
	}
	return out.Data.Count
}

// snoozeRow is the entry's row as stored: whether it is still there, and done.
func (p *priorityAPI) snoozeRow(t *testing.T, id string) (kept, done bool) {
	t.Helper()
	err := p.w.env.PG.QueryRow(`SELECT done_at IS NOT NULL FROM saved_items WHERE id = $1`, id).Scan(&done)
	return err == nil, done
}

func TestASnoozedNoticeLeavesTheInboxUntilItsTime(t *testing.T) {
	p := newPriorityAPI(t)
	ch := p.channel(t, "launch", "ana", "ben", "cy")
	post := p.ask(t, "ben", ch, "@ana @cy could you check the rollback steps before Thursday?", 30*time.Minute, "ana", "cy")
	item, listed := p.asks(t, "ana")[post]
	if !listed || item.Key == "" {
		t.Fatalf("ben's ask isn't in ana's feed with a key: %+v", item)
	}
	before := p.badge(t, "ana")
	if before < 1 {
		t.Fatalf("ana's badge reads %d before the snooze; want ben's ask counted", before)
	}

	code, id := p.snooze(t, "ana", item.Key, time.Now().Add(time.Hour))
	if code != http.StatusOK || id == "" {
		t.Fatalf("ana snoozes ben's ask for an hour: %d, entry %q; want 200 and an entry", code, id)
	}
	if _, still := p.asks(t, "ana")[post]; still {
		t.Errorf("ben's ask is still in ana's Inbox while its snooze is an hour ahead")
	}
	if got := p.badge(t, "ana"); got != before-1 {
		t.Errorf("ana's badge reads %d while ben's ask is snoozed; want %d (a snoozed item isn't counted)", got, before-1)
	}
	if _, cys := p.asks(t, "cy")[post]; !cys {
		t.Errorf("ana's snooze took ben's ask out of cy's Inbox; a snooze is only its person's")
	}

	// Its time comes (moved to just now): it is back, in its place.
	b, _ := json.Marshal(map[string]any{"id": id, "remind_at": time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339)})
	if code, body := p.call(t, "ana", http.MethodPost, "/later/update", string(b)); code != http.StatusOK {
		t.Fatalf("ana moves the snooze to now: %d %s", code, body)
	}
	if _, back := p.asks(t, "ana")[post]; !back {
		t.Fatalf("ben's ask isn't back in ana's Inbox once its snooze time came")
	}
	// Later's due job tells her and ends the snooze, softly.
	ctx := context.Background()
	jobs, err := jobDomain.ListByUser(ctx, p.w.people["ana"], jobModel.JobTypeSavedItem, []string{jobModel.StatusPending}, 25)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("no due job for ana's snooze (%v)", err)
	}
	for _, j := range jobs {
		schedulerBusiness.RunClaimed(ctx, j)
	}
	if kept, done := p.snoozeRow(t, id); !kept || !done {
		t.Errorf("after its due job ana's snooze is kept %v, done %v; want kept and done (the snooze ended, softly)", kept, done)
	}
	if _, back := p.asks(t, "ana")[post]; !back {
		t.Errorf("ben's ask left ana's Inbox again after the due job")
	}
}

func TestRemovingASnoozeFromLaterEndsItSoftly(t *testing.T) {
	p := newPriorityAPI(t)
	ch := p.channel(t, "launch", "ana", "ben")
	post := p.ask(t, "ben", ch, "@ana can you sign off the launch notes?", 20*time.Minute, "ana")
	key := p.asks(t, "ana")[post].Key
	code, id := p.snooze(t, "ana", key, time.Now().Add(24*time.Hour))
	if code != http.StatusOK {
		t.Fatalf("ana snoozes ben's ask until tomorrow: %d; want 200", code)
	}
	if _, still := p.asks(t, "ana")[post]; still {
		t.Fatalf("ben's ask is still in ana's Inbox while snoozed")
	}
	b, _ := json.Marshal(map[string]any{"id": id})
	if code, body := p.call(t, "ana", http.MethodPost, "/later/delete", string(b)); code != http.StatusOK && code != http.StatusNoContent {
		t.Fatalf("ana removes the snooze from Later: %d %s", code, body)
	}
	if _, back := p.asks(t, "ana")[post]; !back {
		t.Errorf("ben's ask isn't back in ana's Inbox once she removed its snooze")
	}
	if kept, done := p.snoozeRow(t, id); !kept || !done {
		t.Errorf("the removed snooze is kept %v, done %v; want kept and done (every delete is soft)", kept, done)
	}
	// Snoozed again: the same entry reopens with its new time.
	if code, again := p.snooze(t, "ana", key, time.Now().Add(time.Hour)); code != http.StatusOK || again != id {
		t.Errorf("ana snoozes it again: %d, entry %q; want 200 and the same entry %q", code, again, id)
	}
	if _, still := p.asks(t, "ana")[post]; still {
		t.Errorf("ben's ask is in ana's Inbox though snoozed again")
	}
}

func TestASnoozeTakesOnlyAnInboxKeyAndATime(t *testing.T) {
	p := newPriorityAPI(t)
	for name, body := range map[string]map[string]any{
		"no time":    {"item_type": "inbox", "item_id": "MENTION|id|0x1", "link": "/app/activity", "title": "x"},
		"not a key":  {"item_type": "inbox", "item_id": "post-1234", "link": "/app/activity", "title": "x", "remind_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
		"a reaction": {"item_type": "inbox", "item_id": "REACTION|id|0x1", "link": "/app/activity", "title": "x", "remind_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
	} {
		b, _ := json.Marshal(body)
		if code, _ := p.call(t, "ana", http.MethodPost, "/later/save", string(b)); code != http.StatusBadRequest {
			t.Errorf("a snooze with %s: %d; want 400", name, code)
		}
	}
}
