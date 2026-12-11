package business

import (
	"context"

	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	"github.com/akashc777/OneCamp/business/Tree/position"
	domain "github.com/akashc777/OneCamp/domain/ChatSection"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// sidebarReads are the reads Sidebar may make beyond the sidebar's own, vars
// so a unit test counts them.
var sidebarReads = struct {
	external func(ctx context.Context, me string) (map[string]bool, error)
	guests   func(ctx context.Context, channels ...*dgraphStruct.DgraphChannel)
}{
	external: domain.ExternalChannels,
	guests:   channelBusiness.MarkGuestAccess,
}

// Sidebar readies the sections the sidebar's one read brought (u, the
// person's sidebar): in their order, each keeping only the conversations
// still in the person's Channels and Direct messages (a channel they left, a
// DM they hid). When the person has External on, it marks the channels
// someone from outside is in: one read of the external people's channels and
// the guest links' one read. With no External section it reads nothing.
func Sidebar(ctx context.Context, u *dgraphStruct.DgraphUser) {
	if u == nil || len(u.ChatSections) == 0 {
		return
	}
	channels := make(map[string]bool, len(u.Channels))
	for _, ch := range u.Channels {
		if ch != nil {
			channels[ch.Uuid] = true
		}
	}
	dms := make(map[string]bool, len(u.DMs))
	for _, dm := range u.DMs {
		if dm != nil {
			dms[dm.GroupingId] = true
		}
	}
	external := false
	order := make([]position.Sibling, 0, len(u.ChatSections))
	byID := make(map[string]*dgraphStruct.DgraphChatSection, len(u.ChatSections))
	for _, s := range u.ChatSections {
		if s == nil {
			continue
		}
		keptCh := s.Channels[:0]
		for _, c := range s.Channels {
			if channels[c.Uuid] {
				keptCh = append(keptCh, c)
			}
		}
		s.Channels = keptCh
		keptDM := s.DMs[:0]
		for _, d := range s.DMs {
			if dms[d.GroupingId] {
				keptDM = append(keptDM, d)
			}
		}
		s.DMs = keptDM
		external = external || s.Rule == dgraphStruct.ChatSectionExternal
		sib := position.Sibling{ID: s.Uuid, Position: s.Position}
		if s.CreatedAt != nil {
			sib.CreatedAt = *s.CreatedAt
		}
		order = append(order, sib)
		byID[s.Uuid] = s
	}
	position.Order(order)
	sorted := make([]*dgraphStruct.DgraphChatSection, 0, len(order))
	for _, o := range order {
		sorted = append(sorted, byID[o.ID])
	}
	u.ChatSections = sorted
	if external {
		markExternal(ctx, u)
	}
}

// markExternal sets HasExternal on the person's channels that someone from
// outside the workspace is in: an external member who isn't a bot, or a
// live guest link. A read that fails leaves the channels unmarked.
func markExternal(ctx context.Context, u *dgraphStruct.DgraphUser) {
	ext, err := sidebarReads.external(ctx, u.Uid)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/ChatSection Sidebar external channels left out err: %+v", err)
	}
	sidebarReads.guests(ctx, u.Channels...)
	for _, ch := range u.Channels {
		if ch != nil {
			ch.HasExternal = ext[ch.Uuid] || ch.HasGuestAccess
		}
	}
}
