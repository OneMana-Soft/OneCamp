package business

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	readStateDomain "github.com/akashc777/OneCamp/domain/ReadState"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// What a sidebar read and an unread summary ask the stores (H3A): the read
// marks once, every kind in one read; the mentions only where something is
// unread; and the summary only the counts, not what the sidebar alone draws.

var sidebarMarkAt = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

// sidebarWorld stands in for every store a sidebar read asks.
type sidebarWorld struct {
	channels []string // the channels the person is in
	dms      []string // their DMs' and groups' grouping ids
	state    readStateDomain.State
	calls    map[string]int
	marks    int                  // reads of the read marks
	bound    []string             // the channels the read state was asked to count
	asked    map[string]time.Time // the marks the mentions were asked since
}

// newSidebarWorld: #read is read with nothing new, #busy has two unread posts
// since a later mark, #left was read and left, and one group has a message
// unread.
func newSidebarWorld() *sidebarWorld {
	return &sidebarWorld{
		channels: []string{"read", "busy"},
		dms:      []string{"grp-1"},
		state: readStateDomain.State{
			Activity: sidebarMarkAt,
			Channels: map[string]readStateDomain.Mark{
				"read": {At: sidebarMarkAt},
				"busy": {At: sidebarMarkAt.Add(time.Hour), Unread: 2},
				"left": {At: sidebarMarkAt.Add(-time.Hour)},
			},
			Chats: map[string]readStateDomain.Mark{"grp-1": {At: sidebarMarkAt, Unread: 1}},
		},
		calls: map[string]int{},
	}
}

func (w *sidebarWorld) user() *dgraphStruct.DgraphUser {
	u := &dgraphStruct.DgraphUser{Uid: "0x1"}
	for _, ch := range w.channels {
		u.Channels = append(u.Channels, &dgraphStruct.DgraphChannel{Uuid: ch, Name: ch})
	}
	for _, g := range w.dms {
		u.DMs = append(u.DMs, &dgraphStruct.DgraphDm{GroupingId: g})
	}
	return u
}

func (w *sidebarWorld) install(t *testing.T) {
	t.Helper()
	saved := sidebarStores
	t.Cleanup(func() { sidebarStores = saved })
	read := func(ctx context.Context, _ string) (*dgraphStruct.DgraphUser, error) { return w.user(), nil }
	sidebarStores = sidebarReads{
		graph: func(ctx context.Context, user string) (*dgraphStruct.DgraphUser, error) {
			w.calls["graph"]++
			return read(ctx, user)
		},
		places: func(ctx context.Context, user string) (*dgraphStruct.DgraphUser, error) {
			w.calls["places"]++
			return read(ctx, user)
		},
		readState: func(_ context.Context, _ uuid.UUID, channels, _ []string) (readStateDomain.State, error) {
			w.calls["readState"]++
			w.marks++
			w.bound = channels
			return w.state, nil
		},
		mentions: func(_ context.Context, _ string, marks map[string]time.Time) (map[string]uint64, error) {
			w.calls["mentions"]++
			w.asked = maps.Clone(marks)
			return map[string]uint64{}, nil
		},
		levels: func(context.Context, string) (map[string]string, error) {
			w.calls["levels"]++
			return map[string]string{}, nil
		},
		hidden: func(_ context.Context, _ string, dms []*dgraphStruct.DgraphDm) []*dgraphStruct.DgraphDm {
			w.calls["hidden"]++
			return dms
		},
		activity: func(context.Context, uuid.UUID, string, readStateDomain.State) (uint64, error) {
			w.calls["activity"]++
			return 3, nil
		},
		activityAlone: func(context.Context, uuid.UUID, string) (uint64, error) {
			w.calls["activity"]++
			w.marks++ // it reads the marks itself
			return 3, nil
		},
		rooms: func(context.Context) (map[string]bool, error) {
			w.calls["rooms"]++
			return map[string]bool{}, nil
		},
	}
}

func unreadOf(u *dgraphStruct.DgraphUser) (channels, dms map[string]uint64) {
	channels, dms = map[string]uint64{}, map[string]uint64{}
	for _, ch := range u.Channels {
		channels[ch.Uuid] = ch.UnreadPostCount
	}
	for _, d := range u.DMs {
		dms[d.GroupingId] = d.UnreadMessageCount
	}
	return channels, dms
}

// The sidebar read its marks in four reads (the channel counts, the chat
// counts, the mention marks, and the badge's own), up to eight statements;
// now it reads them once, and the counts are the same.
func TestTheSidebarReadsTheMarksOnce(t *testing.T) {
	w := newSidebarWorld()
	w.install(t)
	u, err := GetDgraphUserInfoByUUIDForSidebarNav(context.Background(), uuid.New())
	if err != nil || u == nil {
		t.Fatalf("the sidebar: %v %v", u, err)
	}
	if w.marks != 1 {
		t.Errorf("the sidebar read the read marks %d times; want once", w.marks)
	}
	channels, dms := unreadOf(u)
	if channels["read"] != 0 || channels["busy"] != 2 || dms["grp-1"] != 1 || u.TotalUnreadActivityCount != 3 {
		t.Errorf("the counts: channels %v, conversations %v, Inbox %d; want busy 2, grp-1 1, Inbox 3", channels, dms, u.TotalUnreadActivityCount)
	}
	if want := []string{"read", "busy"}; w.calls["readState"] > 0 && !slices.Equal(w.bound, want) {
		t.Errorf("the read state counted %v; want the person's channels %v", w.bound, want)
	}
}

// An unread mention is another's live post after the read mark, which the
// unread count counts: with nothing unread there is none, and the graph isn't
// asked.
func TestMentionsAreNotAskedWhenNothingIsUnread(t *testing.T) {
	w := newSidebarWorld()
	for ch, m := range w.state.Channels {
		m.Unread = 0
		w.state.Channels[ch] = m
	}
	w.install(t)
	u, err := GetDgraphUserInfoByUUIDForSidebarNav(context.Background(), uuid.New())
	if err != nil || u == nil {
		t.Fatalf("the sidebar: %v %v", u, err)
	}
	if w.calls["mentions"] != 0 {
		t.Errorf("the mentions were asked %d times with nothing unread; want none", w.calls["mentions"])
	}
	for _, ch := range u.Channels {
		if ch.UnreadMentionCount != 0 {
			t.Errorf("#%s shows %d mentions with nothing unread", ch.Uuid, ch.UnreadMentionCount)
		}
	}
}

// The mentions are asked only of the channels with something unread, so they
// start at the oldest of those marks, not at a channel read long ago.
func TestMentionsStartAtTheOldestUnreadMark(t *testing.T) {
	w := newSidebarWorld()
	w.install(t)
	if _, err := GetDgraphUserInfoByUUIDForSidebarNav(context.Background(), uuid.New()); err != nil {
		t.Fatal(err)
	}
	want := map[string]time.Time{"busy": sidebarMarkAt.Add(time.Hour)}
	if w.calls["mentions"] != 1 || !maps.Equal(w.asked, want) {
		t.Errorf("the mentions were asked %d times, since %v; want once, since %v", w.calls["mentions"], w.asked, want)
	}
}

// /v1/unread is the counts alone: the places and their unread counts, not the
// sidebar's whole graph, its mentions, notification levels or call dots.
func TestTheUnreadSummaryReadsOnlyCounts(t *testing.T) {
	w := newSidebarWorld()
	w.install(t)
	s, err := GetUnreadSummary(context.Background(), uuid.New())
	if err != nil || s == nil {
		t.Fatalf("the summary: %v %v", s, err)
	}
	for name, want := range map[string]int{"graph": 0, "places": 1, "mentions": 0, "levels": 0, "rooms": 0} {
		if w.calls[name] != want {
			t.Errorf("the summary asked %s %d times; want %d", name, w.calls[name], want)
		}
	}
	if w.marks != 1 {
		t.Errorf("the summary read the read marks %d times; want once", w.marks)
	}
	if s.Channels != 2 || s.DMs != 1 || s.Activity != 3 || s.Total != 6 {
		t.Errorf("the summary %+v; want channels 2, conversations 1, Inbox 3, total 6", s)
	}
}

// Someone in no channel and no conversation: no mentions asked, nothing
// bound, and every count zero.
func TestTheSidebarOfAPersonWithNoChannels(t *testing.T) {
	w := newSidebarWorld()
	w.channels, w.dms = nil, nil
	w.install(t)
	u, err := GetDgraphUserInfoByUUIDForSidebarNav(context.Background(), uuid.New())
	if err != nil || u == nil {
		t.Fatalf("the sidebar: %v %v", u, err)
	}
	if w.calls["mentions"] != 0 || len(w.bound) != 0 || len(u.Channels) != 0 {
		t.Errorf("mentions asked %d times, bound %v, channels %v; want none of each", w.calls["mentions"], w.bound, u.Channels)
	}
	s, err := GetUnreadSummary(context.Background(), uuid.New())
	if err != nil || s == nil || s.Channels != 0 || s.DMs != 0 || len(s.Top) != 0 {
		t.Errorf("the summary of no places: %+v %v", s, err)
	}
}
