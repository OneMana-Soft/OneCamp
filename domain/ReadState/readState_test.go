package domain

import (
	"regexp"
	"strings"
	"testing"
)

// Both reads of the marks (Marks for the badge and the feed's dots, Sidebar
// for the sidebar, which hands its marks to the badge) carry every kind in
// their one statement: the conversations', the last look, the threads' and
// the Inbox's snoozes.
// Without the threads' part, a reply read in its thread stays unread in the
// Inbox (M6) on the read that lacks it.
func TestBothMarkReadsCarryTheThreadsMarksSinceTheLastLook(t *testing.T) {
	since := regexp.MustCompile(`FROM\s+thread_participants\s+WHERE\s+user_uuid\s*=\s*\$1\s+AND\s+last_read_at\s*>\s*COALESCE\(\(SELECT\s+user_last_seen\s+FROM\s+last_seen_activity\s+WHERE\s+user_id\s*=\s*\$1\),\s*'-infinity'::timestamptz\)`)
	for name, q := range map[string]string{"marksQuery": marksQuery, "sidebarQuery": sidebarQuery} {
		if !since.MatchString(q) {
			t.Errorf("%s doesn't read the threads' marks after the last look:\n%s", name, q)
		}
		if n := strings.Count(q, "UNION ALL") + 1; n != 6 {
			t.Errorf("%s has %d parts; want 6: channels, DMs and groups, the last look, threads, the Inbox's snoozes, the snoozes come back", name, n)
		}
		// The badge gets its marks from either read, so both carry the
		// snoozes the Inbox leaves out (linear-45 #1).
		if !strings.Contains(q, "item_type = 'inbox' AND done_at IS NULL AND remind_at > NOW()") {
			t.Errorf("%s doesn't read the Inbox's open snoozes still ahead:\n%s", name, q)
		}
		// And the snoozes that came back since the last look, which the Inbox
		// counts unread again (linear-45 N2).
		if !strings.Contains(q, "SELECT 'b', item_id, reminded_at") || !strings.Contains(q, "AND reminded_at > COALESCE((SELECT user_last_seen FROM last_seen_activity WHERE user_id = $1)") {
			t.Errorf("%s doesn't read the snoozes come back since the last look:\n%s", name, q)
		}
	}
}

// Every part of either statement reads the asking person's rows only, by $1:
// anyone else's mark in their state would count their items read.
func TestEveryMarkPartIsTheAskersOwn(t *testing.T) {
	own := regexp.MustCompile(`\bWHERE\s+(?:lsc\.)?user_(?:id|uuid)\s*=\s*\$1\b`)
	for name, q := range map[string]string{"marksQuery": marksQuery, "sidebarQuery": sidebarQuery} {
		for _, p := range strings.Split(q, "UNION ALL") {
			if !own.MatchString(p) {
				t.Errorf("a part of %s reads someone other than the asker (no WHERE user_… = $1):%s", name, p)
			}
		}
	}
}
