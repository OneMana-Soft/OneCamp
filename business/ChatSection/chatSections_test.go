package business

import (
	"context"
	"errors"
	"testing"
	"time"

	domain "github.com/akashc777/OneCamp/domain/ChatSection"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// decideOn runs the business decisions against c instead of the graph and
// returns what they would write.
func decideOn(t *testing.T, c *domain.Change) **domain.Write {
	t.Helper()
	var got *domain.Write
	was := apply
	apply = func(_ context.Context, me string, _ domain.Ask, _ time.Time, decide func(*domain.Change) (*domain.Write, error)) error {
		c.Me = me
		w, err := decide(c)
		got = w
		return err
	}
	t.Cleanup(func() { apply = was })
	return &got
}

func section(uid, owner, rule string) *domain.Section {
	s := &domain.Section{Uid: uid, Uuid: "uuid-" + uid, Rule: rule}
	s.Owner = &struct {
		Uid string `json:"uid"`
	}{Uid: owner}
	return s
}

func TestOnlyTheOwnerChangesASection(t *testing.T) {
	ctx := context.Background()
	theirs := section("0x9", "0xben", "")
	decideOn(t, &domain.Change{Section: theirs, Conversation: &domain.Conversation{Uid: "0xc", In: true}})
	for name, err := range map[string]error{
		"rename": Update(ctx, Person{UID: "0xana"}, "uuid-0x9", Patch{Name: ptr("mine")}),
		"delete": Delete(ctx, Person{UID: "0xana"}, "uuid-0x9"),
		"move":   Move(ctx, Person{UID: "0xana"}, "channel", "ch", "uuid-0x9"),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s on someone else's section: %v, want ErrNotFound", name, err)
		}
	}
	deleted := section("0x8", "0xana", "")
	gone := time.Now()
	deleted.DeletedAt = &gone
	decideOn(t, &domain.Change{Section: deleted})
	if err := Update(ctx, Person{UID: "0xana"}, "uuid-0x8", Patch{Collapsed: ptr(true)}); !errors.Is(err, ErrNotFound) {
		t.Errorf("folding a deleted section: %v, want ErrNotFound", err)
	}
	mine := section("0x7", "0xana", "")
	got := decideOn(t, &domain.Change{Section: mine})
	if err := Update(ctx, Person{UID: "0xana"}, "uuid-0x7", Patch{Collapsed: ptr(true)}); err != nil || *got == nil || (*got).Set["collapsed"] != true {
		t.Errorf("folding her own section: %v %+v", err, *got)
	}
}

func TestAConversationIsFiledOnlyBySomeoneInIt(t *testing.T) {
	ctx := context.Background()
	mine := section("0x7", "0xana", "")
	decideOn(t, &domain.Change{Section: mine, Conversation: &domain.Conversation{Uid: "0xc", In: false}})
	if err := Move(ctx, Person{UID: "0xana"}, "channel", "ch", "uuid-0x7"); !errors.Is(err, ErrNotFound) {
		t.Errorf("filing a channel she isn't in: %v, want ErrNotFound", err)
	}
	decideOn(t, &domain.Change{Section: mine})
	if err := Move(ctx, Person{UID: "0xana"}, "dm", "g", "uuid-0x7"); !errors.Is(err, ErrNotFound) {
		t.Errorf("filing a DM that isn't there: %v, want ErrNotFound", err)
	}
	got := decideOn(t, &domain.Change{Section: mine, Starred: true, Conversation: &domain.Conversation{Uid: "0xc", In: true}})
	if err := Move(ctx, Person{UID: "0xana"}, "channel", "ch", "uuid-0x7"); err != nil || !(*got).File || (*got).Into != "0x7" || !(*got).Unstar {
		t.Errorf("filing her starred channel: %v %+v, want it filed and unstarred", err, *got)
	}
	got = decideOn(t, &domain.Change{Conversation: &domain.Conversation{Uid: "0xc", In: true}})
	if err := Move(ctx, Person{UID: "0xana"}, "channel", "ch", ToStarred); err != nil || !(*got).Star || (*got).Into != "" {
		t.Errorf("starring by a move: %v %+v", err, *got)
	}
	unread := section("0x6", "0xana", dgraphStruct.ChatSectionUnread)
	decideOn(t, &domain.Change{Section: unread, Conversation: &domain.Conversation{Uid: "0xc", In: true}})
	if err := Move(ctx, Person{UID: "0xana"}, "channel", "ch", "uuid-0x6"); err != errInto {
		t.Errorf("filing into a rule section: %v, want errInto", err)
	}
}

func TestARuleSectionIsOnePerPerson(t *testing.T) {
	ctx := context.Background()
	got := decideOn(t, &domain.Change{Own: []domain.Section{{Uid: "0x5", Uuid: "had", Rule: dgraphStruct.ChatSectionAgents, Position: "a0"}}})
	s, err := Create(ctx, Person{UID: "0xana"}, "", dgraphStruct.ChatSectionAgents)
	if err != nil || s.Uuid != "had" || *got != nil {
		t.Errorf("asking for Agents again: %v %+v, wrote %+v; want the one she has, nothing written", err, s, *got)
	}
	own := make([]domain.Section, domain.MaxSections)
	for i := range own {
		own[i] = domain.Section{Uid: "0x" + string(rune('a'+i%26)), Position: "a0"}
	}
	decideOn(t, &domain.Change{Own: own})
	if _, err := Create(ctx, Person{UID: "0xana"}, "One more", ""); err != errTooMany {
		t.Errorf("a section past the cap: %v, want errTooMany", err)
	}
}

// The sidebar's sections cost no read of their own: only External's
// channels do, and only while the person has External on.
func TestSidebarSectionsReadNothingWithoutExternal(t *testing.T) {
	reads := 0
	was := sidebarReads
	sidebarReads.external = func(context.Context, string) (map[string]bool, error) {
		reads++
		return map[string]bool{"c2": true}, nil
	}
	sidebarReads.guests = func(context.Context, ...*dgraphStruct.DgraphChannel) {}
	t.Cleanup(func() { sidebarReads = was })
	u := &dgraphStruct.DgraphUser{
		Channels: []*dgraphStruct.DgraphChannel{{Uuid: "c1"}, {Uuid: "c2"}},
		DMs:      []*dgraphStruct.DgraphDm{{GroupingId: "g1"}},
		ChatSections: []*dgraphStruct.DgraphChatSection{
			{Uuid: "s2", Position: "a2", Channels: []dgraphStruct.ChatSectionChannel{{Uuid: "c1"}, {Uuid: "left"}}},
			{Uuid: "s1", Position: "a1", DMs: []dgraphStruct.ChatSectionDM{{GroupingId: "g1"}, {GroupingId: "hidden"}}},
		},
	}
	Sidebar(context.Background(), u)
	if reads != 0 {
		t.Errorf("without External the sections read %d times", reads)
	}
	if u.ChatSections[0].Uuid != "s1" || len(u.ChatSections[0].DMs) != 1 || len(u.ChatSections[1].Channels) != 1 {
		t.Errorf("the sections, in order, keeping what the sidebar lists: %+v %+v", u.ChatSections[0], u.ChatSections[1])
	}
	u.ChatSections = append(u.ChatSections, &dgraphStruct.DgraphChatSection{Uuid: "s3", Rule: dgraphStruct.ChatSectionExternal})
	Sidebar(context.Background(), u)
	if reads != 1 || u.Channels[0].HasExternal || !u.Channels[1].HasExternal {
		t.Errorf("with External: %d reads, marks %v %v; want one read and c2 alone", reads, u.Channels[0].HasExternal, u.Channels[1].HasExternal)
	}
}

func ptr[T any](v T) *T { return &v }
