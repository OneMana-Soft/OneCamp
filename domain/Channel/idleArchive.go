package domain

// The idle-channel archive's reads (business/Channel idleArchive.go): the
// channels nobody has written in since a cutoff, and the channels kept out of
// it. Query text here, run by models/dgraph/Channel.

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphModels "github.com/akashc777/OneCamp/models/dgraph/Channel"
)

// idleChannelsQuery is the live channels with no message since $cutoff, at
// most $first of them. One read: the messages written since the cutoff (by
// post_created_at's hour index, so it reads as many as were written, never a
// channel's whole history) name the channels still in use, and so do the
// thread replies written since (by comment_created_at's hour index, through
// the post each answers): a thread reply is a message, even under a post
// older than the cutoff. Every other live channel that isn't kept, made
// before the cutoff and not changed since (a restore or a rename starts its
// clock again), is idle. A system line ("Maya joined") is no message, and
// neither is a deleted post or reply; a call's post is. A channel whose
// creation or change time is missing (written before they were) is taken as
// old: it is idle only if nobody writes in it either.
var idleChannelsQuery = `query IdleChannels($cutoff: string, $first: int){
				var(func: ge(post_created_at, $cutoff)) @filter(NOT eq(post_kind, "system") AND ` + dgraphquery.Live("post_deleted_at") + `) {
					inUse as post_channel
				}
				var(func: ge(comment_created_at, $cutoff)) @filter(` + dgraphquery.Live("comment_deleted_at") + `) {
					comment_post { replied as post_channel }
				}
				channelInfo(func: has(ch_name), first: $first) @filter(NOT uid(inUse) AND NOT uid(replied) AND ` + dgraphquery.Live("ch_deleted_at") + ` AND NOT eq(ch_idle_exempt, true) AND NOT ge(ch_created_at, $cutoff) AND NOT ge(ch_updated_at, $cutoff)) {
					ch_uuid
					ch_name
					ch_about
					ch_icon
					ch_private
					ch_deleted_at
				}
			}`

// GetIdleChannels is at most first live channels nobody has written in since
// cutoff and nobody has kept (idleChannelsQuery), each with what the edit
// dialog's form needs to archive it as it is (business/Channel AsItIs).
func GetIdleChannels(ctx context.Context, cutoff time.Time, first int) ([]*dgraphStruct.DgraphChannel, error) {
	variables := map[string]string{"$cutoff": cutoff.UTC().Format(time.RFC3339), "$first": strconv.Itoa(first)}
	channels, err := dgraphModels.GetDgraphChannelsInfoByUserUUID(ctx, idleChannelsQuery, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetIdleChannels Failed to read idle channels err: %+v", err)
	}
	return channels, err
}

// MaxIdleExemptListed bounds Admin's list of the channels kept out of the
// idle archive: a workspace keeping more has turned the rule off in all but
// name.
const MaxIdleExemptListed = 200

// idleExemptQuery is the live channels kept out of the idle archive, by name,
// as $userId sees them: whether they are in each, so a private one they
// aren't in is counted, never named.
var idleExemptQuery = `query IdleExempt($userId: string, $first: int){
				channelInfo(func: eq(ch_idle_exempt, true), orderasc: ch_name, first: $first) @filter(` + dgraphquery.Live("ch_deleted_at") + `) {
					ch_uuid
					ch_name
					ch_private
					ch_is_member: count(ch_members @filter(uid($userId)))
					ch_is_admin: count(ch_moderators @filter(uid($userId)))
				}
			}`

// GetIdleExemptChannels is the live channels kept out of the idle archive
// (idleExemptQuery), read for the person with userDgraphUID.
func GetIdleExemptChannels(ctx context.Context, userDgraphUID string) ([]*dgraphStruct.DgraphChannel, error) {
	variables := map[string]string{"$userId": dgraphquery.UIDOrNone(userDgraphUID), "$first": strconv.Itoa(MaxIdleExemptListed)}
	channels, err := dgraphModels.GetDgraphChannelsInfoByUserUUID(ctx, idleExemptQuery, variables)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/GetIdleExemptChannels Failed to read kept channels err: %+v", err)
	}
	return channels, err
}

// setIdleExemptQuery finds the live Channel node by its uuid, for the one
// write that sets whether it is kept: an archived channel is never archived
// again for being quiet, so it is restored before it is kept (the caller
// refuses it; a channel archived since it was read is left as it is).
var setIdleExemptQuery = `query SetIdleExempt($id: string){
				ch as var(func: eq(ch_uuid, $id)) @filter(type(Channel) AND ` + dgraphquery.Live("ch_deleted_at") + `)
			}`

// SetIdleExempt keeps the channel with channelUUID out of the idle archive
// (exempt) or puts it back under the rule: one flag on its node, set only if
// the node is there (a write never makes one), and the cached channel every
// gate reads, which carries the flag, dropped.
func SetIdleExempt(ctx context.Context, channelUUID string, exempt bool) error {
	_, err := dgexec.Mutate(ctx, setIdleExemptQuery, map[string]string{"$id": channelUUID},
		dgexec.Mutation{SetNQuads: fmt.Sprintf(`uid(ch) <ch_idle_exempt> "%t" .`, exempt), Cond: "@if(eq(len(ch), 1))"})
	if err != nil {
		helpers.LogErrorWithContext(ctx, "domain/SetIdleExempt Failed to keep channel %s err: %+v", channelUUID, err)
		return err
	}
	InvalidateChannelBasicInfo(ctx, channelUUID)
	return nil
}
