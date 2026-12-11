package business

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	conversationBusiness "github.com/akashc777/OneCamp/business/Conversation"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	sendBusiness "github.com/akashc777/OneCamp/business/Send"
	domain "github.com/akashc777/OneCamp/domain/Conversation"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
)

var (
	channel = conversationBusiness.Ref{Kind: conversationBusiness.KindChannel, ID: "c1"}
	group   = conversationBusiness.Ref{Kind: conversationBusiness.KindGroup, ID: "g1"}
)

func level(l accessBusiness.Level) accessBusiness.Decision { return accessBusiness.Decision{Level: l} }

func status(err error) int {
	if rj, ok := sendBusiness.AsRejection(err); ok {
		return rj.Status
	}
	return 0
}

func TestWhoMayRenameOrRemoveATab(t *testing.T) {
	archived := level(conversationBusiness.LevelModerate)
	archived.Archived = true
	cases := []struct {
		name  string
		ref   conversationBusiness.Ref
		d     accessBusiness.Decision
		adder string
		want  bool
	}{
		{"the adder", channel, level(conversationBusiness.LevelPost), "me", true},
		{"the adder, any case", channel, level(conversationBusiness.LevelPost), "ME", true},
		{"another member", channel, level(conversationBusiness.LevelPost), "maya", false},
		{"a channel manager", channel, level(conversationBusiness.LevelModerate), "maya", true},
		{"a reader of a public channel, even the adder", channel, level(conversationBusiness.LevelRead), "me", false},
		{"an announcement member", channel, level(conversationBusiness.LevelReply), "maya", false},
		{"in an archived channel, even a manager", channel, archived, "me", false},
		{"a group's people are its admins", group, level(conversationBusiness.LevelPost), "maya", true},
		{"no adder known", channel, level(conversationBusiness.LevelPost), "", false},
	}
	for _, c := range cases {
		if got := mayChange(c.ref, c.d, c.adder, "me"); got != c.want {
			t.Errorf("%s: mayChange = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestATabToAddIsChecked(t *testing.T) {
	item := "8f9d6a4e-3c1b-4d2a-9e8f-7a6b5c4d3e2f"
	for _, bad := range []AddInput{
		{Kind: "task", Item: item},
		{Kind: "doc", Item: "not-a-uuid"},
		{Kind: "link", URL: "javascript:alert(1)"},
		{Kind: "link", URL: "ftp://example.com/x"},
		{Kind: "link", URL: "https://example.com/" + strings.Repeat("a", MaxURL)},
		{Kind: "doc", Item: item, Label: strings.Repeat("é", MaxLabel+1)},
	} {
		if _, err := checkAdd(bad); status(err) != http.StatusBadRequest {
			t.Errorf("%+v: %v, want a 400 in words", bad, err)
		}
	}
	got, err := checkAdd(AddInput{Kind: "doc", Item: strings.ToUpper(item), Label: "  Launch   plan "})
	if err != nil || got.Item != item || got.Label != "Launch plan" {
		t.Errorf("a doc: %+v %v", got, err)
	}
	got, err = checkAdd(AddInput{Kind: "link", URL: " https://figma.com/file/x ", Label: "Mocks"})
	if err != nil || got.URL != "https://figma.com/file/x" || got.Item != "" {
		t.Errorf("a link: %+v %v", got, err)
	}
}

func held(n int) domain.Held {
	h := domain.Held{ConvUID: "0x1", Edge: "ch_tabs"}
	for i := 0; i < n; i++ {
		h.Tabs = append(h.Tabs, domain.Tab{UID: "0x" + string(rune('a'+i)), UUID: "t" + string(rune('a'+i)), Kind: domain.TabLink, URL: "https://x/" + string(rune('a'+i)), Rank: i + 1})
	}
	return h
}

func TestAddingHoldsTheCapAndAddsAnItemOnce(t *testing.T) {
	at := time.Unix(0, 0)
	w, err := decideAdd(held(Max-1), domain.NewTab{Kind: domain.TabLink, URL: "https://new"}, "0xme", at)
	if err != nil || w.Add == nil || w.By != "0xme" {
		t.Fatalf("below the cap: %+v %v", w, err)
	}
	if _, err := decideAdd(held(Max), domain.NewTab{Kind: domain.TabLink, URL: "https://new"}, "0xme", at); status(err) != http.StatusConflict || !strings.Contains(err.Error(), "20 tabs") {
		t.Fatalf("at the cap: %v, want a 409 naming 20", err)
	}
	w, err = decideAdd(held(Max), domain.NewTab{Kind: domain.TabLink, URL: "https://x/a"}, "0xme", at)
	if err != nil || w.Add != nil {
		t.Fatalf("a link it holds again changes nothing, even at the cap: %+v %v", w, err)
	}
}

func TestReorderingRanksTheNamedFirstAndRefusesStrangers(t *testing.T) {
	h := held(3) // ta, tb, tc
	w, err := decideOrder(h, []string{"tc", "ta"}, "0xme", time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	// tc 1, ta 2, tb 3: ta was 1, tb was 2, tc was 3; only the changed are written.
	want := map[string]int{"0xc": 1, "0xa": 2, "0xb": 3}
	if len(w.Ranks) != 3 || w.Ranks["0xc"] != want["0xc"] || w.Ranks["0xa"] != want["0xa"] || w.Ranks["0xb"] != want["0xb"] {
		t.Fatalf("ranks %v, want %v", w.Ranks, want)
	}
	if w, _ := decideOrder(h, []string{"ta", "tb", "tc"}, "0xme", time.Unix(0, 0)); len(w.Ranks) != 0 {
		t.Fatalf("the same order writes nothing: %v", w.Ranks)
	}
	if _, err := decideOrder(h, []string{"tz"}, "0xme", time.Unix(0, 0)); status(err) != http.StatusNotFound {
		t.Fatalf("a tab it doesn't hold: %v", err)
	}
}

func TestATabShowsItsItemOnlyToWhoMayOpenIt(t *testing.T) {
	doc := domain.Tab{UUID: "t1", Kind: domain.TabTable, Target: "B1", Label: "Pay bands"}
	open := shown(doc, entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessOK, Title: "Salaries"}, true)
	if open.Locked || open.Title != "Pay bands" || open.Item != "b1" {
		t.Errorf("open: %+v", open)
	}
	for _, e := range []entityLinkBusiness.Entity{{Access: entityLinkBusiness.AccessNone}, {}} {
		locked := shown(doc, e, false)
		if !locked.Locked || locked.Title != "" || locked.Label != "" {
			t.Errorf("locked tab says %+v: no title and no name", locked)
		}
	}
	gone := shown(doc, entityLinkBusiness.Entity{Access: entityLinkBusiness.AccessGone}, true)
	if !gone.Gone || gone.Title != "" || gone.Label != "" {
		t.Errorf("gone: %+v", gone)
	}
	link := shown(domain.Tab{UUID: "t2", Kind: domain.TabLink, URL: "https://www.figma.com/f"}, entityLinkBusiness.Entity{}, false)
	if link.Locked || link.Title != "figma.com" || link.URL == "" {
		t.Errorf("a link is everyone's: %+v", link)
	}
}

func TestFindingATabKeepsToItsConversation(t *testing.T) {
	if _, err := findTab(held(2), "TB"); err != nil {
		t.Fatalf("its own tab: %v", err)
	}
	if _, err := findTab(held(2), "elsewhere"); status(err) != http.StatusNotFound {
		t.Fatalf("another conversation's tab: %v", err)
	}
	_, err := owned(held(2), channel, level(conversationBusiness.LevelPost), "ta", "me")
	if status(err) != http.StatusForbidden {
		t.Fatalf("someone else's tab, as a member: %v", err)
	}
	if errors.Is(err, conversationBusiness.ErrNotFound) {
		t.Fatal("refused in words, not as missing")
	}
}

func TestAnArchivedChannelsTabsAreRefusedInItsOwnWords(t *testing.T) {
	archived := level(conversationBusiness.LevelModerate)
	archived.Archived = true
	h := held(1)
	h.Tabs[0].AddedBy = &struct {
		UID  string `json:"uid"`
		UUID string `json:"user_uuid"`
	}{UID: "0xme", UUID: "me"}
	// Even the adder, even a manager: the channel is archived, not theirs to
	// change, and the refusal says so (as adding does).
	_, err := owned(h, channel, archived, "ta", "me")
	if status(err) != http.StatusForbidden || !strings.Contains(err.Error(), "This channel is archived") {
		t.Fatalf("rename or remove in an archived channel: %v", err)
	}
	if err := cantAdd(channel, archived); !strings.Contains(err.Error(), "This channel is archived") {
		t.Fatalf("add in an archived channel: %v", err)
	}
}

// stubWorld stands in for the graph and the access rule: me (who added the
// one link tab) is a channel's manager; it counts the access decisions.
func stubWorld(t *testing.T) (who *userModels.UserInfo, decided *int) {
	t.Helper()
	was := struct {
		resolve   func(context.Context, *userModels.UserInfo, conversationBusiness.Ref) (accessBusiness.Decision, error)
		readHeld  func(context.Context, string, string) (domain.Held, error)
		change    func(context.Context, string, string, *domain.NewTab, func(domain.Held) (domain.Write, error)) (string, error)
		writeLine func(context.Context, conversationBusiness.Ref, *dgraphStruct.DgraphUser, conversationBusiness.Line, string) (string, error)
	}{resolve, readHeld, change, writeLine}
	t.Cleanup(func() { resolve, readHeld, change, writeLine = was.resolve, was.readHeld, was.change, was.writeLine })
	n := 0
	h := held(1)
	h.Tabs[0].AddedBy = &struct {
		UID  string `json:"uid"`
		UUID string `json:"user_uuid"`
	}{UID: "0xme", UUID: "me"}
	resolve = func(context.Context, *userModels.UserInfo, conversationBusiness.Ref) (accessBusiness.Decision, error) {
		n++
		return level(conversationBusiness.LevelModerate), nil
	}
	readHeld = func(context.Context, string, string) (domain.Held, error) { return h, nil }
	change = func(_ context.Context, _, _ string, _ *domain.NewTab, decide func(domain.Held) (domain.Write, error)) (string, error) {
		w, err := decide(h)
		if err != nil || w.Add == nil {
			return "", err
		}
		return "tnew", nil
	}
	writeLine = func(context.Context, conversationBusiness.Ref, *dgraphStruct.DgraphUser, conversationBusiness.Line, string) (string, error) {
		return "", nil
	}
	return &userModels.UserInfo{UserDgraphInfo: dgraphStruct.DgraphUser{Uid: "0xme", Uuid: "me"}}, &n
}

func TestAWriteDecidesAccessOnce(t *testing.T) {
	who, decided := stubWorld(t)
	writes := map[string]func() (Tabs, error){
		"add": func() (Tabs, error) {
			return Add(t.Context(), who, channel, AddInput{Kind: domain.TabLink, URL: "https://example.com/new"})
		},
		"rename":  func() (Tabs, error) { return Rename(t.Context(), who, channel, "ta", "Plan") },
		"remove":  func() (Tabs, error) { return Remove(t.Context(), who, channel, "ta") },
		"reorder": func() (Tabs, error) { return Reorder(t.Context(), who, channel, []string{"ta"}) },
	}
	for name, write := range writes {
		*decided = 0
		got, err := write()
		if err != nil || len(got.Tabs) != 1 || !got.CanAdd || !got.Tabs[0].CanChange {
			t.Fatalf("%s: %+v %v", name, got, err)
		}
		// The answer's tabs are seen by the decision the write was made on,
		// not by a second one.
		if *decided != 1 {
			t.Errorf("%s decided access %d times, want once", name, *decided)
		}
	}
}
