package domain

import (
	"context"
	"fmt"
	"strings"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Channel"
)

// ListScope is whose channels a channel list reads.
type ListScope int

const (
	// ListVisible is every channel the reader may see: one they are in, or a
	// public one. A private channel they are not in never shows.
	ListVisible ListScope = iota
	// ListMine is the reader's own channels, read from their user_channels
	// edge; leaving a channel takes it off that edge.
	ListMine
)

// ListState picks a list's channels by whether they are archived.
type ListState int

const (
	ListActive ListState = iota
	ListArchived
	ListAny
)

// ListOptions is one page of one channel list. Search is matched in the
// name, ignoring case; the controllers sanitise and regex-escape it
// (sanitizeSearchOrFail), and "" filters nothing.
type ListOptions struct {
	Scope      ListScope
	State      ListState
	Search     string
	Page, Size int
}

// ChannelList is every channel list's one query: the archive, the channel
// browser and its search, the sidebar and onboarding's channels. It returns
// one page in graph order, each channel with its latest live post, and how
// many channels the list holds, in one Dgraph read. An archived list also
// says whether the reader is an admin of each channel (who may restore it).
func ChannelList(ctx context.Context, reader string, o ListOptions) (channels []*dgraphStruct.DgraphChannel, total int64, err error) {
	channels, total, err = dgraphModels.GetDgraphChannelsInfoAndCount(ctx, channelListQuery(o), map[string]string{"$user_id": reader})
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"domain/ChannelList scope %d state %d: failed to get channels from dgraph err: %+v",
			o.Scope, o.State, err)
	}
	return
}

// channelListQuery writes the list's filter once: the scope picks where its
// channels come from, and the page and the count both read that one set.
func channelListQuery(o ListOptions) string {
	filters := []string{"(uid_in(~user_channels, $user_id) OR not eq(ch_private, true))"}
	if o.Scope == ListMine {
		filters = []string{"has(ch_uuid)"}
	}
	if o.Search != "" {
		filters = append(filters, fmt.Sprintf("regexp(ch_name, /.*%s.*/i)", o.Search))
	}
	// Archiving is a channel's soft delete: ch_deleted_at is its only mark.
	switch o.State {
	case ListActive:
		filters = append(filters, dgraphquery.Live("ch_deleted_at"))
	case ListArchived:
		filters = append(filters, dgraphquery.Deleted("ch_deleted_at"))
	}
	filter := strings.Join(filters, " AND ")
	rows := fmt.Sprintf("var(func: has(ch_name)) @filter(%s) {\n\t\trows as uid\n\t}", filter)
	if o.Scope == ListMine {
		// The reader's own channels, from their node, not every channel's.
		rows = fmt.Sprintf("var(func: uid($user_id)) {\n\t\trows as user_channels @filter(%s)\n\t}", filter)
	}
	isAdmin := ""
	if o.State == ListArchived {
		// Whether the reader may restore it: its admins (and workspace admins) can.
		isAdmin = "ch_is_admin: count(ch_moderators @filter(uid($user_id)))"
	}
	return fmt.Sprintf(`query ChannelList($user_id: string){
	%s
	var(func: uid(rows)) {
		totalCountVar as count(uid)
	}
	channelInfo(func: uid(rows), first: %d, offset: %d) {
		ch_uuid
		ch_icon
		ch_name
		ch_created_at
		ch_updated_at
		ch_deleted_at
		ch_private
		%s
		ch_created_by {
			user_name
			user_uuid
		}
		ch_posts @filter(%s) (orderdesc: post_created_at, first: 1) {
			post_text
			post_created_at
			post_by {
				user_uuid
				user_name
				user_full_name
				is_bot
			}
			post_attachments {
				attachment_file_name
			}
		}
	}
	totalCount() {
		count: sum(val(totalCountVar))
	}
}`, rows, o.Size, o.Page*o.Size, isAdmin, dgraphquery.Live("post_deleted_at"))
}
