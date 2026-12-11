package domain

import (
	"strings"
	"testing"
	"time"
)

func TestTheTabsReadNamesNoTitleAndKeepsToLiveTabs(t *testing.T) {
	for _, kind := range []string{"channel", "group"} {
		q, ok := tabsQuery(kind)
		if !ok {
			t.Fatalf("%s holds tabs", kind)
		}
		for _, want := range []string{"type(ConversationTab)", "NOT has(tab_removed_at)", "orderasc: tab_rank"} {
			if !strings.Contains(q, want) {
				t.Errorf("%s read lacks %q", kind, want)
			}
		}
		for _, title := range []string{"doc_title", "board_title", "project_name", "tab_removed_by"} {
			if strings.Contains(q, title) {
				t.Errorf("%s read asks for %s: the business package decides what a reader sees", kind, title)
			}
		}
	}
	if _, ok := tabsQuery("dm"); ok {
		t.Error("a DM holds no tabs")
	}
	// DQL reads a root's filter after the root's parentheses, and an edge's
	// order before its filter: either the other way is a parse error.
	if q, _ := tabsQuery("group"); !strings.Contains(q, "conv(func: eq(dm_grouping_id, $id)) @filter(type(Dm)) {") ||
		!strings.Contains(q, "dm_tabs (orderasc: tab_rank, orderasc: tab_added_at, first: 20) @filter(type(ConversationTab)") {
		t.Errorf("the group's read is out of shape: %q", q)
	}
	if q, _ := itemQuery(TabDoc); !strings.Contains(q, "item(func: eq(doc_uuid, $item), first: 1) @filter(type(Doc)) {") {
		t.Errorf("the doc's read is out of shape: %q", q)
	}
	for kind, typ := range map[string]string{TabDoc: "type(Doc)", TabBoard: "type(Board)", TabProject: "type(Project)"} {
		if q, ok := itemQuery(kind); !ok || !strings.Contains(q, typ) {
			t.Errorf("%s's item is found by its own type %s: %q", kind, typ, q)
		}
	}
	if _, ok := itemQuery(TabTable); ok {
		t.Error("a table has no node to find")
	}
}

func TestATabNamesItsItem(t *testing.T) {
	node := &tabNode{Doc: "d1", Board: "b1", Project: "p1"}
	for kind, want := range map[string]string{TabDoc: "d1", TabBoard: "b1", TabProject: "p1", TabLink: ""} {
		if got := (Tab{Kind: kind, Node: node}).Item(); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
	if got := (Tab{Kind: TabTable, Target: "t1"}).Item(); got != "t1" {
		t.Errorf("table: %q", got)
	}
	if got := (Tab{Kind: TabDoc}).Item(); got != "" {
		t.Errorf("a doc tab whose node is gone: %q", got)
	}
}

func TestAWriteIsOneSetOnTheConversation(t *testing.T) {
	h := Held{ConvUID: "0x1", IDPred: "dm_grouping_id", ID: "g1", Edge: "dm_tabs", Tabs: []Tab{{UID: "0xa", Rank: 4}, {UID: "0xb", Rank: 2}}}
	at := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	set, made := writeOf(h, Write{Add: &NewTab{Kind: TabTable, Item: "ABC"}, Labels: map[string]string{"0xa": "Plan"},
		Ranks: map[string]int{"0xa": 1}, Remove: []string{"0xb"}, By: "0xme", At: at}, "")
	if made == "" || len(set) != 3 {
		t.Fatalf("made %q, set %v", made, set)
	}
	tabs, _ := set[0][h.Edge].([]map[string]any)
	if set[0]["uid"] != "0x1" || len(tabs) != 1 || tabs[0]["tab_rank"] != 5 || tabs[0]["tab_target"] != "abc" || tabs[0]["tab_uuid"] != made {
		t.Fatalf("the new tab goes last under the conversation: %v", set[0])
	}
	if set[1]["tab_label"] != "Plan" || set[1]["tab_rank"] != 1 {
		t.Fatalf("one node per tab changed: %v", set[1])
	}
	if set[2]["tab_removed_at"] == nil || set[2]["tab_removed_by"] == nil {
		t.Fatalf("a remove stamps who and when: %v", set[2])
	}
	// Every write sets the conversation's own id again on its node: two
	// changes to one conversation's tabs then write one common key, and Dgraph
	// aborts the later one, which runs again on what the other wrote. Two new
	// tabs under the [uid] edge are different keys, so without it both land.
	if set[0]["dm_grouping_id"] != "g1" {
		t.Fatalf("an add sets the conversation's id again: %v", set[0])
	}
	set, _ = writeOf(h, Write{Labels: map[string]string{"0xa": "Plan"}, By: "0xme", At: at}, "")
	if len(set) != 2 || set[0]["uid"] != "0x1" || set[0]["dm_grouping_id"] != "g1" || set[0][h.Edge] != nil || set[1]["tab_label"] != "Plan" {
		t.Fatalf("a rename sets the conversation's id again too: %v", set)
	}
	set, _ = writeOf(h, Write{Add: &NewTab{Kind: TabDoc, Item: "d"}, By: "0xme", At: at}, "0xdoc")
	tabs, _ = set[0][h.Edge].([]map[string]any)
	if n, _ := tabs[0]["tab_node"].(map[string]any); n["uid"] != "0xdoc" || tabs[0]["tab_target"] != nil {
		t.Fatalf("a doc's tab is an edge to its node: %v", tabs[0])
	}
}
