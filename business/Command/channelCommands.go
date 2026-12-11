package business

// Slack's channel commands: /join /leave /invite /topic /rename /archive
// /mute, typed in a channel's composer. Each one calls the business path its
// button calls (business/Channel buttons.go), so it is refused to whoever
// the button is refused to, by the same check. The reply is the invoker's
// alone: what happened, or what stood in the way; everyone else sees the
// line the change writes in the channel's history (channelEvents.go).

import (
	"context"
	"errors"
	"fmt"
	"strings"

	adapter "github.com/akashc777/OneCamp/adapter/Channel"
	commandAdapter "github.com/akashc777/OneCamp/adapter/Command"
	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	channelBusiness "github.com/akashc777/OneCamp/business/Channel"
	channelDomain "github.com/akashc777/OneCamp/domain/Channel"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	postgressStruct "github.com/akashc777/OneCamp/models/postgres"
	"github.com/google/uuid"
)

func init() {
	Register("join", handleJoin)
	Register("leave", handleLeave)
	Register("invite", handleInvite)
	Register("topic", handleTopic)
	Register("rename", handleRename)
	Register("archive", handleArchive)
	Register("mute", handleMute)
}

// inChannel is the channel the command was typed in, or the reply saying
// the command is a channel's.
func inChannel(cc CommandContext) (uuid.UUID, *commandAdapter.CommandResponse) {
	if cc.ChannelID == nil {
		return uuid.Nil, errorResponse("Use `/%s` in a channel.", cc.Command)
	}
	return *cc.ChannelID, nil
}

// channelName is how a reply names the channel: as its history lines do.
func channelName(ch *dgraphStruct.DgraphChannel) string {
	if ch == nil || ch.Name == "" {
		return "this channel"
	}
	return "#" + ch.Name
}

// couldnt is the reply to a path that failed rather than refused: a
// refusal the route answers as one says why; anything else is logged.
func couldnt(ctx context.Context, cc CommandContext, err error, what string) *commandAdapter.CommandResponse {
	var r *helpers.Refusal
	if errors.As(err, &r) && r.Msg != "" {
		return errorResponse("%s", r.Msg)
	}
	logErr(ctx, "channelCommands:"+cc.Command, err)
	return errorResponse("Couldn't %s just now. Try again in a moment.", what)
}

func handleJoin(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	name := strings.TrimPrefix(strings.TrimSpace(cc.Text), "#")
	byName := name != ""
	var channelUUID uuid.UUID
	if byName {
		ch, err := channelDomain.GetChannelByName(ctx, name)
		if err != nil || ch == nil {
			return errorResponse("There's no channel named #%s you can join.", name), nil
		}
		channelUUID = ch.Id
	} else {
		id, usage := inChannel(cc)
		if usage != nil {
			return usage, nil
		}
		channelUUID = id
	}
	admin := accessBusiness.SubjectFor(ctx, &cc.User).ActingAdmin()
	ch, err := channelBusiness.Join(ctx, &cc.User, channelUUID, func(chName string, join func() error) error {
		return channelBusiness.JoinAudited(admin, channelBusiness.RecorderAs(ctx), channelUUID.String(), chName, join)
	})
	switch {
	case err == nil:
		return ephemeral(fmt.Sprintf("You joined %s.", channelName(ch))), nil
	// A private channel one is in is one one's already in.
	case errors.Is(err, channelBusiness.ErrAlreadyIn), errors.Is(err, channelBusiness.ErrJoinPrivate) && ch != nil && ch.IsMember == 1:
		return ephemeral(fmt.Sprintf("You're already in %s.", channelName(ch))), nil
	// By name, a private channel one isn't in is one there isn't.
	case byName && (errors.Is(err, channelBusiness.ErrJoinPrivate) || errors.Is(err, channelBusiness.ErrJoinMissing)):
		return errorResponse("There's no channel named #%s you can join.", name), nil
	case errors.Is(err, channelBusiness.ErrJoinPrivate), errors.Is(err, channelBusiness.ErrJoinArchived), errors.Is(err, channelBusiness.ErrJoinMissing):
		return errorResponse("%s", err.Error()), nil
	}
	return couldnt(ctx, cc, err, "join "+channelName(ch)), nil
}

func handleLeave(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	channelUUID, usage := inChannel(cc)
	if usage != nil {
		return usage, nil
	}
	ch, err := channelBusiness.RemoveMember(ctx, &cc.User, channelUUID, cc.User.UserDgraphInfo.Uuid, channelBusiness.RecorderAs(ctx))
	switch {
	case err == nil:
		return ephemeral(fmt.Sprintf("You left %s.", channelName(ch))), nil
	case errors.Is(err, channelBusiness.ErrNotInChannel):
		return errorResponse("You're not in %s.", channelName(ch)), nil
	case errors.Is(err, channelBusiness.ErrLastAdmin):
		return errorResponse("You're the last admin of %s: make someone else an admin first, so it keeps one.", channelName(ch)), nil
	}
	return couldnt(ctx, cc, err, "leave "+channelName(ch)), nil
}

// leadingMention is the person picked in the composer's list whose shown
// name text starts with, after an "@" (the longest such name, so "@Ann Lee"
// is Ann Lee and not Ann), and the text after it. mentions is the composer's
// picks, by shown name lower-cased, to user ids; a typed name nobody picked
// is no one.
func leadingMention(text string, mentions map[string]string) (name, id, rest string, ok bool) {
	if !strings.HasPrefix(text, "@") {
		return "", "", text, false
	}
	best, bestKey := "", ""
	for key := range mentions {
		n := strings.TrimSpace(key)
		if n == "" || len(n) <= len(best) || len(text) < 1+len(n) || !strings.EqualFold(text[1:1+len(n)], n) {
			continue
		}
		if after := text[1+len(n):]; after == "" || after[0] == ' ' {
			best, bestKey = n, key
		}
	}
	if best == "" {
		return "", "", text, false
	}
	return text[1 : 1+len(best)], mentions[bestKey], strings.TrimSpace(text[1+len(best):]), true
}

const inviteUsage = "Pick the person from the list as you type: `/invite @name`."

func handleInvite(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	channelUUID, usage := inChannel(cc)
	if usage != nil {
		return usage, nil
	}
	// One person per /invite, as the add button takes one: the mentions are
	// read off the text (no store call), and a second person is refused
	// before anything is read or written.
	var name, id string
	for rest := strings.TrimSpace(cc.Text); rest != ""; {
		who, uid, after, ok := leadingMention(rest, cc.Mentions)
		if !ok {
			return errorResponse("%s", inviteUsage), nil
		}
		if id != "" && uid != id {
			return errorResponse("Add one person at a time: `/invite @name`."), nil
		}
		name, id, rest = who, uid, after
	}
	if id == "" {
		return errorResponse("%s", inviteUsage), nil
	}
	ch, err := channelBusiness.AddMember(ctx, &cc.User, channelUUID, id)
	switch {
	case err == nil:
		return ephemeral(fmt.Sprintf("Added @%s to %s.", name, channelName(ch))), nil
	case errors.Is(err, channelBusiness.ErrMayNotAdd):
		if channelBusiness.IsPrivate(ch) {
			return errorResponse("Only the managers of %s can add people to it.", channelName(ch)), nil
		}
		return errorResponse("Only people in %s can add others to it.", channelName(ch)), nil
	case errors.Is(err, channelBusiness.ErrExternalMember):
		return errorResponse("@%s is a guest from outside the workspace and can't be added.", name), nil
	case errors.Is(err, channelBusiness.ErrNoSuchPerson),
		// The member check's refusal (MayAdd: a 409); a store that failed
		// under it is a failure, and goes to couldnt, which logs it.
		errors.Is(err, channelBusiness.ErrUnassigned) && errors.Is(err, helpers.ErrConflict):
		return errorResponse("@%s can't be added.", name), nil
	}
	return couldnt(ctx, cc, err, "add @"+name+" to "+channelName(ch)), nil
}

// change makes one change to the channel through the edit dialog's path,
// and answers what the command says when it's done or refused.
func change(ctx context.Context, cc CommandContext, what, done string, edit func(*adapter.UpdateChannelInfo)) (*commandAdapter.CommandResponse, error) {
	channelUUID, usage := inChannel(cc)
	if usage != nil {
		return usage, nil
	}
	ch, _, err := channelBusiness.Change(ctx, &cc.User, channelUUID, func(c *dgraphStruct.DgraphChannel) adapter.UpdateChannelInfo {
		form := channelBusiness.AsItIs(c)
		edit(&form)
		return form
	})
	switch {
	case err == nil:
		return ephemeral(fmt.Sprintf(done, channelName(ch))), nil
	case errors.Is(err, channelBusiness.ErrNotManager):
		return errorResponse("Only the managers of %s can %s.", channelName(ch), what), nil
	case errors.Is(err, channelBusiness.ErrDemoSeeded):
		return errorResponse("%s", err.Error()), nil
	}
	return couldnt(ctx, cc, err, what), nil
}

func handleTopic(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	topic := strings.TrimSpace(cc.Text)
	if topic == "" {
		return errorResponse("Say what the topic is: `/topic <new topic>`."), nil
	}
	return change(ctx, cc, "change its topic", "Set the topic of %s.", func(f *adapter.UpdateChannelInfo) { f.ChannelAbout = &topic })
}

func handleRename(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cc.Text), "#"))
	if name == "" {
		return errorResponse("Say what to call it: `/rename <new name>`."), nil
	}
	return change(ctx, cc, "rename it", "Renamed it %s.", func(f *adapter.UpdateChannelInfo) { f.ChannelName = name })
}

func handleArchive(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	return change(ctx, cc, "archive it", "Archived %s. A manager can bring it back from the archived channels.", func(f *adapter.UpdateChannelInfo) { f.ChannelArchived = true })
}

func handleMute(ctx context.Context, cc CommandContext) (*commandAdapter.CommandResponse, error) {
	channelUUID, usage := inChannel(cc)
	if usage != nil {
		return usage, nil
	}
	ch, level, err := channelBusiness.ToggleMute(ctx, &cc.User, channelUUID)
	switch {
	case err == nil && level == postgressStruct.NOTIFICATION_TYPE_BLOCK:
		return ephemeral(fmt.Sprintf("Muted %s: it won't notify you. `/mute` again to unmute it.", channelName(ch))), nil
	case err == nil:
		return ephemeral(fmt.Sprintf("Unmuted %s: it notifies you of %s again.", channelName(ch), levelWords(level))), nil
	case errors.Is(err, channelBusiness.ErrNotMember):
		return errorResponse("You're not in %s.", channelName(ch)), nil
	}
	return couldnt(ctx, cc, err, "mute "+channelName(ch)), nil
}

// levelWords says what a notification level notifies one of.
func levelWords(level string) string {
	if level == postgressStruct.NOTIFICATION_TYPE_MENTION {
		return "mentions of you"
	}
	return "every message"
}
