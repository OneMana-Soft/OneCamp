package business

// The sidebar (GetDgraphUserInfoByUUIDForSidebarNav) and the unread summary
// (GetUnreadSummary, /v1/unread) read one way, readSidebar: the summary asks
// for the counts alone, the sidebar for everything it draws as well.

import (
	"context"
	"time"

	activityBusiness "github.com/akashc777/OneCamp/business/Activity"
	LiveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	conversationDomain "github.com/akashc777/OneCamp/domain/Conversation"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	readStateDomain "github.com/akashc777/OneCamp/domain/ReadState"
	domain "github.com/akashc777/OneCamp/domain/User"
	userChannelNotificationDomain "github.com/akashc777/OneCamp/domain/UserChannelNotification"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// wants is what a sidebar read is for: full is the sidebar itself (mentions,
// notification levels and call dots too); otherwise the unread counts alone.
type wants struct{ full bool }

// sidebarReads are the stores a sidebar read asks, one each, so a unit test
// counts what a read costs.
type sidebarReads struct {
	graph         func(ctx context.Context, user string) (*dgraphStruct.DgraphUser, error)
	places        func(ctx context.Context, user string) (*dgraphStruct.DgraphUser, error)
	readState     func(ctx context.Context, user uuid.UUID, channels, chats []string) (readStateDomain.State, error)
	mentions      func(ctx context.Context, userUID string, marks map[string]time.Time) (map[string]uint64, error)
	levels        func(ctx context.Context, user string) (map[string]string, error)
	hidden        func(ctx context.Context, person string, dms []*dgraphStruct.DgraphDm) []*dgraphStruct.DgraphDm
	activity      func(ctx context.Context, user uuid.UUID, userUID string, s readStateDomain.State) (uint64, error)
	activityAlone func(ctx context.Context, user uuid.UUID, userUID string) (uint64, error)
	rooms         func(ctx context.Context) (map[string]bool, error)
}

var sidebarStores = sidebarReads{
	graph:         domain.GetDgraphUserInfoByUUIDForSidebarNav,
	places:        domain.GetUnreadPlacesByUUID,
	readState:     readStateDomain.Sidebar,
	mentions:      postDomain.ChannelMentionCounts,
	levels:        userChannelNotificationDomain.GetChannelNotificationTypesForUser,
	hidden:        conversationDomain.WithoutHidden,
	activity:      activityBusiness.UnreadActivityCountAt,
	activityAlone: activityBusiness.UnreadActivityCount,
	rooms:         LiveKitBusiness.HumanActiveRoomNames,
}

// readSidebar is the person's sidebar read as w wants it. Each count is read
// on its own and a failed one is left out, the rest kept: any one failing used
// to fail the whole sidebar, which then answered an empty 200 and sat on its
// skeleton. The counts alone read only the places (the sidebar's channels and
// conversations); the whole sidebar reads its whole graph.
func readSidebar(ctx context.Context, userUUID uuid.UUID, w wants) (dgraphUser *dgraphStruct.DgraphUser, err error) {
	read := sidebarStores.places
	if w.full {
		read = sidebarStores.graph
	}
	dgraphUser, err = read(ctx, userUUID.String())
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetDgraphUserInfoByUUID Failed to get dgraph user info by uuid err: %+v",
			err,
		)
		return
	}
	if dgraphUser == nil {
		return
	}

	// The read marks, once: the unread counts of the channels and the
	// conversations listed, the marks the mentions count from, and the Inbox's
	// last look. A failed read leaves the counts and the mentions out, and the
	// Inbox count reads its own marks.
	channels := make([]string, 0, len(dgraphUser.Channels))
	for _, ch := range dgraphUser.Channels {
		if ch != nil {
			channels = append(channels, ch.Uuid)
		}
	}
	chats := make([]string, 0, len(dgraphUser.DMs))
	for _, dm := range dgraphUser.DMs {
		if dm != nil {
			chats = append(chats, dm.GroupingId)
		}
	}
	state, stateErr := sidebarStores.readState(ctx, userUUID, channels, chats)
	if stateErr != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetDgraphUserInfoByUUIDForSidebarNav unread counts and mentions left out err: %+v",
			stateErr)
	} else {
		for _, ch := range dgraphUser.Channels {
			if ch == nil {
				continue
			}
			if m, ok := state.Channels[ch.Uuid]; ok {
				ch.UnreadPostCount = m.Unread
			}
		}
		for _, dm := range dgraphUser.DMs {
			if dm != nil {
				dm.UnreadMessageCount = state.Chats[dm.GroupingId].Unread
			}
		}
	}

	if w.full {
		if stateErr == nil {
			addChannelMentionCounts(ctx, dgraphUser, state)
		}
		addNotificationLevels(ctx, userUUID, dgraphUser)
	}
	dgraphUser.DMs = sidebarStores.hidden(ctx, userUUID.String(), dgraphUser.DMs)

	// What the Inbox will show that's new, counted from the feed itself, at
	// the marks just read.
	var activityUnreadCount uint64
	var activityErr error
	if stateErr == nil {
		activityUnreadCount, activityErr = sidebarStores.activity(ctx, userUUID, dgraphUser.Uid, state)
	} else {
		activityUnreadCount, activityErr = sidebarStores.activityAlone(ctx, userUUID, dgraphUser.Uid)
	}
	if activityErr != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphUserInfoByUUIDForSidebarNav Failed to get activity unread count err: %+v", activityErr)
	} else {
		dgraphUser.TotalUnreadActivityCount = activityUnreadCount
	}

	if w.full {
		addCallDots(ctx, dgraphUser)
	}
	return
}

// addNotificationLevels sets the person's notification level on each channel,
// so the sidebar can show a muted one muted (a level of "block").
func addNotificationLevels(ctx context.Context, userUUID uuid.UUID, dgraphUser *dgraphStruct.DgraphUser) {
	levels, err := sidebarStores.levels(ctx, userUUID.String())
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetDgraphUserInfoByUUIDForSidebarNav notification levels left out err: %+v",
			err)
		return
	}
	for _, list := range [][]*dgraphStruct.DgraphChannel{dgraphUser.Channels, dgraphUser.FavChannels} {
		for _, ch := range list {
			if ch != nil {
				ch.NotificationType = levels[ch.Uuid]
			}
		}
	}
}

// addCallDots lights a channel's or a conversation's call dot. A call is
// "active" only while a person is in one of its rooms: not the agent, a
// recorder or a hidden watcher. We can't use bare room existence here: the
// transcription agent auto-joins every room and LiveKit keeps an empty room
// alive for its EmptyTimeout, so existence would keep the call dot lit after
// everyone has left. HumanActiveRoomNames answers the calls' own rooms, by
// IsCallActive's rule.
func addCallDots(ctx context.Context, dgraphUser *dgraphStruct.DgraphUser) {
	activeRoomMap, err := sidebarStores.rooms(ctx)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphUserInfoByUUIDForSidebarNav Failed to list livekit rooms err: %+v", err)
		return
	}
	for _, ch := range dgraphUser.Channels {
		if ch != nil && activeRoomMap[ch.Uuid] {
			ch.CallActive = true
		}
	}
	for _, dm := range dgraphUser.DMs {
		if dm != nil && activeRoomMap[dm.GroupingId] {
			dm.CallActive = true
		}
	}
}
