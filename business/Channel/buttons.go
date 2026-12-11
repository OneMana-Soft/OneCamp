package business

// A channel's buttons (Join, Leave and Remove, Add people, the edit dialog's
// name, topic and archive, the notification level) each have ONE business
// path here, with the check the button has always had: the route behind the
// button and the composer's command (/join /leave /invite /topic /rename
// /archive /mute, business/Command channelCommands.go) both call it, so a
// person the button refuses is refused the command too, by the same check.
// Each path reads the channel once. A refusal is one of the Err* below; a
// read or write that failed is a *Failed naming the stage (errors.Is) and
// keeping the cause the route has always answered with (CauseOf).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	adapter "github.com/akashc777/OneCamp/adapter/Channel"
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	demoGuard "github.com/akashc777/OneCamp/business/DemoGuard"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	userChannelNotificationBusiness "github.com/akashc777/OneCamp/business/UserChannelNotification"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	channelDgraphModels "github.com/akashc777/OneCamp/models/dgraph/Channel"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

var (
	// ErrAlreadyIn: joining a channel one is in changes nothing.
	ErrAlreadyIn = errors.New("You're already in this channel.")
	// ErrNotManager: the change is the channel's managers' (the edit dialog).
	ErrNotManager = errors.New("Only the channel's managers can change it.")
	// ErrDemoSeeded: the demo's own channels stay for every visitor.
	ErrDemoSeeded = errors.New(helpers.DemoSeededMsg)
	// ErrPrivacyAdminOnly: opening a private channel is a workspace admin's.
	ErrPrivacyAdminOnly = errors.New("Only a workspace admin can make a private channel public.")
	// ErrBadName: a new name the one name rule refuses (helpers.IsValidName),
	// as creating a channel and the name row refuse it.
	ErrBadName = &helpers.Refusal{Code: "channel_name", Status: http.StatusBadRequest, Msg: helpers.NameRuleMessage}
	// ErrLongTopic: a new topic over the dialog's MaxTopicRunes.
	ErrLongTopic = &helpers.Refusal{Code: "channel_topic", Status: http.StatusBadRequest,
		Msg: fmt.Sprintf("Keep the topic to %d characters or fewer.", MaxTopicRunes)}
	// ErrMayNotAdd: adding people takes being in a public channel, or
	// managing a private one.
	ErrMayNotAdd = errors.New("Not Authorised")
	// ErrNoSuchPerson: the person to add isn't one.
	ErrNoSuchPerson = errors.New("Failed to add member")
	// ErrCreatorStays: nobody else takes the channel's creator out.
	ErrCreatorStays = errors.New("The channel's creator can't be removed.")
	// ErrMayNotRemove: taking someone else out is the managers'.
	ErrMayNotRemove = errors.New("Only the channel's managers can take someone out.")
	// ErrNotInChannel: who is to leave, or be taken out, isn't in it.
	ErrNotInChannel = errors.New("Failed to remove channel member since given user is not channel member")
	// ErrLastAdmin: leaving would leave the channel with no admin.
	ErrLastAdmin = errors.New("Make someone else an admin first, so the channel keeps one.")
	// ErrNotMember: a notification level is a member's own.
	ErrNotMember = errors.New("Not Authorised")
	// ErrBadLevel: a level that isn't one.
	ErrBadLevel = errors.New("Invalid notification status")

	// The stages a path fails at (a *Failed is one, errors.Is).
	ErrChannelRead = errors.New("couldn't read the channel")
	ErrPersonRead  = errors.New("couldn't read the person")
	ErrUnassigned  = errors.New("the person can't be added")
	ErrWrite       = errors.New("the change didn't take")
)

// Failed is a path that stopped at Stage because of Cause.
type Failed struct{ Stage, Cause error }

func (e *Failed) Error() string {
	if e.Cause == nil {
		return e.Stage.Error()
	}
	return e.Stage.Error() + ": " + e.Cause.Error()
}
func (e *Failed) Is(target error) bool { return target == e.Stage }
func (e *Failed) Unwrap() error        { return e.Cause }

func failed(stage, cause error) error { return &Failed{Stage: stage, Cause: cause} }

// CauseOf is the cause a *Failed keeps (what the route answers with), or err.
func CauseOf(err error) error {
	var f *Failed
	if errors.As(err, &f) {
		return f.Cause
	}
	return err
}

// Recorder writes the audit row for change before it runs, and runs it: no
// record, no action (auditBusiness.Recorded for a route, RecordedAs for a
// command; RecorderAs below).
type Recorder func(action, category, summary string, metadata map[string]interface{}, change func() error) error

// RecorderAs is the Recorder for a change made with no request at hand: its
// rows name the person (or agent) acting in ctx.
func RecorderAs(ctx context.Context) Recorder {
	return func(action, category, summary string, metadata map[string]interface{}, change func() error) error {
		return auditBusiness.RecordedAs(ctx, auditBusiness.ContextPrincipal(ctx, ""), action, category, summary, metadata, change)
	}
}

// JoinAudited runs join, someone joining the channel named name; a
// workspace admin's join (the moderation door V-1163 keeps open) under one
// audit row written first (CR-405 N2).
func JoinAudited(admin bool, record Recorder, channelUUID, name string, join func() error) error {
	if !admin {
		return join()
	}
	return record("channel.admin.join", auditBusiness.CategorySecurity, "Joined a channel as a workspace admin",
		map[string]interface{}{"channel_uuid": channelUUID, "channel_name": name}, join)
}

// Join puts actor in the channel, a live public one (CanJoin); audit wraps
// the write (JoinAudited for the caller's admin and recorder).
func Join(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, audit func(name string, join func() error) error) (*dgraphStruct.DgraphChannel, error) {
	channel, err := GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, actor.UserDgraphInfo.Uid)
	if err != nil {
		return nil, failed(ErrChannelRead, err)
	}
	if refusal := CanJoin(channel); refusal != nil {
		return channel, refusal
	}
	// Someone already in it is in it: no second edge, no second line.
	if channel.IsMember == 1 {
		return channel, ErrAlreadyIn
	}
	if err := audit(channel.Name, func() error {
		return AddChannelMemberEdge(ctx, channelUUID, &actor.UserDgraphInfo, actor.UserPostgresInfo.Id)
	}); err != nil {
		return channel, err
	}
	EmitMembership(ctx, true, channelUUID.String(), actor.UserDgraphInfo.Uuid, actor.UserDgraphInfo.Uuid)
	return channel, nil
}

// AddMember puts one person (a user uuid, as the client sent it, looked up as
// a person before anything is written) in the channel, as actor: a member of
// a public channel, or a manager of a private one. One person per call, the
// button's and /invite's: a channel read, a person read, the one member
// check (MayAdd) and one edge write.
func AddMember(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, person string) (*dgraphStruct.DgraphChannel, error) {
	channel, err := GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, actor.UserDgraphInfo.Uid)
	// A channel that isn't there was a panic (F-15).
	if err == nil && channel == nil {
		err = channelDgraphModels.ErrNotFound
	}
	if err != nil {
		return nil, failed(ErrChannelRead, err)
	}
	private := IsPrivate(channel)
	if (channel.IsMember == 0 && !private) || (channel.IsAdmin == 0 && private) {
		return channel, ErrMayNotAdd
	}
	return channel, addMember(ctx, actor, channelUUID, person)
}

func addMember(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, id string) error {
	memberUUID, err := uuid.Parse(id)
	if err != nil {
		return failed(ErrNoSuchPerson, err)
	}
	person, err := userBusiness.GetDgraphUserInfoByUUID(ctx, id)
	// Only the read's own not-found is someone who isn't anyone; a read that
	// failed is the path's failure, which /invite's couldnt logs.
	switch {
	case errors.Is(err, helpers.ErrNotFound), err == nil && person == nil:
		return failed(ErrNoSuchPerson, err)
	case err != nil:
		return failed(ErrPersonRead, err)
	}
	// The one member check every grant asks (MayAdd): someone from outside
	// or a bot is ErrExternalMember; anyone else it refuses is ErrUnassigned,
	// its refusal kept as the cause the route answers with.
	if err := MayAdd(ctx, person); err != nil {
		if errors.Is(err, ErrExternalMember) {
			return err
		}
		return failed(ErrUnassigned, err)
	}
	if err := AddChannelMemberEdge(ctx, channelUUID, person, memberUUID); err != nil {
		return failed(ErrWrite, err)
	}
	EmitMembership(ctx, true, channelUUID.String(), actor.UserDgraphInfo.Uuid, memberUUID.String())
	return nil
}

// RemoveMember takes who (a user uuid) out of the channel, as actor: anyone
// leaving (who is actor), a manager taking someone out; never the creator by
// someone else, never the channel's last admin. The row record writes first
// is what keeps who took them out, or that they left, and when.
func RemoveMember(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, who string, record Recorder) (*dgraphStruct.DgraphChannel, error) {
	channel, err := GetDgraphChannelInfoByUUIDAndMemberInfo(ctx, channelUUID, actor.UserDgraphInfo.Uid, who)
	if err == nil && channel == nil {
		err = channelDgraphModels.ErrNotFound
	}
	if err != nil {
		return nil, failed(ErrChannelRead, err)
	}
	self := actor.UserDgraphInfo.Uuid == who
	if channel.CreatedBy != nil && channel.CreatedBy.Uuid == who && !self {
		return channel, ErrCreatorStays
	}
	if channel.IsAdmin == 0 && !self {
		return channel, ErrMayNotRemove
	}
	memberUID := ""
	for _, m := range channel.Members {
		if m.Uuid == who {
			memberUID = m.Uid
		}
	}
	if memberUID == "" {
		return channel, ErrNotInChannel
	}
	// Leaving takes an admin's role with them, so the channel keeps one.
	keeps, err := KeepsAnAdmin(ctx, channelUUID, actor.UserDgraphInfo.Uid, who)
	if err != nil {
		return channel, failed(ErrChannelRead, err)
	}
	if !keeps {
		return channel, ErrLastAdmin
	}
	action, summary := "channel.member.remove", "Took someone out of a channel"
	if self {
		action, summary = "channel.member.leave", "Left a channel"
	}
	if err := record(action, auditBusiness.CategorySecurity, summary,
		auditBusiness.MembershipMeta("channel", channel.Uuid, channel.Name, who), func() error {
			return DeleteChannelMemberEdge(ctx, channel.Uid, memberUID, who, channel.Uuid)
		}); err != nil {
		return channel, err
	}
	EmitMembership(ctx, false, channel.Uuid, actor.UserDgraphInfo.Uuid, who)
	return channel, nil
}

// MaxTopicRunes is the most a channel's topic may be, in characters: the edit
// dialog's cap (channelDetailsSheet.tsx), kept by the route and /topic too.
const MaxTopicRunes = 250

// Change saves the edit dialog's change to the channel, as actor, one of its
// managers: edit is the change, given the channel as it is (the dialog sends
// the whole form; a command changes one field of it, AsItIs). Archiving is
// the soft one (UpdateChannelInfo), and never a demo visitor's on the demo's
// own channels; opening a private channel is a workspace admin's. A new name
// or topic keeps the dialog's rules (inputProblem).
func Change(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, edit func(*dgraphStruct.DgraphChannel) adapter.UpdateChannelInfo) (*dgraphStruct.DgraphChannel, *adapter.UpdateChannelInfo, error) {
	channel, err := GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, actor.UserDgraphInfo.Uid)
	if err != nil {
		return nil, nil, failed(ErrChannelRead, err)
	}
	// A channel there isn't is answered as one closed to the asker (V-1163).
	if channel == nil || channel.IsAdmin == 0 {
		return channel, nil, ErrNotManager
	}
	change := edit(channel)
	if err := inputProblem(channel, &change); err != nil {
		return channel, &change, err
	}
	if change.ChannelArchived && demoGuard.KeepsFromVisitor(actor.UserPostgresInfo.EmailID, channel.CreatedAt) {
		return channel, &change, ErrDemoSeeded
	}
	privacy := PrivacyChangeOf(channel, change.ChannelPrivate)
	if !MayChangePrivacy(privacy, actor.UserPostgresInfo.IsAdmin) {
		return channel, &change, ErrPrivacyAdminOnly
	}
	if err := UpdateChannelInfo(ctx, &change, channelUUID); err != nil {
		return channel, &change, err
	}
	// What changed is a line in the channel's history, the audit log's and
	// webhooks' (channelEvents.go).
	EmitChannelChanges(ctx, actor.UserDgraphInfo.Uuid, channel, &change, privacy)
	return channel, &change, nil
}

// inputProblem is the dialog's rules for what change changes: a new name the
// one name rule allows (ErrBadName), a new topic of at most MaxTopicRunes
// (ErrLongTopic). What it leaves as it is isn't checked, so a channel named
// before the rule (an import) still takes a topic from the dialog, which
// sends the whole form. Pure.
func inputProblem(channel *dgraphStruct.DgraphChannel, change *adapter.UpdateChannelInfo) error {
	if change.ChannelName != channel.Name && !helpers.IsValidName(change.ChannelName) {
		return ErrBadName
	}
	if TopicChange(channel, change) != nil && utf8.RuneCountInString(*change.ChannelAbout) > MaxTopicRunes {
		return ErrLongTopic
	}
	return nil
}

// TopicChange is the topic change makes to the channel: nil when it leaves
// the topic as it is (not sent, or sent as it is), else the new topic, ""
// when it removes it. Pure.
func TopicChange(channel *dgraphStruct.DgraphChannel, change *adapter.UpdateChannelInfo) *string {
	if channel == nil || change == nil || change.ChannelAbout == nil || *change.ChannelAbout == channel.About {
		return nil
	}
	return change.ChannelAbout
}

// AsItIs is the edit dialog's form for the channel as it is, for a change to
// one field of it.
func AsItIs(channel *dgraphStruct.DgraphChannel) adapter.UpdateChannelInfo {
	about := channel.About
	return adapter.UpdateChannelInfo{
		ChannelUuid:       channel.Uuid,
		ChannelName:       channel.Name,
		ChannelAbout:      &about,
		ChannelPrivate:    IsPrivate(channel),
		ChannelArchived:   helpers.IsSoftDeleted(channel.DeletedAt),
		ChannelProfileKey: channel.IconObj,
	}
}

// SetLevel sets actor's own notification level in the channel, as a member
// of it (the channel's notification menu).
func SetLevel(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, level string) (*dgraphStruct.DgraphChannel, string, error) {
	return setLevel(ctx, actor, channelUUID, func() string { return level })
}

// ToggleMute mutes the channel for actor, a member, who hasn't muted it, and
// puts a muted one back to the level joining gives
// (userChannelNotificationBusiness.DefaultLevel); it answers the level set.
func ToggleMute(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID) (*dgraphStruct.DgraphChannel, string, error) {
	return setLevel(ctx, actor, channelUUID, func() string {
		if now, _ := userChannelNotificationBusiness.GetNotificationTypeByUserIdAndChannelId(actor.UserDgraphInfo.Uuid, channelUUID.String()); now == postgressStruct.NOTIFICATION_TYPE_BLOCK {
			return userChannelNotificationBusiness.DefaultLevel
		}
		return postgressStruct.NOTIFICATION_TYPE_BLOCK
	})
}

// setLevel sets the level choose picks, once the channel is read and actor
// is in it.
func setLevel(ctx context.Context, actor *userModels.UserInfo, channelUUID uuid.UUID, choose func() string) (*dgraphStruct.DgraphChannel, string, error) {
	channel, err := GetBasicDgraphChannelInfoByUUID(ctx, channelUUID, actor.UserDgraphInfo.Uid)
	if err == nil && channel == nil {
		err = channelDgraphModels.ErrNotFound
	}
	if err != nil {
		return nil, "", failed(ErrChannelRead, err)
	}
	if channel.IsMember == 0 {
		return channel, "", ErrNotMember
	}
	level := choose()
	if level != postgressStruct.NOTIFICATION_TYPE_ALL && level != postgressStruct.NOTIFICATION_TYPE_MENTION && level != postgressStruct.NOTIFICATION_TYPE_BLOCK {
		return channel, "", ErrBadLevel
	}
	if err := userChannelNotificationBusiness.UpdateChannelNotificationType(actor.UserDgraphInfo.Uuid, channelUUID.String(), level); err != nil {
		return channel, "", failed(ErrWrite, err)
	}
	return channel, level, nil
}
