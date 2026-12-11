package business

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 9, 28, 9, 0, 0, 0, time.UTC)

func valid() SaveInput {
	return SaveInput{ItemType: "post", ItemID: "b1d0", Link: "/app/channel/abc-123/def-456", Title: "Ship it"}
}

func TestLinksMustStayInsideTheApp(t *testing.T) {
	for _, link := range []string{
		"https://evil.example/app/x",
		"//evil.example/app/x",
		"/app/../admin",
		"/app/channel/x#frag",
		"/app/channel/x?next=https://evil.example",
		"javascript:alert(1)",
		"/api/later",
		"/app/",
		"/app/x y",
	} {
		in := valid()
		in.Link = link
		if in.Validate(now) == nil {
			t.Errorf("link %q was accepted", link)
		}
	}
	for _, link := range []string{
		"/app/channel/abc-123",
		"/app/task/0e6c-11",
		"/app/doc/7f?comment=abc-1",
		"/app/chat/group/abc_def",
	} {
		in := valid()
		in.Link = link
		if err := in.Validate(now); err != nil {
			t.Errorf("link %q refused: %v", link, err)
		}
	}
}

func TestOnlyKnownThingsCanBeSaved(t *testing.T) {
	in := valid()
	in.ItemType = "user"
	if in.Validate(now) == nil {
		t.Fatal("an unknown item type was accepted")
	}
	in = valid()
	in.ItemID = " "
	if in.Validate(now) == nil {
		t.Fatal("an empty item id was accepted")
	}
}

func TestReminderWindow(t *testing.T) {
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	if ValidateRemindAt(nil, now) != nil {
		t.Fatal("no reminder must be fine")
	}
	if ValidateRemindAt(at(-time.Minute), now) != nil {
		t.Fatal("a reminder a minute ago (slow click on 'now') must be fine")
	}
	if ValidateRemindAt(at(-time.Hour), now) == nil {
		t.Fatal("a reminder an hour in the past was accepted")
	}
	if ValidateRemindAt(at(400*24*time.Hour), now) == nil {
		t.Fatal("a reminder more than a year away was accepted")
	}
	if ValidateRemindAt(at(30*24*time.Hour), now) != nil {
		t.Fatal("a reminder next month was refused")
	}
}

func TestTitleIsOneTidyLine(t *testing.T) {
	in := valid()
	in.Title = "  Line one\n\nline   two\t" + strings.Repeat("é", 400)
	if err := in.Validate(now); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(in.Title, "\n\t") || !strings.HasPrefix(in.Title, "Line one line two é") {
		t.Fatalf("title not tidied: %q", in.Title[:30])
	}
	if n := len([]rune(in.Title)); n != maxTitle {
		t.Fatalf("title is %d runes, want %d", n, maxTitle)
	}
	if !strings.HasSuffix(in.Title, "…") {
		t.Fatal("a clipped title should say so")
	}
}

// An Inbox snooze names a feed item by its key and always has a time.
func TestASnoozeNamesAFeedItemAndATime(t *testing.T) {
	at := now.Add(time.Hour)
	for _, c := range []struct {
		id   string
		at   *time.Time
		okay bool
	}{
		{"NOTICE|id|7d0c7d5e-4b7e-4a51-9a9b-1f2d3c4b5a69", &at, true},
		{"MENTION|id|0x1a2b", &at, true},
		{"COMMENT|id|9b1c2d3e-0000-4000-8000-000000000001", &at, true},
		{"MENTION|id|0x1a2b", nil, false},
		{"REACTION|id|0x1a2b", &at, false},
		{"post-1234", &at, false},
		{"NOTICE|id|", &at, false},
		{"NOTICE|id|a\nb", &at, false},
	} {
		in := valid()
		in.ItemType, in.ItemID, in.RemindAt = "inbox", c.id, c.at
		if got := in.Validate(now) == nil; got != c.okay {
			t.Errorf("a snooze of %q at %v: accepted %v; want %v", c.id, c.at, got, c.okay)
		}
	}
}

// linear-45 N1: a folded Inbox row is snoozed whole, by every key the feed
// folded into it ("keys"), as Dismiss takes them: one to twenty, each a key
// the feed makes. P1's one key ("item_id") is a group of one; both at once is
// a mistake. The input is decoded as the app sends it.
func TestASnoozeTakesUpToTwentyKeys(t *testing.T) {
	at := now.Add(time.Hour).Format(time.RFC3339)
	keys := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("MENTION|id|0x%x", 0x100+i)
		}
		return out
	}
	for _, c := range []struct {
		name string
		body map[string]any
		okay bool
		head string
	}{
		{"twenty keys", map[string]any{"keys": keys(20)}, true, "MENTION|id|0x100"},
		{"one key", map[string]any{"keys": keys(1)}, true, "MENTION|id|0x100"},
		{"a key twice", map[string]any{"keys": []string{"NOTICE|id|a1", "NOTICE|id|a1"}}, true, "NOTICE|id|a1"},
		{"P1's one item_id", map[string]any{"item_id": "NOTICE|id|a1"}, true, "NOTICE|id|a1"},
		{"twenty-one keys", map[string]any{"keys": keys(21)}, false, ""},
		{"no keys and no item_id", map[string]any{"keys": []string{}}, false, ""},
		{"a key the feed never makes", map[string]any{"keys": []string{"MENTION|id|0x1", "REACTION|id|0x2"}}, false, ""},
		{"a key longer than an item id", map[string]any{"keys": []string{"NOTICE|id|" + strings.Repeat("a", 130)}}, false, ""},
		{"keys and an item_id", map[string]any{"keys": keys(2), "item_id": "MENTION|id|0x100"}, false, ""},
	} {
		c.body["item_type"], c.body["link"], c.body["title"], c.body["remind_at"] = "inbox", "/app/activity", "Asha mentioned you", at
		raw, _ := json.Marshal(c.body)
		var in SaveInput
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatalf("%s: decode %s: %v", c.name, raw, err)
		}
		err := in.Validate(now)
		if got := err == nil; got != c.okay {
			t.Errorf("%s: accepted %v (%v); want %v", c.name, got, err, c.okay)
			continue
		}
		if c.okay && in.ItemID != c.head {
			t.Errorf("%s: the entry is named %q; want the first key %q", c.name, in.ItemID, c.head)
		}
	}
}

// The other kinds of saved thing name one item: keys are only a snooze's.
func TestOnlyASnoozeTakesKeys(t *testing.T) {
	raw := `{"item_type":"post","item_id":"b1d0","keys":["MENTION|id|0x1"],"link":"/app/channel/abc-123/def-456","title":"Ship it"}`
	var in SaveInput
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		t.Fatal(err)
	}
	if err := in.Validate(now); err == nil {
		t.Errorf("a saved post with keys was accepted; want keys refused on anything but an Inbox snooze")
	}
}

// A group that comes back makes only its notices unread again: noticeIDs
// picks the notices' ids out of the group's feed keys, and nothing else.
func TestOnlyAGroupsNoticesAreMadeUnreadAgain(t *testing.T) {
	const n1, n2 = "6f1c1a52-1f1e-4f0e-9a51-0d1c2b3a4f50", "0b9e2a10-7c3d-4e8f-8a6b-5c4d3e2f1a09"
	ids := noticeIDs([]string{"NOTICE|id|" + n1, "MENTION|id|0x1f", "COMMENT|id|" + n2, "NOTICE|id|not-a-uuid", "NOTICE|id|" + n2})
	var got []string
	for _, id := range ids {
		got = append(got, id.String())
	}
	if strings.Join(got, " ") != n1+" "+n2 {
		t.Errorf("noticeIDs = %v; want the two notices' ids, %s and %s", got, n1, n2)
	}
	if ids := noticeIDs([]string{"MENTION|id|0x1f"}); len(ids) != 0 {
		t.Errorf("noticeIDs of a row with no notice = %v; want none", ids)
	}
}
