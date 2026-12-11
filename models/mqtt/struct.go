package models

import (
	"encoding/json"
	"time"

	models "github.com/akashc777/OneCamp/models/dgraph"
)

const (
	TYPE_CREATE = iota
	TYPE_UPDATE
	TYPE_DELETE
)

const (
	MESSAGE_POST = iota
	MESSAGE_POST_REACTION
	MESSAGE_POST_COMMENT_REACTION
	MESSAGE_POST_TYPING
	MESSAGE_CHAT
	MESSAGE_CHAT_REACTION
	MESSAGE_CHAT_COMMENT_REACTION
	MESSAGE_CHAT_TYPING
	MESSAGE_POST_COMMENT
	MESSAGE_CHAT_COMMENT
	MESSAGE_USER_EMOJI_STATUS
	MESSAGE_USER_STATUS
	MESSAGE_USER_DEVICE
	MESSAGE_TASK_COMMENT_REACTION
	MESSAGE_TASK_COMMENT
	MESSAGE_DOC_COMMENT
	MESSAGE_DOC_COMMENT_REACTION
	MESSAGE_ACTIVITY
	MESSAGE_CHANNEL_CALL
	MESSAGE_CHAT_CALL
	MESSAGE_GITHUB_SYNC
	MESSAGE_ARCHIVE_JOB_STATUS
	MESSAGE_SLACK_IMPORT_PROGRESS
	MESSAGE_COMMAND_EPHEMERAL
	MESSAGE_AI_NUDGE
	// MESSAGE_CHANNEL_UPDATE notifies channel members that the channel's
	// metadata changed (post policy / archive / name / privacy / membership /
	// moderators) so their cached channel state revalidates live instead of
	// after a manual refresh. Numeric codes are shared with the FE
	// MqttMessageType enum, so only ever APPEND new entries below — never
	// reorder or insert, which would shift existing codes.
	MESSAGE_CHANNEL_UPDATE
	// MESSAGE_TABLE_ROW notifies viewers of a data table that a row was
	// created/updated/deleted, so open grid/board/calendar views update live.
	MESSAGE_TABLE_ROW
	// MESSAGE_AI_PENDING_ACTION notifies the requester that a durable AI write
	// approval was created or resolved, so the in-thread Approve/Deny card
	// appears/updates live (and disappears once resolved on another tab).
	MESSAGE_AI_PENDING_ACTION
	// MESSAGE_AI_AGENT_WORK notifies a surface (the channel thread, chat or task
	// an agent is working on) and the people involved that a durable agent job
	// changed state — started, was asked to stop, finished. It is what lets the
	// in-thread "working… / Stop" strip be live WITHOUT polling: without it every
	// client watching a thread had to ask the API on a timer, which on an
	// installed PWA means waking a phone to re-read a list that rarely changes.
	MESSAGE_AI_AGENT_WORK
	// MESSAGE_SAVED_ITEM_DUE tells a member that something they saved for later
	// has come due, so an open app can say so and move it to the top of Later.
	// MUST stay last (append-only rule above).
	MESSAGE_SAVED_ITEM_DUE
	// A poll's votes or state changed; clients refetch that poll.
	MESSAGE_POLL_UPDATE
	// A member's scheduled message was sent, failed, or changed; an open app
	// refreshes its scheduled list (and the conversation, when it sent).
	MESSAGE_SCHEDULED_MESSAGE
	// A task's dates changed (a timeline move, a panel edit, a dependency
	// moving it along); the project's open boards, lists and timelines show it.
	MESSAGE_TASK_DATES
	// A task's value of a custom field changed; the project's open lists,
	// boards and panels show it.
	MESSAGE_TASK_FIELD
	// Someone in a DM or group chat has seen it up to a time (MqttChatSeen),
	// sent to each other person there who'd see the read receipt.
	MESSAGE_CHAT_SEEN
	// A doc import or export changed state or got further (business/ContentIO's
	// Job), sent to the person who started it.
	MESSAGE_CONTENT_IO_JOB
	// A doc changed in a way its open tabs act on (MqttDocMeta), on the doc's
	// topic: renamed, deleted, restored, moved, its access or lock changed.
	MESSAGE_DOC_META
	// An inbox item of a kind the activity feed has no type of its own for
	// (MqttNotice): a mention in a doc's body, "shared with you", a proposal.
	// Its own message type, so an app from before notices ignores it instead
	// of meeting an activity type it can't draw.
	MESSAGE_NOTICE
	// A conversation became the person's, or stopped being theirs
	// (MqttConversationAccess): a DM or group chat started or joined, a
	// channel made, joined or added to; removed from a channel, or left it.
	// A project made or added to, taken off one, or a team taken off with its
	// projects, the same way: the settings name a project's topic as they do a
	// conversation's. Sent on the person's own activity topic, the one topic a
	// client holds from the start: an open app fetches its topics again and
	// subscribes to the new one, or lets the old one go, without reconnecting.
	MESSAGE_CONVERSATION_ACCESS
	// The desktop app should raise a native notification (MqttDesktopNotice):
	// sent on the recipient's own activity topic by business/Notification's
	// Deliver, beside the push to their devices and decided the same way. The
	// desktop app's webview has no web push, so this is the only way it hears
	// of a message; a browser tab ignores it, having the push.
	MESSAGE_DESKTOP_NOTICE
	// A task changed (MqttTaskChanged), on its project's topic: live task
	// chips and task lists in docs show it (docs C1).
	MESSAGE_TASK_CHANGED
	// A message was pinned to its conversation or unpinned (MqttPin), on the
	// conversation's message topic: open apps show the pin and the pins list
	// (chat B25).
	MESSAGE_PIN
	// A call changed (MqttCallState), on its conversation's topic: it began or
	// ended, someone joined or left, or it was locked, recorded or captioned
	// (business/CallState). The header's faces and the green room show it.
	MESSAGE_CALL_STATE
)

// MESSAGE_PROJECT_STATUSES: a project's statuses, or their order on its board,
// changed (MqttProjectStatuses), on its project's topic: open boards and
// pickers read them again (design/projects-vs-asana-jira/BOARD_COLUMNS_PLAN.md).
// Numbered outright, past MESSAGE_PIN (41, chat) and MESSAGE_CALL_STATE (42,
// calls) at the end of the sequence above. The app has the same number, as
// MqttMessageType.Project_Statuses (webMessageTypes_test.go reads it).
const MESSAGE_PROJECT_STATUSES = 43

// Message types numbered by hand, outside the sequence above: the integrator
// gives each package its number as branches add them in parallel (43 project
// statuses, 44 an invitation accepted, 45 a task's timer, 46 read moved, 47 a
// person's preference), so two branches never take the same one, and a type
// keeps its number whichever lands first. The web app numbers each one it
// hears the same (webMessageTypes_test.go).
const (
	// An invitation was accepted (MqttInvitationAccepted), on the admin
	// broadcast topic: the admin's members and invitations lists show the
	// person joined without a reload.
	MESSAGE_INVITATION_ACCEPTED int8 = 44
	// A person's read marker moved (chat A3): on their own activity topic,
	// {kind, id, unread, first_unread}, so every tab and device they have open
	// moves its line and its counts at once (business/ReadState).
	MESSAGE_READ_MOVED = 46
	// A person changed one of their preferences ({key, value}, business/
	// Preferences), on their own activity topic only: their other devices follow.
	MESSAGE_PREFERENCE = 47
	// An event changed ({event_id, from, to}, business/Calendar head A): told
	// to the activity topics of who may read it, and a project calendar's
	// project topic, so open grids read their range again. Never a title:
	// no more than a busy view shows. Number 48 allotted by INTEGRATOR-106.
	MESSAGE_CALENDAR_LIVE = 48
	// A DM's or a small group's call rings someone, or stops ringing them, or
	// was declined (MqttCallRing, business/Chat callRing.go): on the person's
	// own activity topic, so every device they have open rings and stops
	// together. Number 49 allotted by INTEGRATOR-112.
	MESSAGE_CALL_RING = 49
)

// What MESSAGE_CALL_RING says (business/Chat callRing.go), each naming its
// call (Session): a ring says who calls, where, until when it rings and
// whether without a tone (quiet: the conversation is muted, or the person
// paused); a stop ends the ring on every device (they joined or declined, or
// the call ended); a decline, told to the call's starter alone, says who.
const (
	CallRingRing     = "ring"
	CallRingStop     = "stop"
	CallRingDeclined = "declined"
	// CallRingRinging tells the person ringing who their call rings now
	// (People), and until when.
	CallRingRinging = "ringing"
)

// MqttCallRing is one MESSAGE_CALL_RING.
type MqttCallRing struct {
	State     string            `json:"state"`
	Session   string            `json:"session"`
	Caller    *CallRingPerson   `json:"caller,omitempty"`
	Resource  *CallRingResource `json:"resource,omitempty"`
	RingUntil *time.Time        `json:"ring_until,omitempty"`
	Quiet     bool              `json:"quiet,omitempty"`
	By        *CallRingPerson   `json:"by,omitempty"`
	People    []CallRingPerson  `json:"people,omitempty"`
}

// CallRingPerson is who calls, or who declined: their id, the name people
// see, and their picture's object key.
type CallRingPerson struct {
	UUID    string `json:"uuid"`
	Name    string `json:"name"`
	Profile string `json:"profile,omitempty"`
	// Quiet is someone rung without a tone, in a ringing's People.
	Quiet bool `json:"quiet,omitempty"`
}

// CallRingResource is the DM or group a ringing call is in.
type CallRingResource struct {
	Kind string `json:"kind"`
	UUID string `json:"uuid"`
}

// MqttInvitationAccepted is who accepted their invitation.
type MqttInvitationAccepted struct {
	Email  string `json:"email"`
	UserID string `json:"user_id"`
}

// What MESSAGE_CONVERSATION_ACCESS says: which kind of conversation, or a
// project or team, and whether it was added or dropped.
const (
	CONVERSATION_KIND_CHANNEL = "channel"
	CONVERSATION_KIND_DM      = "dm"
	CONVERSATION_KIND_GROUP   = "group"
	// A project's topic is in the settings as a conversation's is. A team is
	// only ever dropped: taken off a team, a person leaves its projects.
	ACCESS_KIND_PROJECT = "project"
	ACCESS_KIND_TEAM    = "team"

	CONVERSATION_ADDED   = "added"
	CONVERSATION_DROPPED = "dropped"
)

const (
	MESSAGE_ACTIVITY_MENTION  = "MENTION"
	MESSAGE_ACTIVITY_COMMENT  = "COMMENT"
	MESSAGE_ACTIVITY_REACTION = "REACTION"
)

const (
	MESSAGE_CALL_ACTIVE   = true
	MESSAGE_CALL_INACTIVE = false
)

type MqttPost struct {
	Type             int8                       `json:"type"`
	PostUuid         string                     `json:"post_uuid,omitempty"`
	PostHtmlText     string                     `json:"post_html_text,omitempty"`
	PostByUserUuid   string                     `json:"user_uuid,omitempty"`
	PostChannelUuid  string                     `json:"post_channel_uuid,omitempty"`
	PostCreatedAt    *time.Time                 `json:"post_created_at,omitempty"`
	PostUpdatedAt    *time.Time                 `json:"post_updated_at,omitempty"`
	PostFwdPost      *models.DgraphPost         `json:"post_fwd_msg_post,omitempty"`
	PostFwdChat      *models.DgraphChat         `json:"post_fwd_msg_chat,omitempty"`
	PostReplyTo      *models.DgraphPost         `json:"post_reply_to,omitempty"`
	PostByProfileKey *string                    `json:"user_profile_object_key,omitempty"`
	PostByUserName   string                     `json:"user_full_name,omitempty"`
	PostAttachments  []*models.DgraphAttachment `json:"post_attachments,omitempty"`
	// PostByIsBot marks an AI-authored post so the FE renders the "AI" badge
	// live (matching the persisted read path). Append-only field.
	PostByIsBot bool `json:"is_bot,omitempty"`
	// PostKind is "system" for a line the server writes about the
	// conversation, and PostSystem its facts as JSON (business/Conversation
	// systemLine.go), as the post's post_kind and post_system. Append-only.
	PostKind   string `json:"post_kind,omitempty"`
	PostSystem string `json:"post_system,omitempty"`
}

type MqttChannelCall struct {
	CallActive  bool   `json:"call_status"`
	ChannelUUID string `json:"channel_uuid,omitempty"`
}

// MqttChannelUpdate is published on a channel's message topic whenever the
// channel's metadata changes (announcement/post-policy toggle, archive /
// unarchive, name / privacy / about edit, member added / removed, moderator
// added / removed). Subscribers revalidate their cached channel state so the
// composer, header and lists reflect the change without a page refresh.
//
// Action is advisory (for logging/UX); the FE revalidates channel state on any
// value, so adding new actions never requires a coordinated FE release.
type MqttChannelUpdate struct {
	Type        int8   `json:"type"`
	ChannelUUID string `json:"channel_uuid,omitempty"`
	Action      string `json:"action,omitempty"`
}

type MqttChatCall struct {
	CallActive bool   `json:"call_status"`
	GrpId      string `json:"grpId,omitempty"`
}

// MqttCallState is a call as the people of its conversation see it from
// outside (MESSAGE_CALL_STATE): whether it is on, who is in it, and what is
// switched on. People holds the first twelve in the call; Count is them all.
type MqttCallState struct {
	Session       string             `json:"session"`
	ResourceKind  string             `json:"resource_kind"`
	ResourceID    string             `json:"resource_id"`
	Live          bool               `json:"live"`
	StartedAt     time.Time          `json:"started_at"`
	EndedAt       *time.Time         `json:"ended_at,omitempty"`
	People        []MqttCallPerson   `json:"people"`
	Count         int                `json:"count"`
	Locked        bool               `json:"locked"`
	Recording     MqttCallSwitch     `json:"recording"`
	Transcription MqttCallTranscript `json:"transcription"`
	// Post is the call's post, and ChatHeld whether the people running the
	// call hold its thread's replies (calls meet-12): an open reply box asks
	// again whether it may write.
	Post     string `json:"post,omitempty"`
	ChatHeld bool   `json:"chat_held,omitempty"`
	// Members are the user uuids of every member in a meeting's call. A
	// meeting belongs to no conversation, so its state goes to each of them
	// on their own topic. Never sent.
	Members []string `json:"-"`
}

// CALL_RESOURCE_MEETING is MqttCallState's ResourceKind for an instant
// meeting's call (business/CallState's KindMeeting).
const CALL_RESOURCE_MEETING = "meeting"

// MqttCallPerson is someone in a call, for the faces outside it.
type MqttCallPerson struct {
	Identity string `json:"identity"`
	UserUUID string `json:"user_uuid,omitempty"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Guest    bool   `json:"guest,omitempty"`
}

// MqttCallSwitch is something switched on in a call, and by whom (a name).
type MqttCallSwitch struct {
	On     bool   `json:"on"`
	ByName string `json:"by_name,omitempty"`
}

// MqttCallTranscript is the call's transcription switch, and where the audio
// goes while it is on (business/Transcription's Where).
type MqttCallTranscript struct {
	On     bool   `json:"on"`
	ByName string `json:"by_name,omitempty"`
	Where  string `json:"where,omitempty"`
}

type MqttChat struct {
	Type             int8                       `json:"type"`
	ChatUuid         string                     `json:"chat_uuid,omitempty"`
	ChatHtmlText     string                     `json:"chat_html_text,omitempty"`
	ChatByUserUuid   string                     `json:"user_uuid,omitempty"`
	ChatCreatedAt    *time.Time                 `json:"chat_created_at,omitempty"`
	ChatUpdatedAt    *time.Time                 `json:"chat_updated_at,omitempty"`
	ChatByProfileKey *string                    `json:"user_profile_object_key,omitempty"`
	ChatByUserName   string                     `json:"user_full_name,omitempty"`
	ChatAttachments  []*models.DgraphAttachment `json:"chat_attachments,omitempty"`
	ChatGrpId        string                     `json:"chat_grp_id,omitempty"`
	ChatFwdPost      *models.DgraphPost         `json:"chat_fwd_msg_post,omitempty"`
	ChatFwdChat      *models.DgraphChat         `json:"chat_fwd_msg_chat,omitempty"`
	ChatReplyTo      *models.DgraphChat         `json:"chat_reply_to,omitempty"`
	// ChatByIsBot marks an AI-authored chat so the FE renders the "AI" badge
	// live (matching the persisted read path). Append-only field.
	ChatByIsBot bool `json:"is_bot,omitempty"`
	// ChatKind and ChatSystem are as a post's PostKind and PostSystem.
	// Append-only.
	ChatKind   string `json:"chat_kind,omitempty"`
	ChatSystem string `json:"chat_system,omitempty"`
}

type MqttChatReaction struct {
	Type            int8   `json:"type"`
	EmojiReactionId string `json:"reaction_emoji_id,omitempty"`
	AddedByUuid     string `json:"user_uuid,omitempty"`
	AddedByUserName string `json:"user_name,omitempty"`
	ChatUuid        string `json:"chat_uuid,omitempty"`
	ChatGrpId       string `json:"chat_grp_id,omitempty"`
	ReactionUuid    string `json:"reaction_id,omitempty"`
}

type MqttChatCommentReaction struct {
	Type            int8   `json:"type"`
	EmojiReactionId string `json:"reaction_emoji_id,omitempty"`
	AddedByUuid     string `json:"user_uuid,omitempty"`
	AddedByUserName string `json:"user_name,omitempty"`
	ChatUuid        string `json:"message_uuid,omitempty"`
	CommentUuid     string `json:"comment_uuid,omitempty"`
	ReactionUuid    string `json:"reaction_id,omitempty"`
}

type MqttChatTyping struct {
	UserUUID    string `json:"user_uuid,omitempty"`
	UserProfile string `json:"user_profile,omitempty"`
	UserName    string `json:"user_name,omitempty"`
	ChatGrpId   string `json:"chat_grp_id,omitempty"`
	// IsBot and BotKind say a bot is typing, and which kind it is (domain/User
	// BotKind, the kinds GET /user/botKinds lists), so the app says an AI
	// teammate "is working" and anyone else "is typing". Both are left out
	// for a person, whose message reads exactly as before, and an app older
	// than them ignores them.
	IsBot   bool   `json:"is_bot,omitempty"`
	BotKind string `json:"user_bot_kind,omitempty"`
}

type MqttPostReaction struct {
	Type            int8   `json:"type"`
	EmojiReactionId string `json:"reaction_emoji_id,omitempty"`
	AddedByUuid     string `json:"user_uuid,omitempty"`
	AddedByUserName string `json:"user_name,omitempty"`
	PostUuid        string `json:"post_uuid,omitempty"`
	ChannelUuid     string `json:"channel_id,omitempty"`
	ReactionUuid    string `json:"reaction_id,omitempty"`
}

type MqttPostCommentReaction struct {
	Type            int8   `json:"type"`
	EmojiReactionId string `json:"reaction_emoji_id,omitempty"`
	AddedByUuid     string `json:"user_uuid,omitempty"`
	AddedByUserName string `json:"user_name,omitempty"`
	PostUuid        string `json:"post_uuid,omitempty"`
	CommentUuid     string `json:"comment_uuid,omitempty"`
	ReactionUuid    string `json:"reaction_id,omitempty"`
}

type MqttDocCommentReaction struct {
	Type            int8   `json:"type"`
	EmojiReactionId string `json:"reaction_emoji_id,omitempty"`
	AddedByUuid     string `json:"user_uuid,omitempty"`
	AddedByUserName string `json:"user_name,omitempty"`
	DocUuid         string `json:"doc_uuid,omitempty"`
	CommentUuid     string `json:"comment_uuid,omitempty"`
	ReactionUuid    string `json:"reaction_id,omitempty"`
}

// MqttTaskDates is a task's new dates, sent to its project's members. An
// unset date is "". By is who changed them. Every app applies it, the
// mover's included: their other tabs need it too.
//
// A move that pushes a chain along (DG10) sends one per project: the fields
// above carry the first of its tasks there, and Tasks every one of them (the
// first included). An app that reads only the fields above shows the first.
type MqttTaskDates struct {
	TaskUuid    string         `json:"task_uuid"`
	ProjectUuid string         `json:"project_uuid"`
	StartDate   string         `json:"task_start_date"`
	DueDate     string         `json:"task_due_date"`
	By          string         `json:"by"`
	Tasks       []MqttTaskDate `json:"tasks,omitempty"`
}

// MqttTaskDate is one task's dates in a MqttTaskDates' Tasks.
type MqttTaskDate struct {
	TaskUuid  string `json:"task_uuid"`
	StartDate string `json:"task_start_date"`
	DueDate   string `json:"task_due_date"`
}

// MqttTaskChanged says which task changed: its name, status or assignee, or
// whether it is there at all. A chip or a task list reads it again through the entity
// read, which checks the reader's access; this only says when.
type MqttTaskChanged struct {
	TaskUuid    string `json:"task_uuid"`
	ProjectUuid string `json:"project_uuid"`
	// Reread says a task only a few may see changed, so the message names
	// none (business/Mqtt publishToProject). Each view reads its own tasks
	// again.
	Reread bool `json:"reread,omitempty"`
	// Sequence, Kind, Diff and By are a Work Change Log entry
	// (business/WorkFeed): its number in the log, its kind ("task.updated",
	// ...), the fields' new values in the app's own answer names, and who
	// made it. Never set with Reread: a change only a few may see names
	// nothing.
	Sequence int64           `json:"sequence,omitempty"`
	Kind     string          `json:"kind,omitempty"`
	Diff     json.RawMessage `json:"diff,omitempty"`
	By       string          `json:"by,omitempty"`
}

// MqttProjectStatuses says which project's statuses changed: the app reads
// them again, so it carries nothing else.
type MqttProjectStatuses struct {
	ProjectUuid string `json:"project_uuid"`
}

// MqttChatSeen is a read receipt: UserUuid has seen the conversation
// ChatGrpId up to SeenAt.
type MqttChatSeen struct {
	ChatGrpId string    `json:"chat_grp_id"`
	UserUuid  string    `json:"user_uuid"`
	SeenAt    time.Time `json:"seen_at"`
}

// MqttConversationAccess says a conversation became the person's it's sent
// to, or stopped being theirs: Kind is a CONVERSATION_KIND_* or an
// ACCESS_KIND_*, Id the channel's uuid, the chat's grouping id, or the
// project's or team's uuid, Change CONVERSATION_ADDED or CONVERSATION_DROPPED.
type MqttConversationAccess struct {
	Kind   string `json:"kind"`
	Id     string `json:"id"`
	Change string `json:"change"`
}

// MqttPin says a message was pinned (Pinned) or unpinned in a conversation:
// Kind is a CONVERSATION_KIND_*, Id the conversation's id, MessageId the
// message's uuid, and By who did it.
type MqttPin struct {
	Kind      string `json:"kind"`
	Id        string `json:"id"`
	MessageId string `json:"message_id"`
	Pinned    bool   `json:"pinned"`
	ByUuid    string `json:"by_uuid,omitempty"`
	ByName    string `json:"by_name,omitempty"`
}

// MqttTaskField is a task's value of one of its project's custom fields,
// null once it's taken off, sent to the project's members. By is who set it.
type MqttTaskField struct {
	TaskUuid    string          `json:"task_uuid"`
	ProjectUuid string          `json:"project_uuid"`
	FieldID     string          `json:"field_id"`
	Value       json.RawMessage `json:"value"`
	// Refetch says each app reads the task again as its reader: the value
	// isn't told (a money field's: business/TaskField ForEveryone), or a
	// formula reads the field, and its value changed with it (FormulasRead).
	Refetch bool   `json:"refetch,omitempty"`
	By      string `json:"by"`
}

type MqttTaskCommentReaction struct {
	Type            int8   `json:"type"`
	EmojiReactionId string `json:"reaction_emoji_id,omitempty"`
	AddedByUuid     string `json:"user_uuid,omitempty"`
	AddedByUserName string `json:"user_name,omitempty"`
	TaskUuid        string `json:"task_uuid,omitempty"`
	CommentUuid     string `json:"comment_uuid,omitempty"`
	ReactionUuid    string `json:"reaction_id,omitempty"`
}

type MqttUserEmojiStatus struct {
	Type        int8                          `json:"type"`
	UserUuid    string                        `json:"user_uuid,omitempty"`
	EmojiStatus *models.DgraphUserStatusEmoji `json:"user_emoji_status,omitempty"`
}

type MqttUserStatus struct {
	Type     int8   `json:"type"`
	UserUuid string `json:"user_uuid,omitempty"`
	Status   string `json:"user_status,omitempty"`
}

type MqttUserDevice struct {
	Type     int8   `json:"type"`
	UserUuid string `json:"user_uuid,omitempty"`
	Device   int    `json:"user_device_connected,omitempty"`
}

type MqttChatComment struct {
	Type          int8       `json:"type"`
	ChatUuid      string     `json:"messaage_id,omitempty"`
	ChatGrpId     string     `json:"chat_grp_id,omitempty"`
	ChatCreatedAt *time.Time `json:"created_at,omitempty"`
	// UpdatedAt is an edit's time; a change that is no edit (a link
	// preview taken off, business/LinkPreview) sends none, and the web app
	// marks the reply edited only when it is sent.
	UpdatedAt      *time.Time                 `json:"updated_at,omitempty"`
	HTMLText       string                     `json:"body_text,omitempty"`
	CommentUuid    string                     `json:"comment_uuid,omitempty"`
	UserUuid       string                     `json:"user_uuid,omitempty"`
	UserName       string                     `json:"user_name,omitempty"`
	UserProfileKey *string                    `json:"user_profile_object_key,omitempty"`
	Attachments    []*models.DgraphAttachment `json:"comment_attachments,omitempty"`
	// IsBot marks a comment authored by an AI teammate so the FE renders an
	// "AI" badge, matching how bot messages are badged.
	IsBot bool `json:"is_bot,omitempty"`
}

type MqttTaskComment struct {
	Type           int8                       `json:"type"`
	CommentUuid    string                     `json:"comment_uuid,omitempty"`
	TaskUuid       string                     `json:"task_id,omitempty"`
	UserUuid       string                     `json:"user_uuid,omitempty"`
	UserName       string                     `json:"user_name,omitempty"`
	UserProfileKey *string                    `json:"user_profile_object_key,omitempty"`
	CreatedAt      *time.Time                 `json:"created_at,omitempty"`
	UpdatedAt      *time.Time                 `json:"updated_at,omitempty"`
	HTMLText       string                     `json:"body_text,omitempty"`
	Attachments    []*models.DgraphAttachment `json:"comment_attachments,omitempty"`
}

type MqttPostComment struct {
	Type           int8                       `json:"type"`
	CommentUuid    string                     `json:"comment_uuid,omitempty"`
	PostUuid       string                     `json:"post_id,omitempty"`
	UserUuid       string                     `json:"user_uuid,omitempty"`
	UserName       string                     `json:"user_name,omitempty"`
	UserProfileKey *string                    `json:"user_profile_object_key,omitempty"`
	CreatedAt      *time.Time                 `json:"created_at,omitempty"`
	UpdatedAt      *time.Time                 `json:"updated_at,omitempty"`
	HTMLText       string                     `json:"body_text,omitempty"`
	ChannelUuid    string                     `json:"channel_id,omitempty"`
	Attachments    []*models.DgraphAttachment `json:"comment_attachments,omitempty"`
	// IsBot marks a comment authored by an AI teammate (agent/coworker) so the
	// FE renders an "AI" badge, matching how bot posts are badged.
	IsBot bool `json:"is_bot,omitempty"`
}

// MqttDocComment names its doc twice: doc_uuid, as every doc payload does
// (MqttDocCommentReaction's), and doc_id, its old key, kept for one release
// for apps that read only that (MarshalJSON).
type MqttDocComment struct {
	Type           int8                       `json:"type"`
	CommentUuid    string                     `json:"comment_uuid,omitempty"`
	DocUuid        string                     `json:"doc_id,omitempty"`
	UserUuid       string                     `json:"user_uuid,omitempty"`
	UserName       string                     `json:"user_name,omitempty"`
	UserProfileKey *string                    `json:"user_profile_object_key,omitempty"`
	CreatedAt      *time.Time                 `json:"created_at,omitempty"`
	UpdatedAt      *time.Time                 `json:"updated_at,omitempty"`
	HTMLText       string                     `json:"body_text,omitempty"`
	Attachments    []*models.DgraphAttachment `json:"comment_attachments,omitempty"`
	// IsGuest marks a comment authored by an external guest (no member). The FE
	// renders a "Guest" badge and never resolves the author to a member profile.
	IsGuest bool `json:"is_guest,omitempty"`
}

// MqttDocMeta is a change to a doc for the tabs that have it open: Kind is the
// Resource Event's kind ("doc.renamed"), and Data the little a tab needs to act
// on it (the new title, the new parent, whether it's private now). It never
// says who was given or lost access: anyone who can read the doc sees it, and a
// tab that's told access changed asks again what it may do.
type MqttDocMeta struct {
	Kind      string            `json:"kind"`
	DocUuid   string            `json:"doc_uuid"`
	ActorUuid string            `json:"actor_uuid,omitempty"`
	AgentUuid string            `json:"agent_uuid,omitempty"`
	At        time.Time         `json:"at"`
	Data      map[string]string `json:"data,omitempty"`
}

// MqttNotice is one inbox item for its person, as the activity feed lists it
// (activity_type "NOTICE").
type MqttNotice struct {
	UserUuid string      `json:"user_uuid"`
	Activity interface{} `json:"activity"`
}

type MqttChannelTyping struct {
	UserUUID    string `json:"user_uuid,omitempty"`
	UserProfile string `json:"user_profile,omitempty"`
	UserName    string `json:"user_name,omitempty"`
	ChannelUuid string `json:"channel_uuid,omitempty"`
	// IsBot and BotKind: as on MqttChatTyping.
	IsBot   bool   `json:"is_bot,omitempty"`
	BotKind string `json:"user_bot_kind,omitempty"`
}

type MqttActivity struct {
	UserUuid string      `json:"user_uuid,omitempty"`
	Activity interface{} `json:"activity,omitempty"`
}

type MqttGitHubSync struct {
	TaskUuid    string                 `json:"task_uuid,omitempty"`
	SyncType    string                 `json:"sync_type,omitempty"` // comment, status, name, description, assignee, label, pr_state, check_run, etc.
	ProjectUuid string                 `json:"project_uuid,omitempty"`
	Payload     map[string]interface{} `json:"payload,omitempty"` // carries the actual changed field values for Redux updates
}

// MqttArchiveJobStatus carries archive job lifecycle changes to admin clients.
// Published on the admin broadcast topic whenever a job transitions state
// (created → running → completed/failed) so the admin panel can update
// without polling.
type MqttArchiveJobStatus struct {
	JobId          string `json:"job_id,omitempty"`
	EntityType     string `json:"entity_type,omitempty"`
	Status         string `json:"status,omitempty"` // "pending" | "running" | "completed" | "failed" | "cancelled"
	ItemsProcessed int    `json:"items_processed,omitempty"`
	ItemsArchived  int    `json:"items_archived,omitempty"`
	ItemsFailed    int    `json:"items_failed,omitempty"`
	ErrorMessage   string `json:"error_message,omitempty"`
}

type Message struct {
	Type int8        `json:"type"`
	Data interface{} `json:"data,omitempty"`
}

// MqttNudge is published to a user's activity topic when the proactive-nudge
// engine creates (or refreshes) a nudge for them, so the bell/badge updates in
// real time without a poll. Action ∈ "new" | "cleared".
type MqttNudge struct {
	Action  string `json:"action"`
	NudgeID string `json:"nudge_id,omitempty"`
	// NudgeIDs names the nudges a "cleared" closes: one event per person per
	// pass (V-577). None: the count alone (Clear all).
	NudgeIDs  []string `json:"nudge_ids,omitempty"`
	Kind      string   `json:"kind,omitempty"`
	Title     string   `json:"title,omitempty"`
	Body      string   `json:"body,omitempty"`
	CTAURL    string   `json:"cta_url,omitempty"`
	CTAText   string   `json:"cta_text,omitempty"`
	Priority  int      `json:"priority,omitempty"`
	OpenCount int      `json:"open_count"`
	CreatedAt string   `json:"created_at,omitempty"`
}

// MqttPendingAction is published to a user's activity topic when a durable AI
// write approval is created or resolved, so the in-thread Approve/Deny card
// renders / updates / disappears live across the user's open tabs (the durable
// record is the source of truth; this is just the realtime nudge). Action ∈
// "created" | "resolved". On "resolved", Status carries the terminal state
// (executed | failed | rejected | expired) and Result/Error the outcome.
type MqttPendingAction struct {
	Action      string `json:"action"`
	ID          string `json:"id,omitempty"`
	SurfaceType string `json:"surface_type,omitempty"`
	SurfaceID   string `json:"surface_id,omitempty"`
	ToolName    string `json:"tool_name,omitempty"`
	Description string `json:"description,omitempty"`
	// Destructive flags an irreversible/high-risk write so the live card can
	// warn the approver (derived from the tool registry). Append-only field.
	Destructive bool   `json:"destructive,omitempty"`
	Status      string `json:"status,omitempty"`
	Result      string `json:"result,omitempty"`
	Error       string `json:"error,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
	// AgentName and ExpiresAt let a card that arrives live say who asks and
	// until when, as a listed one does. Append-only fields.
	AgentName string `json:"agent_name,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
}

// MqttSlackImportProgress is published periodically (throttled) while a
// slack import job is running, plus once at every lifecycle transition.
// Subscribers: admin clients on the admin broadcast topic.
type MqttSlackImportProgress struct {
	JobId              string `json:"job_id,omitempty"`
	SlackWorkspaceName string `json:"slack_workspace_name,omitempty"`
	Status             string `json:"status,omitempty"` // pending|running|completed|...
	Stage              string `json:"stage,omitempty"`  // extract|users|channels|messages|threads|files|reactions|finalize
	ChunksTotal        int    `json:"chunks_total,omitempty"`
	ChunksDone         int    `json:"chunks_done,omitempty"`
	ChunksFailed       int    `json:"chunks_failed,omitempty"`
	ItemsImported      int    `json:"items_imported,omitempty"`
	ErrorsTotal        int    `json:"errors_total,omitempty"`
	ErrorMessage       string `json:"error_message,omitempty"`
}

// MqttAgentWork is published when a durable AI-agent job changes state, so the
// surface the agent is working on can show (and stop) it live instead of asking
// the API on a timer.
//
// Payload discipline: it carries only what the in-thread strip already shows to
// anyone who can see that surface — which agent, what state, whether a stop is
// pending. It deliberately does NOT carry whether the receiver may stop the job
// (that is per-person, re-checked server-side) or anything about the work's
// content, so the same message is safe to broadcast to a channel/project topic.
//
// Subscribers: the surface's message topic (channel / chat / project) plus the
// activity topics of the people involved in the job.
type MqttAgentWork struct {
	// EntityID is the surface entity the work is attached to (channel post uuid,
	// chat message uuid, or task uuid) — how a client matches it to what it shows.
	EntityID string `json:"entity_id,omitempty"`
	// TaskID is the durable job's id, so a client can update the row it already
	// has instead of re-reading the list.
	TaskID    string `json:"task_id,omitempty"`
	AgentId   string `json:"agent_id,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	// State is the coarse user-facing state: queued | working | blocked |
	// stopping | stopped | done. A client that doesn't recognise a value should
	// re-read rather than guess.
	State string `json:"state,omitempty"`
	// Open reports whether the job is still somebody's problem. False means the
	// row can simply be dropped — no follow-up request needed.
	Open bool `json:"open"`
	// UpdatedAt is when the job last moved (RFC3339), for ordering.
	UpdatedAt string `json:"updated_at,omitempty"`
}

// MqttPollUpdate says a poll in a channel, or on a board's frame, changed. It
// carries only the ids: a client refetches the poll, which answers with that
// reader's own choices.
type MqttPollUpdate struct {
	Type        int8   `json:"type"`
	PollUUID    string `json:"poll_uuid"`
	ChannelUUID string `json:"channel_uuid"`
	BoardUUID   string `json:"board_uuid,omitempty"`
	FrameID     string `json:"frame_id,omitempty"`
}

// MarshalJSON writes the doc's uuid under doc_uuid as well as doc_id.
func (m MqttDocComment) MarshalJSON() ([]byte, error) {
	type plain MqttDocComment
	return json.Marshal(struct {
		plain
		DocUUID string `json:"doc_uuid,omitempty"`
	}{plain(m), m.DocUuid})
}
