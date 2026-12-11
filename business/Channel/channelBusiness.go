package business

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	adapter "github.com/akashc777/OneCamp/adapter/Channel"
	business "github.com/akashc777/OneCamp/business/LastSeenChannel"
	LiveKitBusiness "github.com/akashc777/OneCamp/business/LiveKit"
	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userChannelNotificationBusiness "github.com/akashc777/OneCamp/business/UserChannelNotification"
	webhookBusiness "github.com/akashc777/OneCamp/business/Webhook"
	domain "github.com/akashc777/OneCamp/domain/Channel"
	conversationDomain "github.com/akashc777/OneCamp/domain/Conversation"
	globalSearchDomain "github.com/akashc777/OneCamp/domain/GlobalSearch"
	postDomain "github.com/akashc777/OneCamp/domain/Post"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/firebaseInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	dgraphChannelModels "github.com/akashc777/OneCamp/models/dgraph/Channel"
	mqttStruct "github.com/akashc777/OneCamp/models/mqtt"
	openSearchStruct "github.com/akashc777/OneCamp/models/openSearch"
	aiModels "github.com/akashc777/OneCamp/models/postgres/AI"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

func CreateChannel(ctx context.Context, channelInfo *adapter.InputCreateChannel, userInfo *userModels.UserInfo) (err error, channelUUID uuid.UUID) {

	// create channel uuid
	channelUUID = uuid.New()

	// create channel in postgres
	err = nameTakenOn(ctx, domain.CreateChannel(ctx, channelInfo.ChannelName, userInfo.UserPostgresInfo.Id, channelInfo.ChannelPrivate, channelUUID), channelInfo.ChannelName)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/CreateChannel Failed to create new channel err: %+v",
			err)
		return
	}

	currentTime := helpers.CreateTimeOrNow(ctx)
	zeroUnixTime := time.Time{}

	// add channel in dgraph
	dgraphChannel := dgraphStruct.DgraphChannel{
		Uid:   "uid(ch)",
		DType: []string{"Channel"},
		CreatedBy: &dgraphStruct.DgraphUser{
			DType: []string{"User"},
			Uid:   userInfo.UserDgraphInfo.Uid,
			Channels: []*dgraphStruct.DgraphChannel{{
				Uid: "uid(ch)",
			}},
		},
		Uuid: channelUUID.String(),
		Moderators: []*dgraphStruct.DgraphUser{{
			Uid: userInfo.UserDgraphInfo.Uid,
		}},
		Members: []*dgraphStruct.DgraphUser{{
			Uid: userInfo.UserDgraphInfo.Uid,
		}},
		CreatedAt: &currentTime,
		UpdatedAt: &currentTime,
		IconObj:   channelInfo.ChannelProfileKey,
		Name:      channelInfo.ChannelName,
		IsPrivate: &channelInfo.ChannelPrivate,
		DeletedAt: &zeroUnixTime,
	}

	_, err = CreateOrUpdateDgraphChannel(ctx, &dgraphChannel)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/CreateChannel Failed to create new channel in dgraph err: %+v",
			err)

		// Reverse the Postgres insert. Leaving it made this operation PERMANENTLY
		// UNREPEATABLE: channels.ch_name is UNIQUE, every channel listing reads Dgraph, so
		// the row was a channel nobody could see that still owned the name — and each retry
		// failed on the constraint. One transient Dgraph error cost the user that name for
		// good.
		//
		// A hard delete, not a soft one: a soft-deleted row keeps the unique name, which is
		// the whole problem. Safe here because last-seen, notifications and the search
		// document are all written AFTER this point, so the row has no children yet and the
		// foreign keys on channels(id) cannot block it.
		_ = helpers.CompensateOnFailure(ctx, "channel row for "+channelInfo.ChannelName,
			func(undoCtx context.Context) error {
				return domain.HardDeleteChannel(undoCtx, channelUUID)
			})

		return
	}

	// The maker is a member now. Their cached profile (kept an hour) lists
	// their channels, and search, the AI's reach and slash commands are
	// scoped by it: until it's dropped, the new channel is invisible to all
	// three for them.
	userDomain.InvalidateUserMemberships(ctx, userInfo.UserDgraphInfo.Uuid)
	conversationDomain.Opened(ctx, conversationDomain.KindChannel, channelUUID.String(), userInfo.UserDgraphInfo.Uuid, []string{userInfo.UserDgraphInfo.Uuid}, []string{userInfo.UserDgraphInfo.Uuid})

	// update channel last seen
	err = business.CreateOrUpdateLastSeenChannel(ctx, userInfo.UserPostgresInfo.Id, channelUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/CreateChannel Failed to create entry in last seen channel err: %+v",
			err)
		return
	}

	go userChannelNotificationBusiness.CreateChannelNotificationType(userInfo.UserDgraphInfo.Uuid, channelUUID.String(), userChannelNotificationBusiness.DefaultLevel)

	go domain.CreateChannelInOpenSearch(&openSearchStruct.OpenSearchChannel{
		Uuid:             channelUUID.String(),
		ChannelName:      channelInfo.ChannelName,
		ChannelCreatedAt: currentTime.Unix(),
		ChannelDeletedAt: nil,
	})

	if helpers.IsBulkImport(ctx) {
		// Skip the per-channel webhook + last-seen + notification setup
		// during a bulk Slack import. Channels are created in bulk, and
		// the importer wires membership en masse via the channel
		// resolver afterwards. The webhook fan-out would otherwise emit
		// hundreds of "channel.created" events for historical content.
		return
	}

	// The maker's open apps hold no topic of a channel made just now.
	go mqttBusiness.PublishConversationAccess(mqttStruct.CONVERSATION_KIND_CHANNEL, channelUUID.String(), mqttStruct.CONVERSATION_ADDED, userInfo.UserDgraphInfo.Uuid)

	helpers.GoSafeNamed("webhookBusiness.DispatchEvent", func() {
		webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "channel.created", map[string]interface{}{
			"channel_id":   channelUUID.String(),
			"channel_name": channelInfo.ChannelName,
			"created_by":   userInfo.UserDgraphInfo.Uuid,
		})
	})

	return

}

// channelDeletedAtOrNil turns a stored deleted_at into the pointer a restore needs.
//
// The Postgres column is nullable but the model carries a plain time.Time, so "never archived"
// arrives as the zero time rather than as an absence. Writing that zero time straight back would
// set deleted_at to year 1 — archiving a live channel while trying to undo a failed rename, and
// turning a recoverable failure into a channel that vanishes. nil restores SQL NULL.
func channelDeletedAtOrNil(deletedAt time.Time) *time.Time {
	if deletedAt.IsZero() {
		return nil
	}
	return &deletedAt
}

// channelSearchMarks and channelMemoryCascades run each channel's search marks,
// and its memory's archive and restore, one at a time in the order the channel
// was archived and restored. Each started on a goroutine of its own, so an
// archive and a restore close together raced, and a restore whose unmark
// finished before the archive's mark left a live channel's whole history
// marked Archived (and its memory archived).
var channelSearchMarks, channelMemoryCascades helpers.InOrder

// markInSearch marks a channel's posts, replies and files in search as in an
// archived channel or, archived false, clears the mark and brings back the
// history an archive made before the mark existed had marked deleted. A seam
// for tests.
var markInSearch = func(channelUUID string, archived bool) {
	globalSearchDomain.MarkChannelArchivedInOpenSearch(channelUUID, archived)
	if !archived {
		_ = globalSearchDomain.SyncCascadingUnarchiveInOpenSearch(
			[]string{"post_ch_id", "comment_channel_id", "attachment_channel_id"},
			channelUUID,
			[]string{"posts", "comments", "attachments"},
			"cascade",
		)
	}
}

func UpdateChannelInfo(ctx context.Context, channelUpdateInfo *adapter.UpdateChannelInfo, channelUUID uuid.UUID) (err error) {

	currentTime := time.Now()

	// Snapshot before writing, so the Postgres half can be put back if the Dgraph half fails.
	// Best-effort on purpose: a channel the user asked to rename should not be refused because
	// a read failed, but losing the snapshot means losing the ability to compensate, so say so
	// rather than discovering it in the failure branch.
	priorChannel, snapshotErr := domain.GetChannelInfoByUUID(ctx, channelUUID)
	if snapshotErr != nil || priorChannel == nil {
		helpers.LogWarnWithContext(ctx,
			"business/UpdateChannelInfo could not snapshot channel %s before update; a Dgraph "+
				"failure will not be reversible: %+v", channelUUID, snapshotErr)
		priorChannel = nil
	}

	if !channelUpdateInfo.ChannelArchived {
		err = domain.UpdateChannelInfo(ctx, channelUpdateInfo.ChannelName, channelUpdateInfo.ChannelPrivate, currentTime, channelUUID)
	} else {
		err = domain.SoftDeleteChannelInfo(ctx, channelUpdateInfo.ChannelName, channelUpdateInfo.ChannelPrivate, currentTime, channelUUID)
	}
	err = nameTakenOn(ctx, err, channelUpdateInfo.ChannelName)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/UpdateChannelInfo Failed to update channel info err: %+v",
			err)
		return
	}
	zeroUnixTime := time.Time{}

	dgraphChannel := dgraphStruct.DgraphChannel{
		Uid:       "uid(ch)",
		DType:     []string{"Channel"},
		Name:      channelUpdateInfo.ChannelName,
		IsPrivate: &channelUpdateInfo.ChannelPrivate,
		IconObj:   channelUpdateInfo.ChannelProfileKey,
		Uuid:      channelUpdateInfo.ChannelUuid,
		UpdatedAt: &currentTime,
		DeletedAt: &zeroUnixTime,
	}
	// The topic: not sent (nil) is left as it is, sent empty is taken away
	// in the same write (an empty About alone is left out of it).
	topicGone := false
	if about := channelUpdateInfo.ChannelAbout; about != nil {
		dgraphChannel.About = *about
		topicGone = *about == ""
	}

	if channelUpdateInfo.ChannelArchived {
		dgraphChannel.DeletedAt = &currentTime
	}

	if topicGone {
		_, err = domain.UpdateDgraphChannelTopicGone(ctx, &dgraphChannel)
	} else {
		_, err = CreateOrUpdateDgraphChannel(ctx, &dgraphChannel)
	}

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/UpdateChannelInfo Failed to update channel info in dgraph err: %+v",
			err)

		// Put the Postgres half back. Leaving it made the two stores disagree about a
		// channel's name, privacy or archived state — the API reported failure while Postgres
		// held the new value and Dgraph, which every listing reads, held the old one.
		//
		// The original TODO here said to REMOVE the channel from Postgres. That would have
		// been wrong: this is an update, not a create, so the row existed before and deleting
		// it would destroy a live channel over a failed rename. It is restored, not removed.
		if priorChannel != nil {
			_ = helpers.CompensateOnFailure(ctx, "channel update for "+channelUUID.String(),
				func(undoCtx context.Context) error {
					return domain.RestoreChannelRow(undoCtx, channelUUID,
						priorChannel.Name, priorChannel.IsPrivate,
						channelDeletedAtOrNil(priorChannel.DeletedAt))
				})
		} else {
			helpers.LogErrorWithContext(ctx,
				"business/UpdateChannelInfo channel %s now DIVERGES between postgres and dgraph "+
					"and cannot be reversed: no snapshot was taken", channelUUID)
		}

		return
	}

	// Every gate reads the channel through a cache of it as each person sees
	// it (ChannelBasicInfo); a channel made private kept reading as public
	// to people outside it until that expired. Dropped before anything else,
	// the live-topic recheck below included.
	domain.InvalidateChannelBasicInfo(ctx, channelUUID.String())

	// Made private: anyone still on its live topics who isn't a member loses
	// them (a net under the cut made at each removal).
	if channelUpdateInfo.ChannelPrivate && (priorChannel == nil || !priorChannel.IsPrivate) {
		mqttBusiness.RecheckTopicSubscribers(helpers.GetMqttTopicForChannel(channelUUID.String()))
	}

	// Whether this update brings the channel back from the archive, by
	// whichever route (the restore button, or an edit that clears the
	// archive). Any other update (a rename, a privacy change) leaves its
	// history's marks as they are: each of those cleared the mark over the
	// channel's whole history, a settled update-by-query a time, though there
	// was nothing to clear. A channel whose snapshot didn't load counts as
	// archived, so a restore never leaves its history marked: that costs a
	// clear that changes nothing.
	restored := !channelUpdateInfo.ChannelArchived &&
		(priorChannel == nil || helpers.IsSoftDeleted(&priorChannel.DeletedAt))

	// The marks and the memory cascades run in the background, each channel's
	// in the order it was archived and restored (channelSearchMarks).
	chID := channelUUID.String()
	var deletedAt *int64 = nil
	switch {
	case channelUpdateInfo.ChannelArchived:
		deletedAt = helpers.Int64Pointer(currentTime.Unix())
		// The history stays searchable for the people in the channel, marked
		// Archived; it was marked deleted, out of everyone's search.
		channelSearchMarks.Go(chID, "channel.search-mark", func() { markInSearch(chID, true) })
		// Cascade the archive into the memory layer by SCOPE so every fact
		// derived from this channel (worker-extracted scope-keyed items AND
		// manual captures) stops surfacing as AI-queryable memory. Reversible
		// by the restore below.
		channelMemoryCascades.Go(chID, "channel.memory-archive", func() {
			ai.ArchiveMemoryByScope(context.Background(), memoryModels.ScopeRef{ChannelUUID: chID})
		})
		go webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "channel.archived", map[string]interface{}{
			"channel_id":   channelUpdateInfo.ChannelUuid,
			"channel_name": channelUpdateInfo.ChannelName,
		})
	case restored:
		// Back from the archive: the mark goes, and history an archive made
		// before the mark existed (marked deleted by the cascade) comes back.
		channelSearchMarks.Go(chID, "channel.search-unmark", func() { markInSearch(chID, false) })
		// Revive the memory items the archive cascade removed for this channel
		// (never items a user independently deleted).
		channelMemoryCascades.Go(chID, "channel.memory-restore", func() {
			ai.RestoreMemoryByScope(context.Background(), memoryModels.ScopeRef{ChannelUUID: chID})
		})
	}

	go domain.UpdateChannelInOpenSearch(&openSearchStruct.OpenSearchChannel{
		Uuid:             channelUpdateInfo.ChannelUuid,
		ChannelName:      channelUpdateInfo.ChannelName,
		ChannelDeletedAt: deletedAt,
	})

	// Persist the announcement (post-policy) setting in the same request so
	// the edit dialog saves everything atomically (one API call). Empty means
	// "leave untouched" — callers that don't manage the policy are unaffected.
	if channelUpdateInfo.PostPolicy != "" {
		if channelUpdateInfo.PostPolicy != ChannelPostPolicyEveryone && channelUpdateInfo.PostPolicy != ChannelPostPolicyAdminsOnly {
			return fmt.Errorf("invalid post policy")
		}
		if perr := domain.SetChannelPostPolicy(ctx, channelUUID, channelUpdateInfo.PostPolicy); perr != nil {
			helpers.LogErrorWithContext(ctx,
				"business/UpdateChannelInfo Failed to set post policy err: %+v", perr)
			return perr
		}
	}

	// Notify members live so the composer/header/archived-state update
	// without a manual refresh.
	updateAction := ChannelUpdateActionUpdated
	if channelUpdateInfo.ChannelArchived {
		updateAction = ChannelUpdateActionArchived
	}
	NotifyChannelUpdated(channelUpdateInfo.ChannelUuid, updateAction)

	return
}

// TakenChannelNames is which of these channel names are taken.
func TakenChannelNames(ctx context.Context, names []string) (map[string]bool, error) {
	return domain.TakenChannelNames(ctx, names)
}

func CheckIfChannelExist(ctx context.Context, channelHandle *string) (exist bool, err error) {

	exist, err = domain.CheckIfChannelExist(ctx, channelHandle)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/CheckIfChannelExist Failed to check channel by ch_name err: %+v",
			err)
		return
	}

	return
}

func GetDgraphChannelInfoByUUIDAndModeratorInfo(ctx context.Context, channelUUID uuid.UUID, userUUID uuid.UUID, userDgraphUUID string, userModeratorUUID string) (channelInfo *dgraphStruct.DgraphChannel, err error) {

	channelInfo, err = domain.GetDgraphChannelInfoByUUIDAndModeratorInfo(ctx, channelUUID.String(), userDgraphUUID, userModeratorUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetDgraphChannelInfoByUUIDAndModeratorInfo Failed to get channel info by channel uuid err: %+v",
			err)
		return
	}

	return
}

func GetDgraphChannelInfoByUUIDAndMemberInfo(ctx context.Context, channelUUID uuid.UUID, userDgraphUUID string, userMemberUUID string) (channelInfo *dgraphStruct.DgraphChannel, err error) {

	channelInfo, err = domain.GetDgraphChannelInfoByUUIDAndMemberInfo(ctx, channelUUID.String(), userDgraphUUID, userMemberUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetDgraphChannelInfoByUUIDAndMemberInfo Failed to get channel info by channel uuid err: %+v",
			err)
		return
	}

	return
}

// MarkChannelSeen advances the user's last-seen marker for a channel WITHOUT
// fetching channel info. This is the in-session "I've read everything here"
// path: the FE calls it when the user leaves a channel (page unmount /
// channelId change) so messages that arrived while they were actively viewing
// (bot replies, other members) do not resurrect the unread badge on the next
// channel-list refetch. It reuses the same last-seen primitive that channel
// open and posting already advance, so the unread count (computed as
// COUNT(posts created_at > user_last_seen)) collapses to zero consistently.
func MarkChannelSeen(ctx context.Context, userID uuid.UUID, channelUUID uuid.UUID) (err error) {
	err = business.CreateOrUpdateLastSeenChannel(ctx, userID, channelUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/MarkChannelSeen Failed to advance last seen channel err: %+v",
			err)
		return
	}
	return
}

func GetChannelRecordingTranscript(ctx context.Context, channelUUID uuid.UUID, userDgraphUUID string, egressId string, pageIndex int, pageSize int) (dgraphChannel *dgraphStruct.DgraphChannel, err error) {
	dgraphChannel, err = domain.GetChannelRecordingTranscript(ctx, channelUUID.String(), userDgraphUUID, egressId, pageIndex, pageSize)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetChannelRecordingTranscript Failed to get channel recording transcript by channel uuid err: %+v",
			err,
		)
		return
	}

	return
}

// ErrNotFound is GetBasicDgraphChannelInfoByUUID's error for a channel that
// doesn't exist, as opposed to one the graph couldn't be asked about.
var ErrNotFound = dgraphChannelModels.ErrNotFound

func GetBasicDgraphChannelInfoByUUID(ctx context.Context, channelUUID uuid.UUID, userDgraphUUID string) (channelInfo *dgraphStruct.DgraphChannel, err error) {

	channelInfo, err = domain.GetBasicDgraphChannelInfoByUUID(ctx, channelUUID.String(), userDgraphUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetBasicDgraphChannelInfoByUUID Failed to get channel info by channel uuid err: %+v",
			err)
		return
	}

	return
}

// ChannelPostPolicyEveryone / AdminsOnly are the supported posting policies.
const (
	ChannelPostPolicyEveryone   = "everyone"
	ChannelPostPolicyAdminsOnly = "admins_only"
)

// ErrInvalidPostPolicy is a posting policy that is neither of the two: the
// caller's to fix, unlike a write that failed.
var ErrInvalidPostPolicy = errors.New("invalid post policy")

// SetChannelPostPolicy sets a channel's posting policy (announcement mode).
// Validates the value; persists to Postgres + Dgraph + cache via the domain.
func SetChannelPostPolicy(ctx context.Context, channelUUID uuid.UUID, policy string) error {
	if policy != ChannelPostPolicyEveryone && policy != ChannelPostPolicyAdminsOnly {
		return ErrInvalidPostPolicy
	}
	if err := domain.SetChannelPostPolicy(ctx, channelUUID, policy); err != nil {
		return err
	}
	// Live-update members so the composer flips to/from the announcement
	// read-only notice without a manual refresh.
	NotifyChannelUpdated(channelUUID.String(), ChannelUpdateActionPostPolicy)
	return nil
}

// GetChannelAITokenCap returns a channel's per-day AI token cap (0 = no cap).
func GetChannelAITokenCap(ctx context.Context, channelUUID uuid.UUID) (int, error) {
	return domain.GetChannelAITokenCap(ctx, channelUUID)
}

// SetChannelAITokenCap sets a channel's per-day AI token cap (0 = no cap),
// the Claude-Tag-style channel-level cost control. Clamped non-negative.
func SetChannelAITokenCap(ctx context.Context, channelUUID uuid.UUID, cap int) error {
	if cap < 0 {
		cap = 0
	}
	return domain.SetChannelAITokenCap(ctx, channelUUID, cap)
}

// GetChannelAIModel returns a channel's pinned default AI model id (nil = no
// override; runs use the agent's pinned model, then the workspace default).
func GetChannelAIModel(ctx context.Context, channelUUID uuid.UUID) (*uuid.UUID, error) {
	return domain.GetChannelAIModel(ctx, channelUUID)
}

// SetChannelAIModel pins a channel's default AI model (or clears it with nil).
// A non-nil model must be a real, usable entry in the admin allowlist — so a
// channel can never be pinned to a disabled/unknown model that would then
// silently fall back — otherwise it is rejected.
func SetChannelAIModel(ctx context.Context, channelUUID uuid.UUID, modelID *uuid.UUID) error {
	if modelID != nil {
		am, err := aiModels.GetAuthorizedModel(ctx, *modelID)
		if err != nil || am == nil || !am.Usable() {
			return fmt.Errorf("that model isn't available — pick an enabled model from the allowlist")
		}
	}
	return domain.SetChannelAIModel(ctx, channelUUID, modelID)
}

func GetBasicChannelAndPostInfoByUUID(ctx context.Context, channelUUID string, postUUID string, userDgraphUUID string) (channelInfo *dgraphStruct.DgraphChannel, err error) {

	channelInfo, err = domain.GetBasicChannelAndPostInfoByUUID(ctx, channelUUID, postUUID, userDgraphUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetBasicChannelAndPostInfoByUUID Failed to get channel info by channel uuid err: %+v",
			err)
		return
	}

	return
}

type RecordingPagination struct {
	Recordings []*dgraphStruct.DgraphRecording `json:"recordings,omitempty"`
	HasMore    bool                            `json:"has_more"`
	IsMember   int                             `json:"is_member"`
}

func GetChannelAllRecordingList(ctx context.Context, channelUUID string, userDgraphUUID string, startDate string, endDate string, pageIndex int, pageSize int) (recordingsPagination RecordingPagination, err error) {
	channelInfo, err := domain.GetChannelAllRecordingList(ctx, channelUUID, userDgraphUUID, startDate, endDate, pageIndex, pageSize)
	if err != nil {
		// ErrNotFound (no channel, or one the reader isn't in) is the route's
		// answer, not a fault; a failed read is logged where it's answered.
		return
	}

	if channelInfo == nil {
		return
	}

	recordingsPagination.IsMember = int(channelInfo.IsMember)

	if len(channelInfo.Recordings) > pageSize {
		recordingsPagination.Recordings = channelInfo.Recordings[:pageSize]
	} else {
		recordingsPagination.Recordings = channelInfo.Recordings
	}

	recordingsPagination.HasMore = len(channelInfo.Recordings) > pageSize

	return
}

func GetDgraphChannelInfoByUUID(ctx context.Context, channelUUID uuid.UUID, userDgraphUUID string) (channelInfo *dgraphStruct.DgraphChannel, err error) {

	channelInfo, err = domain.GetDgraphChannelInfoByUUID(ctx, channelUUID.String(), userDgraphUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetChannelByUUID Failed to get channel info by channel uuid err: %+v",
			err)
		return
	}

	return
}

func GetDgraphChannelInfoByUUIDWithMemberAdminFlag(ctx context.Context, channelUUID uuid.UUID, userDgraphUUID string) (channelInfo *dgraphStruct.DgraphChannel, err error) {

	channelInfo, err = domain.GetDgraphChannelInfoByUUID(ctx, channelUUID.String(), userDgraphUUID)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetDgraphChannelInfoByUUIDWithMemberAdminFlag Failed to get channel info by channel uuid err: %+v",
			err)
		return
	}

	// Each member is an admin when they are among the moderators, by id. The
	// two lists were walked side by side, which held only while both came
	// back in the same order with nobody in one and not the other.
	admins := make(map[string]bool, len(channelInfo.Moderators))
	for _, moderator := range channelInfo.Moderators {
		if moderator != nil {
			admins[moderator.Uuid] = true
		}
	}
	for _, member := range channelInfo.Members {
		if member != nil {
			member.IsAdmin = admins[member.Uuid]
		}
	}

	channelInfo.Moderators = nil

	return
}

func GetChannelListWithMemberFlag(ctx context.Context, userDgraphID string, channelDgraphUIDs []string) (dgraphChannels []*dgraphStruct.DgraphChannel, err error) {
	dgraphChannels, err = domain.GetChannelListWithMemberFlag(ctx, userDgraphID, channelDgraphUIDs)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetChannelListWithMemberFlag Failed to get channels list err: %+v",
			err)
		return
	}

	return
}

// The channel lists below are each one ChannelList query
// (domain/Channel/channelList.go); searchText comes sanitised and
// regex-escaped from the controller, and "" filters nothing.

// GetChannelListWithLatestPostWithUserIdAndSearchText: every channel the
// reader may see, live or archived, whose name holds searchText.
func GetChannelListWithLatestPostWithUserIdAndSearchText(ctx context.Context, userDgraphId string, searchText string, pageIndex int, pageSize int) (channelsInfo []*dgraphStruct.DgraphChannel, totalCount int64, err error) {
	return domain.ChannelList(ctx, userDgraphId, domain.ListOptions{Scope: domain.ListVisible, State: domain.ListAny, Search: searchText, Page: pageIndex, Size: pageSize})
}

// GetAllActiveChannelListWithLatestPost: every live channel the reader may see.
func GetAllActiveChannelListWithLatestPost(ctx context.Context, userDgraphId string, pageIndex int, pageSize int) (channelsInfo []*dgraphStruct.DgraphChannel, totalCount int64, err error) {
	return domain.ChannelList(ctx, userDgraphId, domain.ListOptions{Scope: domain.ListVisible, State: domain.ListActive, Page: pageIndex, Size: pageSize})
}

// GetActiveChannelListWithLatestPostWithUserIdAndSearchText: every live
// channel the reader may see whose name holds searchText.
func GetActiveChannelListWithLatestPostWithUserIdAndSearchText(ctx context.Context, userDgraphId string, searchText string, pageIndex int, pageSize int) (channelsInfo []*dgraphStruct.DgraphChannel, totalCount int64, err error) {
	return domain.ChannelList(ctx, userDgraphId, domain.ListOptions{Scope: domain.ListVisible, State: domain.ListActive, Search: searchText, Page: pageIndex, Size: pageSize})
}

// GetArchivedChannelListWithLatestPostWithUserIdAndSearchText: every archived
// channel the reader may see whose name holds searchText, each saying
// whether the reader may restore it.
func GetArchivedChannelListWithLatestPostWithUserIdAndSearchText(ctx context.Context, userDgraphId string, searchText string, pageIndex int, pageSize int) (channelsInfo []*dgraphStruct.DgraphChannel, totalCount int64, err error) {
	return domain.ChannelList(ctx, userDgraphId, domain.ListOptions{Scope: domain.ListVisible, State: domain.ListArchived, Search: searchText, Page: pageIndex, Size: pageSize})
}

// GetUserArchivedChannelListWithLatestPost: the reader's own archived
// channels, each saying whether the reader may restore it.
func GetUserArchivedChannelListWithLatestPost(ctx context.Context, userDgraphId string, userID uuid.UUID, pageIndex int, pageSize int) (channelsInfo []*dgraphStruct.DgraphChannel, totalCount int64, err error) {
	return domain.ChannelList(ctx, userDgraphId, domain.ListOptions{Scope: domain.ListMine, State: domain.ListArchived, Page: pageIndex, Size: pageSize})
}

// GetUserActiveChannelListWithLatestPost: the reader's own live channels
// (the sidebar's), each with its unread post count.
func GetUserActiveChannelListWithLatestPost(ctx context.Context, userDgraphId string, userID uuid.UUID, pageIndex int, pageSize int) (channelsInfo []*dgraphStruct.DgraphChannel, totalCount int64, err error) {
	channelsInfo, totalCount, err = domain.ChannelList(ctx, userDgraphId, domain.ListOptions{Scope: domain.ListMine, State: domain.ListActive, Page: pageIndex, Size: pageSize})
	if err != nil {
		return
	}

	pageChannels := make([]string, 0, len(channelsInfo))
	for _, ch := range channelsInfo {
		if ch != nil {
			pageChannels = append(pageChannels, ch.Uuid)
		}
	}
	err, channelPostCount := postDomain.GetLatestPostInChannelCountByUserID(ctx, userID, pageChannels)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/GetUserActiveChannelListWithLatestPost Failed to post count for channels err: %+v",
			err)
		return
	}

	for ind := range channelsInfo {
		if channelsInfo[ind] == nil {
			continue
		}
		if count, ok := channelPostCount[channelsInfo[ind].Uuid]; ok {
			channelsInfo[ind].UnreadPostCount = count.PostCount
		}
	}

	return
}

func CreateOrUpdateDgraphChannel(ctx context.Context, dgraphChannel *dgraphStruct.DgraphChannel) (channelUid string, err error) {

	channelUid, err = domain.CreateOrUpdateDgraphChannel(ctx, dgraphChannel)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/CreateOrUpdateDgraphChannel Failed to create/update channel err: %+v",
			err)
		return
	}

	return
}

// KeepsAnAdmin is whether the channel would still have an admin if who (by
// uuid) were no longer one: they leave it, are removed, or step down. It
// mustn't be left with none, or nobody could add its members, or make anyone
// an admin, again; since its creator may leave, any admin can be its last.
// readerUID is the person asking, as the channel is read for them.
//
// It's read before the change, as the rest of the change's rules are: two
// admins stepping down in the same moment could still both pass.
func KeepsAnAdmin(ctx context.Context, channelUUID uuid.UUID, readerUID, who string) (bool, error) {
	ch, err := domain.GetDgraphChannelInfoByUUID(ctx, channelUUID.String(), readerUID)
	if err != nil {
		return false, err
	}
	isAdmin := false
	for _, m := range ch.Moderators {
		switch {
		case m == nil || m.Uuid == "":
		case strings.EqualFold(m.Uuid, who):
			isAdmin = true
		default:
			return true, nil
		}
	}
	return !isAdmin, nil
}

// DeleteChannelModeratorEdge demotes a channel admin. channelUUID is required
// for cache invalidation: ch_is_admin is cached per viewer, and the admins_only
// post gate reads it, so a demotion that skipped the purge left the demoted
// person posting in an announcement channel for the rest of the TTL.
func DeleteChannelModeratorEdge(ctx context.Context, channelDgraphUID string, userDgraphUID string, channelUUID string) (err error) {

	err = conversationDomain.Demote(ctx, conversationDomain.KindChannel, channelUUID, userDgraphUID, func() error { return domain.DeleteChannelModeratorEdge(ctx, channelDgraphUID, userDgraphUID) })

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/DeleteChannelModeratorEdge Failed to remove channel moderator err: %+v",
			err)
		return
	}

	domain.InvalidateChannelBasicInfo(ctx, channelUUID)

	return
}

// AddChannelModeratorEdge makes u (their graph node, as read with the
// channel: uid, uuid, name and whether they are a bot, from outside or
// deactivated) one of the channel's managers. A manager is a live member of
// the workspace (principalBusiness.MayBeGiven, asked before the edge is
// written): someone deactivated is refused with a 409 in words that say so,
// and someone from outside or a bot with principalBusiness.ErrNotAMember.
func AddChannelModeratorEdge(ctx context.Context, channelUUID string, u *dgraphStruct.DgraphUser) (err error) {
	if err = principalBusiness.MayBeGiven(ctx, u, principalBusiness.Promoted); err != nil {
		return err
	}
	userUUID := u.Uid
	dgraphChannel := dgraphStruct.DgraphChannel{
		Uid:   "uid(ch)",
		DType: []string{"Channel"},
		Uuid:  channelUUID,
		Moderators: []*dgraphStruct.DgraphUser{{
			Uid:   userUUID,
			DType: []string{"User"},
		}},
	}

	_, err = CreateOrUpdateDgraphChannel(ctx, &dgraphChannel)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/UpdateChannelName Failed to add channel moderator in dgraph err: %+v",
			err)

		return
	}
	conversationDomain.Promoted(ctx, conversationDomain.KindChannel, channelUUID, userUUID)

	NotifyChannelUpdated(channelUUID, ChannelUpdateActionModerators)

	return
}

func AddChannelMemberEdge(ctx context.Context, channelUUID uuid.UUID, userDgraphInfo *dgraphStruct.DgraphUser, newMemberUUID uuid.UUID) (err error) {

	dgraphChannel := dgraphStruct.DgraphChannel{
		Uid:   "uid(ch)",
		DType: []string{"Channel"},
		Uuid:  channelUUID.String(),
		Members: []*dgraphStruct.DgraphUser{{
			Uid:   userDgraphInfo.Uid,
			DType: []string{"User"},
			Channels: []*dgraphStruct.DgraphChannel{{
				Uid: "uid(ch)",
			}},
		}},
	}

	_, err = CreateOrUpdateDgraphChannel(ctx, &dgraphChannel)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/AddChannelMemberEdge Failed to add channel member in dgraph err: %+v",
			err)

		return
	}

	// Joined, added, or let in by a default channel: their cached profile
	// still lists the channels they had, and search, the AI's reach and slash
	// commands are scoped by it, so the channel's history stayed out of their
	// search for up to the hour it's kept. Synchronously, before the answer.
	userDomain.InvalidateUserMemberships(ctx, newMemberUUID.String())
	conversationDomain.Added(ctx, conversationDomain.KindChannel, channelUUID.String(), conversationDomain.RoleMember, newMemberUUID.String())

	// update channel last seen
	err = business.CreateOrUpdateLastSeenChannel(ctx, newMemberUUID, channelUUID)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/AddChannelMemberEdge Failed to create entry in last seen channel err: %+v",
			err)
		return
	}

	go userChannelNotificationBusiness.CreateChannelNotificationType(userDgraphInfo.Uuid, channelUUID.String(), userChannelNotificationBusiness.DefaultLevel)

	if helpers.IsBulkImport(ctx) {
		// Skip the user.joined webhook fan-out during a bulk Slack
		// import. Adding 200 users to 50 channels would otherwise
		// dispatch 10k webhook events for historical membership.
		return
	}

	// Joined, added by an admin or by a default channel on the way in: the
	// new member's open apps hold no topic of this channel yet. The members
	// already there hear of it on the channel's own topic, below.
	go mqttBusiness.PublishConversationAccess(mqttStruct.CONVERSATION_KIND_CHANNEL, channelUUID.String(), mqttStruct.CONVERSATION_ADDED, newMemberUUID.String())

	go webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "user.joined", map[string]interface{}{
		"user_id":    userDgraphInfo.Uuid,
		"channel_id": channelUUID.String(),
	})

	NotifyChannelUpdated(channelUUID.String(), ChannelUpdateActionMemberAdded)

	return
}

// The steps of taking someone out of a channel, as seams for the unit tests.
var (
	removeFromConversation = conversationDomain.Remove
	retireLevel            = userChannelNotificationBusiness.RetireLevel
	putBackLevel           = userChannelNotificationBusiness.PutBackLevel
	dropMemberEdge         = domain.DeleteChannelMemberEdge
	tellRemoved            = memberRemoved
)

// DeleteChannelMemberEdge takes a person out of a channel. Their level row
// goes in the same write step as the graph edge, so once this answers
// Members() no longer counts them and nothing about the channel is sent to
// them. The row goes first: when it can't, the graph is never touched and
// they stay a member, row and all; when the graph then refuses, the row is
// put back as it was.
func DeleteChannelMemberEdge(ctx context.Context, channelDgraphUID string, userDgraphUID string, memberUUID string, channelUUID string) (err error) {

	err = removeFromConversation(ctx, conversationDomain.KindChannel, channelUUID, []string{memberUUID}, func() error {
		was, err := retireLevel(ctx, memberUUID, channelUUID)
		if err != nil {
			return err
		}
		if err := dropMemberEdge(ctx, channelDgraphUID, userDgraphUID); err != nil {
			// Even when the graph failed because the call's ctx is gone.
			if perr := putBackLevel(context.WithoutCancel(ctx), was); perr != nil {
				helpers.LogErrorWithContext(ctx, "business/DeleteChannelMemberEdge could not put their level row back: %+v", perr)
			}
			return err
		}
		return nil
	})

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/DeleteChannelMemberEdge Failed to remove channel member err: %+v",
			err)
		return
	}

	tellRemoved(ctx, channelUUID, memberUUID, userDgraphUID)
	return
}

// memberRemoved is what follows a removal the graph took: caches, the broker,
// webhooks, open apps and the channel's call.
func memberRemoved(ctx context.Context, channelUUID, memberUUID, userDgraphUID string) {
	// Before any of the best-effort fan-out below, and synchronously: until this
	// runs, every permission gate still reads a cached "yes", and search still
	// covers the channel for them.
	domain.InvalidateChannelBasicInfo(ctx, channelUUID)
	userDomain.InvalidateUserMemberships(ctx, memberUUID)
	// And the broker: their open apps hold this channel's topics, and the
	// broker never asks again about a topic a client holds.
	mqttBusiness.DropConversation(mqttStruct.CONVERSATION_KIND_CHANNEL, channelUUID, memberUUID)

	go webhookBusiness.DispatchEvent(context.WithoutCancel(ctx), "user.left", map[string]interface{}{
		"user_id":    memberUUID,
		"channel_id": channelUUID,
	})

	NotifyChannelUpdated(channelUUID, ChannelUpdateActionMemberLeft)

	// Out of the channel is out of its call. Their call token opens the room
	// named after the channel, and nothing used to put them out of it.
	helpers.GoSafeNamed("channel.leave-call", func() {
		err := LiveKitBusiness.RemoveFromCall(context.WithoutCancel(ctx), channelUUID, userDgraphUID, LiveKitBusiness.Remover{}, LiveKitBusiness.RemovedNotAMember)
		if err != nil && !errors.Is(err, LiveKitBusiness.ErrNotInCall) {
			helpers.LogErrorWithContext(ctx, "business/DeleteChannelMemberEdge could not put them out of the channel's call: %+v", err)
		}
	})
}

// AddChannelBotMemberEdge makes a bot principal (an AI agent's bot user) a real
// member of a channel (the ch_members edge), so "the AI is in this channel" is
// a true, queryable fact and the agent shows in the roster. It mirrors
// AddChannelMemberEdge but WITHOUT the human-onboarding side effects: no
// user.joined webhook (a bot joining must never trigger event-agents — that
// would be a cascade), and no last-seen / notification-type seeding (a
// non-login principal never reads or is notified). It still emits a
// channel-updated nudge so open clients revalidate. Idempotent.
func AddChannelBotMemberEdge(ctx context.Context, channelUUID uuid.UUID, botDgraphUID string) (err error) {
	if botDgraphUID == "" {
		return
	}
	dgraphChannel := dgraphStruct.DgraphChannel{
		Uid:   "uid(ch)",
		DType: []string{"Channel"},
		Uuid:  channelUUID.String(),
		Members: []*dgraphStruct.DgraphUser{{
			Uid:      botDgraphUID,
			DType:    []string{"User"},
			Channels: []*dgraphStruct.DgraphChannel{{Uid: "uid(ch)"}},
		}},
	}
	if _, err = CreateOrUpdateDgraphChannel(ctx, &dgraphChannel); err != nil {
		helpers.LogErrorWithContext(ctx, "business/AddChannelBotMemberEdge failed: %+v", err)
		return
	}
	conversationDomain.AddedByUID(ctx, conversationDomain.KindChannel, channelUUID.String(), conversationDomain.RoleMember, botDgraphUID)
	NotifyChannelUpdated(channelUUID.String(), ChannelUpdateActionMemberAdded)
	return
}

// RemoveChannelBotMemberEdge removes a bot principal from a channel's members.
// Idempotent; resolves the channel's Dgraph uid first (membership deletion is
// keyed on node uids).
func RemoveChannelBotMemberEdge(ctx context.Context, channelUUID uuid.UUID, botDgraphUID string) (err error) {
	if botDgraphUID == "" {
		return
	}
	channelInfo, cerr := GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, botDgraphUID)
	if cerr != nil || channelInfo == nil || channelInfo.Uid == "" {
		if cerr != nil {
			helpers.LogErrorWithContext(ctx, "business/RemoveChannelBotMemberEdge channel lookup failed: %+v", cerr)
		}
		return cerr
	}
	if err = conversationDomain.RemoveByUID(ctx, conversationDomain.KindChannel, channelUUID.String(), []string{botDgraphUID}, func() error { return domain.DeleteChannelMemberEdge(ctx, channelInfo.Uid, botDgraphUID) }); err != nil {
		helpers.LogErrorWithContext(ctx, "business/RemoveChannelBotMemberEdge failed: %+v", err)
		return
	}
	domain.InvalidateChannelBasicInfo(ctx, channelUUID.String())
	NotifyChannelUpdated(channelUUID.String(), ChannelUpdateActionMemberLeft)
	return
}

// Channel-update action labels published over MQTT so members revalidate
// their cached channel state in real time. Advisory only — the FE revalidates
// on any action value.
const (
	ChannelUpdateActionUpdated     = "updated"
	ChannelUpdateActionArchived    = "archived"
	ChannelUpdateActionUnarchived  = "unarchived"
	ChannelUpdateActionPostPolicy  = "post_policy"
	ChannelUpdateActionMemberAdded = "member_added"
	ChannelUpdateActionMemberLeft  = "member_removed"
	ChannelUpdateActionModerators  = "moderators_changed"
)

// NotifyChannelUpdated pushes a lightweight "this channel changed" signal to
// all members currently subscribed to the channel's message topic. Callers in
// the controller layer use this after a successful mutation that lacks the
// channel UUID at the business layer (e.g. moderator removal).
func NotifyChannelUpdated(channelUUID string, action string) {
	helpers.GoSafeNamed("mqttBusiness.PublishChannelUpdate", func() { mqttBusiness.PublishChannelUpdate(channelUUID, action) })
}

func PublishTypingInChannel(userInfo *dgraphStruct.DgraphUser, channelId string) {
	mqttChannelTyping := mqttStruct.MqttChannelTyping{
		UserName:    userInfo.DisplayName(),
		UserUUID:    userInfo.Uuid,
		ChannelUuid: channelId,
	}

	if userInfo.ProfileKey != nil {
		mqttChannelTyping.UserProfile = *userInfo.ProfileKey
	}
	helpers.GoSafeNamed("mqttBusiness.PublishChannelTyping", func() { mqttBusiness.PublishChannelTyping(&mqttChannelTyping, channelId) })
}

func MakeVideoChannelCall(ctx context.Context, channelDraphInfo *dgraphStruct.DgraphChannel, userDraphInfo *dgraphStruct.DgraphUser, isAdmin bool, language string) (token string, alreadyExisted bool, err error) {

	token, alreadyExisted, err = LiveKitBusiness.CreateRoomAndGetToken(ctx, channelDraphInfo.Uuid, userDraphInfo, isAdmin, language)

	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"business/MakeVideoChannelCall Failed to make video call post err: %+v",
			err)

		return
	}

	// Its pushes and its call dot wait for the first person to really join
	// (callStartedPush.go).
	return
}

func PublishChannelCallStop(channelId string) {
	mqttChannelCall := mqttStruct.MqttChannelCall{
		CallActive:  mqttStruct.MESSAGE_CALL_INACTIVE,
		ChannelUUID: channelId,
	}

	helpers.GoSafeNamed("mqttBusiness.PublishChannelCall", func() { mqttBusiness.PublishChannelCall(&mqttChannelCall, channelId) })
}

// tellCall is the router's notice of a call in a channel (business/Notify
// Tell, with cause chat.call: of those its invite names (mentions), whoever
// is in it, at all or mention (V-1419), by push and desktop notice, each
// recorded once), answering whom it told and whom its push reaches now. The
// router can't be imported here (it reads business/Reach, which reads this
// package), so business/Post gives it at init (TellCallsWith); until then
// nobody is told.
var tellCall = func(context.Context, string, string, string, []string, map[string]string) (told, pushed []string) {
	return nil, nil
}

// TellCallsWith gives this package the router's call notice.
func TellCallsWith(tell func(ctx context.Context, eventID, channelID, actor string, mentions []string, push map[string]string) (told, pushed []string)) {
	tellCall = tell
}

// TellCallInvite tells those a channel call's invite names (V-1436, from
// business/Chat's ring) that caller rings them, through the one door
// (tellCall, under the call's ring id, so an invite after the first tells
// nobody twice), and emails, of those it told, the ones first rung now. Its
// push says caller started the call when they did (started), else that they
// invite. It answers who of named its push reaches now by the router's plan,
// whom the ring is loud for.
func TellCallInvite(ctx context.Context, ring, channelID string, caller *dgraphStruct.DgraphUser, named, first []string, started bool) []string {
	id, err := uuid.Parse(channelID)
	if err != nil || caller == nil || len(named) == 0 {
		return nil
	}
	ch, err := domain.GetChannelInfoByUUID(ctx, id)
	if err != nil || ch == nil {
		helpers.LogErrorWithContext(ctx, "business/Channel could not read the channel whose call rings (%s): %+v", channelID, err)
		return nil
	}
	icon := userBusiness.GetSignedProfileURL(ctx, caller.ProfileKey)
	told, pushed := tellCall(ctx, ring, channelID, caller.Uuid, named, map[string]string{
		firebaseInit.FIREBASE_PUSH_DATA_TYPE:     firebaseInit.FIREBASE_PUSH_DATA_TYPE_CHANNEL_CALL,
		firebaseInit.FIREBASE_PUSH_DATA_TYPE_ID:  channelID,
		firebaseInit.FIREBASE_PUSH_DATA_TITLE:    fmt.Sprintf("#%s - %s", ch.Name, caller.DisplayName()),
		firebaseInit.FIREBASE_PUSH_DATA_BODY:     callInviteBody(started),
		firebaseInit.FIREBASE_PUSH_DATA_USERNAME: caller.DisplayName(),
		firebaseInit.FIREBASE_PUSH_DATA_ICON:     icon,
	})
	var mail []string // of those told, the ones rung for the first time
	for _, who := range told {
		if slices.ContainsFunc(first, func(f string) bool { return strings.EqualFold(f, who) }) {
			mail = append(mail, who)
		}
	}
	if len(mail) > 0 {
		// Email stays the site's.
		notificationBusiness.DispatchChannelCall(caller.Uuid, caller.DisplayName(), icon, channelID, ch.Name, mail)
	}
	return pushed
}

// callInviteBody is a channel call invite's push text (mobile and desktop
// show it): its starter's "started call", anyone else's invite. Pure.
func callInviteBody(started bool) string {
	if started {
		return "started call"
	}
	return "invites you to a huddle"
}

// GetDiscoverableChannels is a page of the public channels the person could
// join and isn't in, by name, searched on the server (domain).
func GetDiscoverableChannels(ctx context.Context, userDgraphId string, searchText string, pageIndex int, pageSize int) ([]*dgraphStruct.DgraphChannel, int64, error) {
	return domain.GetDiscoverableChannels(ctx, userDgraphId, searchText, pageIndex, pageSize)
}

// ErrExternalMember is a channel's refusal of anyone from outside the
// workspace, a bot included (an app's bot never holds a person's place),
// answered 400 "Cannot add external users to channels". It is
// principalBusiness.ErrNotAMember, so errors.Is holds for either.
var ErrExternalMember = principalBusiness.ErrNotAMember

// MayAdd is whether u may be added to a channel: the one check,
// principalBusiness.MayBeGiven, as a place (principalBusiness.Added): nil for
// a live member, ErrExternalMember for someone from outside or a bot, and for
// someone deactivated a 409 ("Sam Rivera can't be added: their account is
// deactivated.").
func MayAdd(ctx context.Context, u *dgraphStruct.DgraphUser) error {
	return principalBusiness.MayBeGiven(ctx, u, principalBusiness.Added)
}
