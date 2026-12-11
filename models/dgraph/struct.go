package models

import (
	"encoding/json"
	"time"
)

const (
	USER_OPT_STATUS_ONLINE  = "online"
	USER_OPT_STATUS_OFFLINE = "offline"
)

type DgraphTranscript struct {
	Uid       string      `json:"uid,omitempty"`
	DType     []string    `json:"dgraph.type,omitempty"`
	From      *DgraphUser `json:"transcript_from,omitempty"`
	Text      string      `json:"transcript_text,omitempty"`
	TimeStamp *int64      `json:"transcript_timestamp,omitempty"`
	// OffsetMs is the utterance start measured in milliseconds from recording
	// start, computed in the SAME clock domain as the producer (the speaker's
	// browser in frontend mode, the agent in backend mode). Storing the offset
	// instead of relying on (absolute_ts − recording_start) at playback time
	// removes cross-clock skew between the browser/agent and the LiveKit egress
	// server. Nil for legacy rows (playback falls back to the subtraction).
	OffsetMs *int64 `json:"transcript_offset_ms,omitempty"`
	// OriginalText is the words as they were filed, kept by a line's first
	// correction and never written again; "" for a line nobody corrected.
	// Text is always the words as they read now.
	OriginalText string `json:"transcript_original_text,omitempty"`
	// CorrectedAt and CorrectedBy are the latest correction's time and who
	// made it; nil for a line nobody corrected.
	CorrectedAt *time.Time  `json:"transcript_corrected_at,omitempty"`
	CorrectedBy *DgraphUser `json:"transcript_corrected_by,omitempty"`
	// Translations are the line's kept translations as the server wrote them
	// (domain/Recording's shape): read with the line, never answered to a
	// client (a transcript read clears it).
	Translations string `json:"transcript_translations,omitempty"`
	// Translation is the line in the language a read asked for (?lang=), "" while
	// it waits. Never stored.
	Translation string `json:"translation,omitempty"`
}

// TranscriptTranslation is what a read asked in a language says of it: the
// language, the model that translated it and how many lines still wait.
type TranscriptTranslation struct {
	Language string `json:"language"`
	Model    string `json:"model"`
	Pending  int    `json:"pending"`
}

type DgraphRecording struct {
	Uid             string              `json:"uid,omitempty"`
	DType           []string            `json:"dgraph.type,omitempty"`
	EgressId        string              `json:"recording_egress_id,omitempty"`
	StartedAt       *time.Time          `json:"recording_stared_at,omitempty"`
	EndedAt         *time.Time          `json:"recording_ended_at,omitempty"`
	Duration        float64             `json:"recording_duration,omitempty"`
	ObjectKey       string              `json:"recording_obj_key,omitempty"`
	TranscriptCount uint64              `json:"recording_transcript_count,omitempty"`
	Transcript      []*DgraphTranscript `json:"recording_transcript,omitempty"`
	// Translation says what a read in another language holds (?lang=); never stored.
	Translation        *TranscriptTranslation `json:"translation,omitempty"`
	RecordingSize      int64                  `json:"recording_size,omitempty"`
	RecordingStartedBy *DgraphUser            `json:"recording_started_by,omitempty"`
	Channel            *DgraphChannel         `json:"recording_channel,omitempty"`
	Dm                 *DgraphDm              `json:"recording_dm,omitempty"`
	DeletedAt          *time.Time             `json:"recording_deleted_at,omitempty"`
	// Event is the calendar event whose call this was (its uuid), for a call
	// that belongs to an event rather than a conversation (meet-02): the
	// event's readers find it there, by the calendar's own read rule. Not an
	// edge: an event lives in the calendar's store, and its work-graph node is
	// a projection that many events never get.
	Event string `json:"recording_event,omitempty"`
	// NotesDoc is the notes document written for the call (its uuid), and
	// RecapChat the conversation its recap was posted in (a DM's or a group's
	// grouping id), so the event can link to both.
	NotesDoc  string `json:"recording_notes_doc,omitempty"`
	RecapChat string `json:"recording_recap_chat,omitempty"`

	// TranscriptOnly marks a node that exists ONLY to hold the transcript of a
	// call nobody recorded. It has no media, no duration and nothing to play.
	//
	// The node type is shared with real recordings because the transcript edges,
	// the channel/DM linking and the read path are identical, and duplicating
	// all three to express "same thing without a video" would be worse. What
	// separates them is this flag, and every surface that lists recordings for a
	// human filters it out.
	//
	// Absence means a real recording, so nothing existing needs backfilling.
	TranscriptOnly bool `json:"recording_transcript_only,omitempty"`

	// Status is how the recording ended, from LiveKit's egress status:
	// "ready", or "failed" for one whose file was never written (failed or
	// aborted), which is listed as failed rather than played. Empty on
	// everything recorded before it was kept, which counts as ready.
	Status string `json:"recording_status,omitempty"`
}

type DgraphComment struct {
	Uid            string              `json:"uid,omitempty"`
	Uuid           string              `json:"comment_uuid,omitempty"`
	Text           string              `json:"comment_text,omitempty"`
	Attachments    []*DgraphAttachment `json:"comment_attachments,omitempty"`
	Reactions      []*DgraphReaction   `json:"comment_reactions,omitempty"`
	Mentions       *DgraphMentions     `json:"comment_mentions,omitempty"`
	Post           *DgraphPost         `json:"comment_post,omitempty"`
	Doc            *DgraphDoc          `json:"comment_doc,omitempty"`
	Board          *DgraphBoard        `json:"comment_board,omitempty"`
	ChatGroupingId string              `json:"comment_chat_grouping_id,omitempty"`
	Chat           *DgraphChat         `json:"comment_chat,omitempty"`
	Task           *DgraphTask         `json:"comment_task,omitempty"`
	CommentBy      *DgraphUser         `json:"comment_by,omitempty"`
	CreatedAt      *time.Time          `json:"comment_created_at,omitempty"`
	UpdatedAt      *time.Time          `json:"comment_updated_at,omitempty"`
	Replies        []*DgraphComment    `json:"comment_replies_at,omitempty"`
	DeletedAt      *time.Time          `json:"comment_deleted_at,omitempty"`
	ContentAddedBy *DgraphUser         `json:"comment_on_content_added_by,omitempty"`
	DType          []string            `json:"dgraph.type,omitempty"`
	// ThreadID is the anchored thread a doc comment belongs to (business/Thread).
	ThreadID string `json:"comment_thread_id,omitempty"`
	// Copy is a channel reply's live copy in its channel, when it was also
	// sent there: read through the reverse of post_broadcast_of (an alias,
	// never written).
	Copy []*DgraphPost `json:"comment_copy,omitempty"`
}

type ReactionCount struct {
	EmojiID string `json:"reaction_emoji_id"`
	Count   int    `json:"count"`
}

type DgraphPost struct {
	Uid            string              `json:"uid,omitempty"`
	Uuid           string              `json:"post_uuid,omitempty"`
	Text           string              `json:"post_text,omitempty"`
	ReactionCount  []ReactionCount     `json:"post_reaction_count,omitempty"` // used only in query
	MediaObj       []*DgraphAttachment `json:"post_attachments,omitempty"`
	Mentions       *DgraphMentions     `json:"post_mentions,omitempty"`
	Comments       []*DgraphComment    `json:"post_comments,omitempty"`
	Reactions      []*DgraphReaction   `json:"post_reactions,omitempty"`
	Channel        *DgraphChannel      `json:"post_channel,omitempty"`
	Doc            *DgraphDoc          `json:"post_doc,omitempty"`
	PostBy         *DgraphUser         `json:"post_by,omitempty"`
	Likes          uint64              `json:"post_likes,omitempty"`
	CommentCount   *uint64             `json:"post_comment_count,omitempty"`
	CreatedAt      *time.Time          `json:"post_created_at,omitempty"`
	UpdatedAt      *time.Time          `json:"post_updated_at,omitempty"`
	DeletedAt      *time.Time          `json:"post_deleted_at,omitempty"`
	ForwaredPost   *DgraphPost         `json:"post_fwd_msg_post,omitempty"`
	ForwarededChat *DgraphChat         `json:"post_fwd_msg_chat,omitempty"`
	// ReplyToPost is the Discord-style inline reply reference: the post this
	// post replies to, in the SAME channel. One level deep (a reply-to-a-reply
	// resolves only its immediate parent). Mirrors the forward-message edge.
	ReplyToPost *DgraphPost `json:"post_reply_to,omitempty"`
	DType       []string    `json:"dgraph.type,omitempty"`
	// Kind is "system" for a line the server writes about the conversation
	// (business/Conversation's SystemLine), "" for a person's message. System
	// is the line's facts as JSON. Never notified or counted unread.
	Kind   string `json:"post_kind,omitempty"`
	System string `json:"post_system,omitempty"`
	// CopyOf is the message a shared history copied this one from.
	CopyOf string `json:"post_copy_of,omitempty"`
}

type DgraphChannel struct {
	Uid              string             `json:"uid,omitempty"`
	Uuid             string             `json:"ch_uuid,omitempty"`
	Name             string             `json:"ch_name,omitempty"`
	About            string             `json:"ch_about,omitempty"`
	Moderators       []*DgraphUser      `json:"ch_moderators,omitempty"`
	Members          []*DgraphUser      `json:"ch_members,omitempty"`
	MemberCount      uint64             `json:"ch_member_count,omitempty"`
	Posts            []*DgraphPost      `json:"ch_posts,omitempty"`
	Post             *DgraphPost        `json:"ch_post,omitempty"`
	AfterPosts       []*DgraphPost      `json:"ch_post_after,omitempty"`
	BeforePosts      []*DgraphPost      `json:"ch_post_before,omitempty"`
	IsMember         uint8              `json:"ch_is_member,omitempty"`
	IsAdmin          uint8              `json:"ch_is_admin,omitempty"`
	IsUserFav        uint8              `json:"ch_is_user_fav,omitempty"`
	CreatedBy        *DgraphUser        `json:"ch_created_by,omitempty"`
	IconObj          string             `json:"ch_icon,omitempty"`
	PosterObj        string             `json:"ch_poster,omitempty"`
	IsPrivate        *bool              `json:"ch_private,omitempty"`
	IdleExempt       *bool              `json:"ch_idle_exempt,omitempty"` // kept out of the idle archive (business/Channel idleArchive.go); nil leaves it on a write
	PostPolicy       string             `json:"ch_post_policy,omitempty"`
	CreatedAt        *time.Time         `json:"ch_created_at,omitempty"`
	Recordings       []*DgraphRecording `json:"ch_recording,omitempty"`
	UpdatedAt        *time.Time         `json:"ch_updated_at,omitempty"`
	DeletedAt        *time.Time         `json:"ch_deleted_at,omitempty"`
	UnreadPostCount  uint64             `json:"unread_post_count,omitempty"`
	CallActive       bool               `json:"ch_call_active"`
	NotificationType string             `json:"notification_type,omitempty"` // not used in dgraph or postgres (Only used in returning for FE)
	// HasGuestAccess says people outside the workspace can read the channel
	// now (a live guest link, with guest access on), for the marker members
	// see beside its name. Set on the channel reads (business/Channel
	// MarkGuestAccess), never stored: omitempty keeps it out of every write
	// of this struct, so absent reads as false.
	HasGuestAccess bool     `json:"has_guest_access,omitempty"`
	DType          []string `json:"dgraph.type,omitempty"`
	// UnreadMentionCount is how many of its unread posts mention the reader:
	// the sidebar's "@2". Set on the sidebar's read, never stored.
	UnreadMentionCount uint64 `json:"unread_mention_count,omitempty"`
	// HasExternal says someone from outside the workspace is in the channel
	// (an external member who isn't a bot, or a live guest link): the
	// sidebar's External section. Set on the sidebar's read while the person
	// has that section on, never stored.
	HasExternal bool `json:"has_external,omitempty"`
}

type DgraphUser struct {
	Uid          string `json:"uid,omitempty"`
	Uuid         string `json:"user_uuid,omitempty"`
	UserName     string `json:"user_name,omitempty"`
	UserFullName string `json:"user_full_name,omitempty"`
	AppLang      string `json:"user_app_lang,omitempty"`
	Title        string `json:"user_job_title,omitempty"`
	Department   string `json:"user_department,omitempty"` // the schema's predicate; user.department matched nothing
	// SearchName is where people searches start: written with every name
	// by domain/User (SearchName), never set anywhere else, never read back.
	SearchName          string           `json:"user_search_name,omitempty"`
	Hobbies             string           `json:"user_hobbies,omitempty"`
	EmailID             string           `json:"user_email_id,omitempty"`
	Teams               []*DgraphTeam    `json:"user_teams,omitempty"`
	Projects            []*DgraphProject `json:"user_projects,omitempty"`
	TaskCount           uint64           `json:"user_task_count,omitempty"`
	IncompleteTaskCount uint64           `json:"user_incomplete_task_count,omitempty"`
	OverdueTaskCount    uint64           `json:"user_overdue_task_count,omitempty"`
	Tasks               []*DgraphTask    `json:"user_tasks,omitempty"`
	TasksTodo           []*DgraphTask    `json:"user_tasks_todo,omitempty"`        // not used in DB only used in query
	TasksInProgress     []*DgraphTask    `json:"user_tasks_in_progress,omitempty"` // not used in DB only used in query
	TasksBacklog        []*DgraphTask    `json:"user_tasks_backlog,omitempty"`     // not used in DB only used in query
	TasksInReview       []*DgraphTask    `json:"user_tasks_in_review,omitempty"`   // not used in DB only used in query
	TasksCanceled       []*DgraphTask    `json:"user_tasks_canceled,omitempty"`    // not used in DB only used in query
	TasksDone           []*DgraphTask    `json:"user_tasks_done,omitempty"`        // not used in DB only used in query
	TasksDoneCount      int              `json:"user_tasks_done_count,omitempty"`
	TasksCanceledCount  int              `json:"user_tasks_canceled_count,omitempty"`
	// ColumnCounts is how many tasks each column of My Tasks holds, by
	// built-in status (see ColumnCounts). Never stored.
	ColumnCounts map[string]int `json:"user_column_counts,omitempty"`

	Events      []*DgraphEvent   `json:"user_events,omitempty"`
	IsModerator bool             `json:"user_moderator,omitempty"` // not used in dgraph or postgres (Only used in returning channelInfo)
	Posts       []*DgraphPost    `json:"user_posts,omitempty"`
	Channels    []*DgraphChannel `json:"user_channels,omitempty"`
	FavChannels []*DgraphChannel `json:"user_fav_channels,omitempty"`
	IsAdmin     bool             `json:"user_is_admin,omitempty"`
	// ProjectRole is their role in the project a member list is of (admin,
	// member, commenter or viewer). Never stored.
	ProjectRole string `json:"user_project_role,omitempty"`

	// ProjectCustomRole is the workspace's own role they hold there, if any
	// (jira-14): its id and name, over ProjectRole's floor. Never stored.
	ProjectCustomRole *ProjectCustomRole `json:"user_project_custom_role,omitempty"`

	DemoVisitor bool `json:"user_demo_visitor,omitempty"` // on your own profile only: you are the public demo's shared visitor (helpers.IsDemoVisitor). Never stored.
	IsExternal  bool `json:"is_external,omitempty"`
	IsBot       bool `json:"is_bot,omitempty"`
	// BotKind says WHICH kind of bot this principal is. Computed at response
	// time from the email and never stored, the same shape as IsModerator
	// above. is_bot alone cannot carry it: the assistant, an agent's principal
	// and the AI-free automation bot are all is_bot, and describing them
	// identically told users an agent could do things only the assistant does.
	BotKind string `json:"user_bot_kind,omitempty"`
	// Handle is the person's @handle (users.username), for the profile they
	// read. Filled in when answering and never stored in the graph, like
	// BotKind: the handle lives in Postgres, where it is unique.
	Handle                   string                   `json:"user_handle,omitempty"`
	Doc                      []*DgraphDoc             `json:"user_docs,omitempty"`
	Board                    []*DgraphBoard           `json:"user_boards,omitempty"`
	CreatedAt                *time.Time               `json:"user_created_at,omitempty"`
	UpdatedAt                *time.Time               `json:"user_updated_at,omitempty"`
	DeletedAt                *time.Time               `json:"user_deleted_at,omitempty"`
	ProfileKey               *string                  `json:"user_profile_object_key,omitempty"`
	DevicesConnected         *int                     `json:"user_device_connected,omitempty"`
	NotificationType         string                   `json:"notification_type,omitempty"` // not used in dgraph or postgres (Only used in returning for FE)
	TotalUnreadActivityCount uint64                   `json:"user_total_unread_activity_count,omitempty"`
	Status                   string                   `json:"user_status,omitempty"`
	StatusEmoji              []*DgraphUserStatusEmoji `json:"user_emoji_statuses,omitempty"`
	CallActive               bool                     `json:"user_call_active,omitempty"`
	DMs                      []*DgraphDm              `json:"user_dms,omitempty"`
	// ChatSections are the person's own sidebar sections, on the sidebar's
	// read alone (business/User readSidebar), never written through a user.
	ChatSections []*DgraphChatSection `json:"chat_sections,omitempty"`
	ThemeColor   string               `json:"user_theme_color,omitempty"`
	ThemeMode    string               `json:"user_theme_mode,omitempty"`
	// WeeklyCapacity is how many tasks a week they take on (the workload
	// view); nil, the default applies.
	WeeklyCapacity *int `json:"user_weekly_capacity,omitempty"`
	// WeeklyHours is how many hours a week they work (the workload in
	// hours); nil, the default applies.
	WeeklyHours *int     `json:"user_weekly_hours,omitempty"`
	DType       []string `json:"dgraph.type,omitempty"`
}

// ProjectCustomRole names a workspace's own project role on a member list
// (DgraphUser.ProjectCustomRole). Never stored.
type ProjectCustomRole struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type DgraphChat struct {
	Uid              string              `json:"uid,omitempty"`
	Uuid             string              `json:"chat_uuid,omitempty"`
	DType            []string            `json:"dgraph.type,omitempty"`
	From             *DgraphUser         `json:"chat_from,omitempty"`
	To               *DgraphUser         `json:"chat_to,omitempty"`
	DM               *DgraphDm           `json:"chat_dm,omitempty"`
	CreatedAt        *time.Time          `json:"chat_created_at,omitempty"`
	UpdatedAt        *time.Time          `json:"chat_updated_at,omitempty"`
	DeletedAt        *time.Time          `json:"chat_deleted_at,omitempty"`
	Mentions         *DgraphMentions     `json:"chat_mentions,omitempty"`
	ChatCommentCount *uint64             `json:"chat_comment_count,omitempty"`
	Body             string              `json:"chat_body_text,omitempty"`
	Comments         []*DgraphComment    `json:"chat_comments,omitempty"`
	Reactions        []*DgraphReaction   `json:"chat_reactions,omitempty"`
	MediaObj         []*DgraphAttachment `json:"chat_attachments,omitempty"`
	FwdMsgPost       *DgraphPost         `json:"chat_fwd_msg_post,omitempty"`
	FwdMsgChat       *DgraphChat         `json:"chat_fwd_msg_chat,omitempty"`
	// ReplyToChat is the Discord-style inline reply reference: the chat this
	// chat replies to, in the SAME DM/group grouping. One level deep. Mirrors
	// the forward-message edge; used for both DMs and group chats.
	ReplyToChat *DgraphChat `json:"chat_reply_to,omitempty"`
	// Kind, System and CopyOf are as a post's (DgraphPost).
	Kind   string `json:"chat_kind,omitempty"`
	System string `json:"chat_system,omitempty"`
	CopyOf string `json:"chat_copy_of,omitempty"`
}

type DgraphAttachment struct {
	Uid       string         `json:"uid,omitempty"`
	Uuid      string         `json:"attachment_uuid,omitempty"`
	FileName  string         `json:"attachment_file_name,omitempty"`
	Project   *DgraphProject `json:"attachment_project,omitempty"`
	ObjectKey string         `json:"attachment_obj_key,omitempty"`
	Type      string         `json:"attachment_type,omitempty"`
	RawType   string         `json:"attachment_raw_type,omitempty"`
	Task      *DgraphTask    `json:"attachment_task,omitempty"`
	Width     int            `json:"attachment_width,omitempty"`
	Size      int            `json:"attachment_size,omitempty"`
	Hight     int            `json:"attachment_height,omitempty"`
	Duration  float64        `json:"attachment_duration,omitempty"`
	DType     []string       `json:"dgraph.type,omitempty"`
	DeletedAt *time.Time     `json:"attachment_deleted_at,omitempty"`
	CreatedAt *time.Time     `json:"attachment_created_at,omitempty"`
	CreatedBy *DgraphUser    `json:"attachment_created_by,omitempty"`
}

type DgraphReaction struct {
	Uid            string      `json:"uid,omitempty"`
	AddedAt        *time.Time  `json:"reaction_added_at,omitempty"`
	EmojiUuid      string      `json:"reaction_emoji_id,omitempty"`
	AddedBy        *DgraphUser `json:"reaction_added_by,omitempty"`
	ContentAddedBy *DgraphUser `json:"reaction_on_content_added_by,omitempty"`
	DType          []string    `json:"dgraph.type,omitempty"`
}

type DgraphDm struct {
	Uid                 string             `json:"uid,omitempty"`
	DType               []string           `json:"dgraph.type,omitempty"`
	GroupingId          string             `json:"dm_grouping_id,omitempty"`
	Name                string             `json:"dm_name,omitempty"` // a group's name, which any of its people may set
	Participants        []*DgraphUser      `json:"dm_participants,omitempty"`
	ParticipantIsMember uint64             `json:"dm_is_member,omitempty"`
	Chats               []*DgraphChat      `json:"dm_chats,omitempty"`
	LastChatAt          *time.Time         `json:"dm_last_chat_at,omitempty"`      // when its newest message was written; the DM list's order (dmLastChat.go)
	NotificationType    string             `json:"dm_notification_type,omitempty"` // not used in dgraph or postgres (Only used in returning for FE)
	UnreadMessageCount  uint64             `json:"dm_unread,omitempty"`
	CallActive          bool               `json:"dm_call_active"`
	Recordings          []*DgraphRecording `json:"dm_recording,omitempty"`
}

type DgraphMentions struct {
	Uid         string         `json:"uid,omitempty"`
	DType       []string       `json:"dgraph.type,omitempty"`
	Mentions    []*DgraphUser  `json:"mention_users,omitempty"`
	ChatUuid    string         `json:"mention_chat_uuid,omitempty"`
	PostUuid    string         `json:"mention_post_uuid,omitempty"`
	CommentUuid string         `json:"mention_comment_uuid,omitempty"`
	TaskUuid    string         `json:"mention_task_uuid,omitempty"`
	DocUuid     string         `json:"mention_doc_uuid,omitempty"`
	Post        *DgraphPost    `json:"mention_post,omitempty"`
	Chat        *DgraphChat    `json:"mention_chat,omitempty"`
	Comment     *DgraphComment `json:"mention_comment,omitempty"`
	Task        *DgraphTask    `json:"mention_task,omitempty"`
	Doc         *DgraphDoc     `json:"mention_doc,omitempty"`
	CreatedAt   *time.Time     `json:"mention_created_at,omitempty"`
	UpdatedAt   *time.Time     `json:"mention_updated_at,omitempty"`
}

type DgraphDoc struct {
	Uid     string   `json:"uid,omitempty"`
	Uuid    string   `json:"doc_uuid,omitempty"`
	DType   []string `json:"dgraph.type,omitempty"`
	Title   string   `json:"doc_title,omitempty"`
	Body    string   `json:"doc_body,omitempty"`
	Snippet string   `json:"doc_snippet,omitempty"`
	// The collaboration service's Yjs state of the doc, and the hash of the
	// body it was saved with: it opens from the state while that body is still
	// the stored one (other-services/collaboration-service/docState.js). Read
	// by that service only.
	YjsState         string           `json:"doc_yjs_state,omitempty"`
	YjsBodyHash      string           `json:"doc_yjs_body_hash,omitempty"`
	IsPrivate        *bool            `json:"doc_private,omitempty"`
	MqttTopic        string           `json:"doc_mqtt_topic,omitempty"`
	PublicComment    *bool            `json:"doc_public_comment,omitempty"`
	CreatedBy        *DgraphUser      `json:"doc_created_by,omitempty"`
	EditingUser      []*DgraphUser    `json:"doc_editing_users,omitempty"`
	ReadingUser      []*DgraphUser    `json:"doc_reading_users,omitempty"`
	CommentingUser   []*DgraphUser    `json:"doc_commenting_users,omitempty"`
	HasReadAccess    uint8            `json:"doc_read_access,omitempty"`
	HasEditAccess    uint8            `json:"doc_edit_access,omitempty"`
	HasCommentAccess uint8            `json:"doc_comment_access,omitempty"`
	Comments         []*DgraphComment `json:"doc_comments,omitempty"`
	CommentCount     uint64           `json:"doc_comment_count,omitempty"`
	CreatedAt        *time.Time       `json:"doc_created_at,omitempty"`
	UpdatedAt        *time.Time       `json:"doc_updated_at,omitempty"`
	DeletedAt        *time.Time       `json:"doc_deleted_at,omitempty"`
	// ArchivedAt is set, with DeletedAt, on a doc the workspace's retention
	// archived (business/Archive), and cleared when it is restored: what
	// tells an archived doc from one its owner deleted.
	ArchivedAt     *time.Time       `json:"doc_archived_at,omitempty"`
	LinkedTasks    []*DgraphTask    `json:"linked_tasks,omitempty"`    // query-only: tasks linking this doc
	LinkedProjects []*DgraphProject `json:"linked_projects,omitempty"` // query-only: projects linking this doc

	// The page tree (business/Tree): the doc's parent, and its place among its
	// siblings, a fractional key (business/Tree/position).
	Parent   *DgraphDoc `json:"doc_parent,omitempty"`
	Position string     `json:"doc_position,omitempty"`
	// The project's or team's space the doc is in. None: its owner's own, or
	// the workspace's, by its privacy.
	SpaceKind string `json:"doc_space_kind,omitempty"`
	SpaceUUID string `json:"doc_space_uuid,omitempty"`
	// What a hosted doc belongs to, set once when it is made (docs D-18): a
	// table row's page is hosted by the row ("table_row", its id). Its level
	// is its host's (business/Doc docHost.go); none, for a doc that has one.
	HostKind string `json:"doc_host_kind,omitempty"`
	HostUUID string `json:"doc_host_uuid,omitempty"`
	// What the node is when it isn't a page (docs F1, Docs & Files): a
	// folder, a file or a link (domain/Doc's NodeFolder, NodeFile, NodeLink).
	// None for a page, so a page never writes one. Its colour, a camp hue's
	// name (helpers.CampHues), none for the default look; and a link's
	// address, https only.
	NodeKind string `json:"doc_node_kind,omitempty"`
	Color    string `json:"doc_color,omitempty"`
	LinkURL  string `json:"doc_link_url,omitempty"`

	// How it looks.
	Icon        string `json:"doc_icon,omitempty"`
	CoverKey    string `json:"doc_cover_key,omitempty"`
	CoverOffset *int   `json:"doc_cover_offset,omitempty"`
	FullWidth   *bool  `json:"doc_full_width,omitempty"`
	Font        string `json:"doc_font,omitempty"`
	SmallText   *bool  `json:"doc_small_text,omitempty"`

	// Owner is who owns the doc now: its maker until it is handed on. Nil on a
	// doc made before owners were recorded, which its maker owns.
	Owner *DgraphUser `json:"doc_owner,omitempty"`
	// OwnerNamed is the owner with their name, as a doc's page reads it
	// (query-only, GetDgraphDocByUUID); the page answers it as doc_owner.
	OwnerNamed *DgraphUser `json:"doc_owner_named,omitempty"`
	// BacklinkCount is how many live docs link to it (query-only): the page
	// keeps "Linked from"'s row for it from the first paint.
	BacklinkCount   int           `json:"doc_backlink_count,omitempty"`
	FullAccessUsers []*DgraphUser `json:"doc_full_access_users,omitempty"`
	TeamEditors     []*DgraphTeam `json:"doc_team_editors,omitempty"`
	TeamCommenters  []*DgraphTeam `json:"doc_team_commenters,omitempty"`
	TeamViewers     []*DgraphTeam `json:"doc_team_viewers,omitempty"`
	PublicEdit      *bool         `json:"doc_public_edit,omitempty"`
	UpdatedBy       *DgraphUser   `json:"doc_updated_by,omitempty"`
	YjsLineage      string        `json:"doc_yjs_lineage,omitempty"`

	// The trash: the delete it went with (restored together), and who did it.
	DeletedBatch string      `json:"doc_deleted_batch,omitempty"`
	DeletedBy    *DgraphUser `json:"doc_deleted_by,omitempty"`

	// The docs it links to.
	Mentions []*DgraphDoc `json:"doc_mentions,omitempty"`

	// A lock, and who verified it until when.
	LockLevel     string      `json:"doc_lock_level,omitempty"`
	LockedBy      *DgraphUser `json:"doc_locked_by,omitempty"`
	LockedAt      *time.Time  `json:"doc_locked_at,omitempty"`
	VerifiedBy    *DgraphUser `json:"doc_verified_by,omitempty"`
	VerifiedUntil *time.Time  `json:"doc_verified_until,omitempty"`
	IsWiki        *bool       `json:"doc_is_wiki,omitempty"`

	// Query-only: whether the person asking has full access; how many live
	// pages are under it, and those pages (one level); and, in Recent, when
	// the person last opened it (resource_views).
	HasFullAccess uint8 `json:"doc_full_access,omitempty"`
	// Query-only, for the Access Resolver (domain/Doc docAccess.go reads them,
	// business/Doc docAccessDecide.go decides by them): how many teams the
	// person is in that the doc is shared with, at each level; and when the
	// doc is in the space of a project or a team the person is in, that
	// space's uuid.
	HasTeamViewAccess    uint8        `json:"doc_team_view_access,omitempty"`
	HasTeamCommentAccess uint8        `json:"doc_team_comment_access,omitempty"`
	HasTeamEditAccess    uint8        `json:"doc_team_edit_access,omitempty"`
	InProjectSpace       string       `json:"doc_in_project_space,omitempty"`
	InTeamSpace          string       `json:"doc_in_team_space,omitempty"`
	ChildCount           uint64       `json:"doc_child_count,omitempty"`
	Children             []*DgraphDoc `json:"doc_children,omitempty"`
	ViewedAt             *time.Time   `json:"doc_viewed_at,omitempty"`
}

type DgraphDocList struct {
	Docs  []*DgraphDoc `json:"docs"`
	Count uint64       `json:"count"`
}

type DgraphBoard struct {
	Uid   string   `json:"uid,omitempty"`
	Uuid  string   `json:"board_uuid,omitempty"`
	DType []string `json:"dgraph.type,omitempty"`
	Title string   `json:"board_title,omitempty"`
	State string   `json:"board_state,omitempty"`
	// StateKey points to the gzipped Yjs canvas state stored in object storage
	// (MinIO). Large boards keep their blob out of dgraph; State is resolved
	// from this object at read time. board_state remains only as a legacy
	// fallback for boards saved before the object-storage migration.
	StateKey       string        `json:"board_state_key,omitempty"`
	Snippet        string        `json:"board_snippet,omitempty"`
	ThumbnailKey   string        `json:"board_thumbnail_key,omitempty"`
	IsPrivate      *bool         `json:"board_private,omitempty"`
	MqttTopic      string        `json:"board_mqtt_topic,omitempty"`
	CanProtect     bool          `json:"board_can_protect,omitempty"` // may the reader protect and lift objects (miro-44); getBoardInfo sets it, never Dgraph
	CreatedBy      *DgraphUser   `json:"board_created_by,omitempty"`
	EditingUser    []*DgraphUser `json:"board_editing_users,omitempty"`
	ReadingUser    []*DgraphUser `json:"board_reading_users,omitempty"`
	CommentingUser []*DgraphUser `json:"board_commenting_users,omitempty"`
	// CoOwners are the board's co-owners (miro-32): each is an editor too, so
	// every read and edit rule counts them as one; HasOwnerAccess is the
	// reader's count of them, as HasEditAccess is of the editors.
	CoOwners       []*DgraphUser `json:"board_owning_users,omitempty"`
	HasOwnerAccess uint8         `json:"board_owner_access,omitempty"`
	// EditorsShare is whether the board's editors may share it: invite people
	// and make guest links. Absent is on (miro-32, the lead's R3).
	EditorsShare *bool `json:"board_editors_share,omitempty"`
	// CanShare and CanManage are what getBoardInfo offers the reader
	// (business/Board MayShare, CanManage); never Dgraph's.
	CanShare  bool `json:"board_can_share,omitempty"`
	CanManage bool `json:"board_can_manage,omitempty"`
	// CanComment is whether getBoardInfo offers the reader the comment box
	// (business/Board CanComment); never Dgraph's.
	CanComment       bool             `json:"board_can_comment,omitempty"`
	HasReadAccess    uint8            `json:"board_read_access,omitempty"`
	HasEditAccess    uint8            `json:"board_edit_access,omitempty"`
	HasCommentAccess uint8            `json:"board_comment_access,omitempty"`
	CreatedAt        *time.Time       `json:"board_created_at,omitempty"`
	UpdatedAt        *time.Time       `json:"board_updated_at,omitempty"`
	DeletedAt        *time.Time       `json:"board_deleted_at,omitempty"`
	LinkedTasks      []*DgraphTask    `json:"linked_tasks,omitempty"`    // query-only: tasks linking this board
	LinkedProjects   []*DgraphProject `json:"linked_projects,omitempty"` // query-only: projects linking this board
	// Scratch marks a deleted board that was never anyone's to keep: one the
	// app made and took away again (an import's board it couldn't record, a
	// demo seed's spare). Deleted boards leaves it out; no restore takes it.
	Scratch *bool `json:"board_scratch,omitempty"`
}

type DgraphBoardList struct {
	Boards []*DgraphBoard `json:"boards"`
	Count  uint64         `json:"count"`
}

type DgraphRecordingList struct {
	Recordings []*DgraphRecording `json:"recordings"`
	Count      uint64             `json:"count"`
}

type DgraphTaskActivity struct {
	Uid       string      `json:"uid,omitempty"`
	Uuid      string      `json:"activity_uuid,omitempty"`
	DType     []string    `json:"dgraph.type,omitempty"`
	CreatedBy *DgraphUser `json:"activity_by,omitempty"`
	Type      string      `json:"activity_type,omitempty"`
	LogTime   *time.Time  `json:"activity_time,omitempty"`
	PrevState string      `json:"activity_prev_state,omitempty"`
	NextState string      `json:"activity_next_state,omitempty"`
}

type DgraphTask struct {
	Uid                   string          `json:"uid,omitempty"`
	Uuid                  string          `json:"task_uuid,omitempty"`
	DType                 []string        `json:"dgraph.type,omitempty"`
	Type                  string          `json:"task_type,omitempty"`
	Id                    string          `json:"id,omitempty"`
	Name                  string          `json:"task_name,omitempty"`
	ParentTask            *DgraphTask     `json:"task_parent_task,omitempty"`
	Status                string          `json:"task_status,omitempty"`
	Label                 *string         `json:"task_label,omitempty"`
	Priority              string          `json:"task_priority,omitempty"`
	Mentions              *DgraphMentions `json:"task_mentions,omitempty"`
	Description           *string         `json:"task_description,omitempty"`
	Assignee              *DgraphUser     `json:"task_assignee,omitempty"`
	GoogleCalendarEventId *string         `json:"task_google_calendar_id,omitempty"`
	GitHubIssueNumber     *int            `json:"task_github_issue_number,omitempty"`
	GitHubIssueURL        *string         `json:"task_github_issue_url,omitempty"`
	GitHubPRNumber        *int            `json:"task_github_pr_number,omitempty"`
	GitHubPRURL           *string         `json:"task_github_pr_url,omitempty"`
	GitHubBranch          *string         `json:"task_github_branch,omitempty"`
	GitHubPRState         *string         `json:"task_github_pr_state,omitempty"`
	GitHubPRCheckStatus   *string         `json:"task_github_pr_check_status,omitempty"`
	GitHubPRReviewState   *string         `json:"task_github_pr_review_state,omitempty"`
	GitHubPRIsDraft       *bool           `json:"task_github_pr_is_draft,omitempty"`
	SubTaskCount          uint32          `json:"task_sub_task_count,omitempty"`
	// SubTaskDone is how many of its live sub-tasks are done or cancelled,
	// for the progress ring beside the count (the backlog, B3).
	SubTaskDone uint32        `json:"task_sub_task_done,omitempty"`
	SubTasks    []*DgraphTask `json:"task_sub_tasks,omitempty"`
	DueDate     *time.Time    `json:"task_due_date,omitempty"`
	// DueWhileAway: the assignee's time off covers DueDate, as the reader may
	// know it (business/Project MarkDueWhileAway): an answer, never stored.
	DueWhileAway bool                  `json:"due_while_away,omitempty"`
	StartDate    *time.Time            `json:"task_start_date,omitempty"`
	Project      *DgraphProject        `json:"task_project,omitempty"`
	Activity     []*DgraphTaskActivity `json:"task_activities,omitempty"`
	// How many history lines the task has, and whether lines older than
	// those in Activity are left: answers only, never stored.
	ActivityCount   int                 `json:"task_activity_count,omitempty"`
	ActivityHasMore bool                `json:"task_activity_has_more,omitempty"`
	Team            *DgraphTeam         `json:"task_team,omitempty"`
	Attachments     []*DgraphAttachment `json:"task_attachments,omitempty"`
	CommentCount    uint32              `json:"task_comment_count,omitempty"`
	Comments        []*DgraphComment    `json:"task_comments,omitempty"`
	CreatedBy       *DgraphUser         `json:"task_created_by,omitempty"`
	CreatedAt       *time.Time          `json:"task_created_at,omitempty"`
	UpdatedAt       *time.Time          `json:"task_updated_at,omitempty"`
	// When the task entered its current status: "time in status" on a board.
	StatusSince  *time.Time     `json:"task_status_since,omitempty"`
	DeletedAt    *time.Time     `json:"task_deleted_at,omitempty"`
	LinkedDocs   []*DgraphDoc   `json:"linked_docs,omitempty"`
	LinkedBoards []*DgraphBoard `json:"linked_boards,omitempty"`
	// Rank orders the task within its kanban column; see business/TaskRank.
	Rank *float64 `json:"task_rank,omitempty"`
	// The tasks it waits on (finish-to-start) and, read through the reverse
	// edge, the tasks waiting on it; see business/Task/taskDependency.go.
	BlockedBy []*DgraphTask `json:"task_blocked_by,omitempty"`
	Blocks    []*DgraphTask `json:"task_blocks,omitempty"`
	// On a task inside another's BlockedBy: how that dependency works, from
	// the edge's facets. No kind is finish to start; DependencyLag is days
	// after (negative: ahead).
	DependencyKind string `json:"task_blocked_by|kind,omitempty"`
	DependencyLag  int    `json:"task_blocked_by|lag,omitempty"`
	// The same, on a task inside another's Blocks: Dgraph names a facet read
	// through an alias after the alias.
	BlocksKind string `json:"task_blocks|kind,omitempty"`
	BlocksLag  int    `json:"task_blocks|lag,omitempty"`
	// How many of the tasks it waits on are still open (TASK_BLOCKED_OPEN).
	BlockedOpen uint32 `json:"task_blocked_open,omitempty"`
	// How many open tasks wait on it (TASK_BLOCKING_OPEN): My work's focus.
	BlockingOpen uint32 `json:"task_blocking_open,omitempty"`
	// FocusReason is why My work's focus order puts it where it is
	// (domain/Task SortFocus): urgent, sla_at_risk, blocking, this_cycle or
	// none.
	FocusReason string `json:"task_focus_reason,omitempty"`
	// EstimateMinutes is how long the task should take; 0 or unset is none.
	EstimateMinutes *int `json:"task_estimate_minutes,omitempty"`
	// EstimatePoints is how big the task is on its project's estimate scale
	// (business/EstimateScale); unset is none, since zero can be a size.
	EstimatePoints *float64 `json:"task_estimate_points,omitempty"`
	// The project's own status the task is in, if any, and its name at the
	// time it was set (kept in step on rename). Status above holds the built-in
	// category it belongs to; see business/TaskStatus.
	CustomStatus     *string `json:"task_custom_status,omitempty"`
	CustomStatusName *string `json:"task_custom_status_name,omitempty"`
	// Fields is the task's values of its project's custom fields, by field id.
	// They live in Postgres and are laid over a task read for the app; they
	// are never written to Dgraph (see models/dgraph/Task). See business/TaskField.
	Fields map[string]json.RawMessage `json:"task_fields,omitempty"`
	// Milestone is the milestone the task is in (Postgres task_milestones),
	// laid over a list's rows for grouping by milestone (linear-30); never
	// written to Dgraph.
	Milestone *TaskMilestone `json:"task_milestone,omitempty"`
	// Access is what the person it was read for may do with it (Work Access,
	// set after the read). Never stored.
	Access *TaskAccess `json:"task_access,omitempty"`
	// Key is the task's key, its project's key and its number ("Q4-12"), and
	// WorkType its type when it isn't a plain Task. Both live in Postgres and
	// are laid over a task read for the app (business/TaskKeys); never stored
	// in the graph.
	Key      string        `json:"task_key,omitempty"`
	WorkType *TaskWorkType `json:"task_work_type,omitempty"`
	// SLA is where the task's SLA timer stands, laid over a task read for
	// its project's members (business/SLA); never stored in the graph.
	SLA *TaskSLA `json:"task_sla,omitempty"`
	// Hidden marks what a reader who may not see a restricted task is shown
	// of it where a link to it stays (a parent, a dependency): that a task is
	// there, and nothing of which, not even its id (models/taskread Stub;
	// V-678, main's C1). Never stored.
	Hidden bool `json:"task_hidden,omitempty"`
	// StubOf is the id of the task a stub stands for, kept for the server's
	// own checks after a read (workAccess.KeepSeenEnds reads its project)
	// and never answered or stored.
	StubOf string `json:"-"`
	// Restricted marks a restricted task the reader may see, for the lock on
	// its row, card and panel (WA2b): set by models/taskread on every answer
	// it keeps, never stored, never on a task the reader can't see.
	Restricted bool `json:"task_restricted,omitempty"`
	// Waiting is the task's open request for approval, laid over a board's
	// read so its card says it's waiting (business/Approvals MarkWaiting);
	// never stored.
	Waiting *TaskWaiting `json:"task_waiting,omitempty"`
}

// TaskWaiting is a task's open request for approval as its board card shows
// it: the request, and the status it asks to move the task to.
type TaskWaiting struct {
	ApprovalID string `json:"approval_id"`
	ToStatus   string `json:"to_status"`
}

// TaskSLA is where a task's SLA timer stands as the app shows it: on_track,
// at_risk, breached or met, when it is due, and from when it is at risk.
type TaskSLA struct {
	State  string     `json:"state"`
	DueAt  *time.Time `json:"due_at,omitempty"`
	RiskAt *time.Time `json:"risk_at,omitempty"`
}

// TaskWorkType is a task's type as the app shows it: a built-in one (Builtin
// names it: bug, feature, milestone, approval, request) or its project's own
// (business/WorkTaxonomy).
type TaskWorkType struct {
	ID      string `json:"id"`
	Builtin string `json:"builtin,omitempty"`
	Name    string `json:"name"`
	Icon    string `json:"icon"`
}

// DgraphMemoryItem is the GraphRAG projection of a workspace_memory_items
// row. It exists so the structured knowledge layer is queryable as a GRAPH
// — "open commitments owned by @x in #channel", "decisions linked to this
// project" — joining memory to the people/channels/projects it concerns.
// Postgres remains the system of record; this is a denormalized, linked
// mirror keyed by mem_uuid (the Postgres row id).
type DgraphMemoryItem struct {
	Uid        string         `json:"uid,omitempty"`
	Uuid       string         `json:"mem_uuid,omitempty"`
	DType      []string       `json:"dgraph.type,omitempty"`
	Kind       string         `json:"mem_kind,omitempty"`
	Content    string         `json:"mem_content,omitempty"`
	Status     string         `json:"mem_status,omitempty"`
	Confidence int            `json:"mem_confidence,omitempty"`
	DueAt      *time.Time     `json:"mem_due_at,omitempty"`
	GrpID      string         `json:"mem_grp_id,omitempty"`
	Owner      *DgraphUser    `json:"mem_owner,omitempty"`
	Channel    *DgraphChannel `json:"mem_channel,omitempty"`
	Project    *DgraphProject `json:"mem_project,omitempty"`
	CreatedAt  *time.Time     `json:"mem_created_at,omitempty"`
	UpdatedAt  *time.Time     `json:"mem_updated_at,omitempty"`
}

// BoardClosedLimit is how many of a board's done (and cancelled) tasks come
// back, newest first. Those columns only grow, and a project with years of
// finished work sent all of it to every board load; the *_count fields carry
// the real totals.
const BoardClosedLimit = 200

// BoardClosedMax is the most a board may ask for with "show more".
const BoardClosedMax = 2000

type DgraphEvent struct {
	Uid                   string        `json:"uid,omitempty"`
	Uuid                  string        `json:"event_uuid,omitempty"`
	DType                 []string      `json:"dgraph.type,omitempty"`
	Title                 string        `json:"event_title,omitempty"`
	Description           string        `json:"event_description,omitempty"`
	StartTime             *time.Time    `json:"event_start_time,omitempty"`
	EndTime               *time.Time    `json:"event_end_time,omitempty"`
	AllDay                bool          `json:"event_all_day,omitempty"`    // answers only, never saved: a Google all-day event, placed by its dates
	StartDate             string        `json:"event_start_date,omitempty"` // with AllDay: its first day, YYYY-MM-DD
	EndDate               string        `json:"event_end_date,omitempty"`   // with AllDay: the day after its last, as Google gives it
	CreatedBy             *DgraphUser   `json:"event_created_by,omitempty"`
	GoogleCalendarEventId *string       `json:"event_google_calendar_id,omitempty"`
	Participants          []*DgraphUser `json:"event_participants,omitempty"`
	CreatedAt             *time.Time    `json:"event_created_at,omitempty"`
	UpdatedAt             *time.Time    `json:"event_updated_at,omitempty"`
	DeletedAt             *time.Time    `json:"event_deleted_at,omitempty"`
	// IsFocus marks focus time: the creator's notifications pause while it runs.
	IsFocus *bool `json:"event_is_focus,omitempty"`
	// IsAway marks time off: the creator is away, and the workload counts
	// those working days out of their capacity.
	IsAway *bool `json:"event_is_away,omitempty"`
	// WorkingLocation is where its creator works that day, for a working
	// location ("Home", "Office"): calendar head 5d.
	WorkingLocation string `json:"event_working_location,omitempty"`
	// Booking is set, on an answer to its creator only, when a guest booked
	// this event through one of their booking pages. Never stored.
	Booking *EventBooking `json:"event_booking,omitempty"`
	// Guests are its guests' answers, as the reader may see them (calendar
	// A2, from the one store): members by uuid, and guests invited by email
	// by name and address. Answers only, never stored here.
	Guests []EventGuest `json:"event_guests,omitempty"`
	// Reminders are the reader's own reminders for it, minutes before
	// (calendar A5, the one store): empty for none, and RemindersDefault
	// when they set none and these are the default's.
	Reminders        *[]int `json:"event_reminders,omitempty"`
	RemindersDefault bool   `json:"event_reminders_default,omitempty"`
	// RemindersEmail are those of Reminders that come by email, not as a
	// pop-up (calendar head A).
	RemindersEmail *[]int `json:"event_reminders_email,omitempty"`
	// Hue is the colour its organiser gave it, and Location where it is
	// (the calendar's Event Form, from the one store), so the grid draws
	// each event in its own colour. Answers only, never stored here.
	Hue      string `json:"event_hue,omitempty"`
	Location string `json:"event_location,omitempty"`
	// Zone is a timed event's own zone (IANA), and EndZone the one it ends in
	// when that's another (calendar head 6): a card says the event's own time
	// where it isn't the reader's. UTC, what an event gets when none was
	// given, isn't said. Answers only, never stored here.
	Zone    string `json:"event_zone,omitempty"`
	EndZone string `json:"event_end_zone,omitempty"`
	// CalendarID is the calendar it is on (calendar A6, from the one store),
	// so the web shows, hides and colours it with that calendar: your own, one
	// an import brought, or a project's. Answers only, never stored here.
	CalendarID string `json:"event_calendar_id,omitempty"`
	// ReadOnly is an event a subscribed calendar brought (calendar B8): seen
	// whole, changed only where that calendar is published. Answers only.
	ReadOnly bool `json:"event_read_only,omitempty"`
	// Task is a task block's task (calendar B1, gcal-new-task-blocks), as the
	// reader may read it. Answers only, never stored here.
	Task *EventTask `json:"event_task,omitempty"`
	// Call is the event's own call (calendar B11), while its address answers.
	// Answers only, never stored here.
	Call *EventCall `json:"event_call,omitempty"`
	// Room is the event's call room, which every OneCamp event has (gcal-15
	// head B): where a member joins it. Answers only, never stored here.
	Room *EventRoom `json:"event_room,omitempty"`
}

// EventRoom is an event's call room as its readers see it (gcal-15 head B):
// the app's page a member joins it at, and whether a guest link may be added
// to it (guest access and its rooms on). No secret: the page asks for a
// token, by the event's own rule, when someone joins.
type EventRoom struct {
	Join       string `json:"join"`
	GuestLinks bool   `json:"guest_links"`
}

// EventCall is an event's own call as its readers see it: the address its
// guests come in at ("weekly-sync-3f9a1c2e", "/r/weekly-sync-3f9a1c2e"); a
// member opening it comes in as themselves. Room, the call's room, stays on
// the server.
type EventCall struct {
	Room    string `json:"-"`
	Slug    string `json:"slug"`
	Address string `json:"address"`
	// InviteesWait is whether its invitees knock like anyone from outside, its
	// host having turned their way in by invitation off (meet-02).
	InviteesWait bool `json:"invitees_wait"`
}

// EventTask is the task a task block is time for: its uuid always, and its
// name, where it stands and its project when the reader may read the task.
// The calendar's answers carry it (the one store), never the graph.
type EventTask struct {
	UUID        string `json:"task_uuid"`
	Name        string `json:"task_name,omitempty"`
	Status      string `json:"task_status,omitempty"`
	ProjectUUID string `json:"project_uuid,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	// BlockedOpen is how many open tasks it waits on in the reader's
	// projects (TASK_BLOCKED_OPEN), and BlockedBy the first of them, by its
	// uuid and name, when the reader may read it (CAL51-TB).
	BlockedOpen int          `json:"task_blocked_open,omitempty"`
	BlockedBy   []*EventTask `json:"task_blocked_by,omitempty"`
}

// EventGuest is one guest's answer to an event: needs_action, accepted,
// declined or tentative, with their note.
type EventGuest struct {
	UserUUID string `json:"user_uuid,omitempty"`
	Email    string `json:"email,omitempty"`
	Name     string `json:"name,omitempty"`
	Role     string `json:"role"`
	Response string `json:"response"`
	Note     string `json:"note,omitempty"`
	// Invite, to the organiser alone, says whether a guest by email was
	// emailed their invitation: sent, not_sent or failed.
	Invite string `json:"invite,omitempty"`
	// Proposal is another time the guest proposed, for its proposer and
	// whoever may change the event alone.
	Proposal *EventProposal `json:"proposal,omitempty"`
	// OutOfOffice says their decline is their out of office's (calendar head 5c).
	OutOfOffice bool `json:"out_of_office,omitempty"`
}

// EventProposal is a time a guest proposed for an event.
type EventProposal struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// EventBooking is what a booked event's creator sees of its booking: who
// booked it, through which page, and whether the guest is told (by email)
// when the event is moved or deleted.
type EventBooking struct {
	GuestName string `json:"guest_name"`
	PageTitle string `json:"page_title"`
	GuestTold bool   `json:"guest_told"`
}

// const TASK_STATUS_TODO = "todo"
// const TASK_STATUS_INPROGRESS = "inProgress"
// const TASK_STATUS_BACKLOG = "backlog"
// const TASK_STATUS_INREVIEW = "inReview"
// const TASK_STATUS_CANCELED = "canceled"
// const TASK_STATUS_DONE = "done"

type DgraphProject struct {
	Uid              string        `json:"uid,omitempty"`
	Uuid             string        `json:"project_uuid,omitempty"`
	DType            []string      `json:"dgraph.type,omitempty"`
	Name             string        `json:"project_name,omitempty"`
	Status           string        `json:"project_status,omitempty"`
	Tasks            []*DgraphTask `json:"project_tasks,omitempty"`
	TasksTodo        []*DgraphTask `json:"project_tasks_todo,omitempty"`        // not used in DB only used in query
	TasksInProgresss []*DgraphTask `json:"project_tasks_in_progress,omitempty"` // not used in DB only used in query
	TasksBacklog     []*DgraphTask `json:"project_tasks_backlog,omitempty"`     // not used in DB only used in query
	TasksInReview    []*DgraphTask `json:"project_tasks_in_review,omitempty"`   // not used in DB only used in query
	TasksCanceled    []*DgraphTask `json:"project_tasks_canceled,omitempty"`    // not used in DB only used in query
	TasksDone        []*DgraphTask `json:"project_tasks_done,omitempty"`        // not used in DB only used in query
	// The real totals of the two closed columns, which a board loads only the newest of.
	TasksDoneCount     int `json:"project_tasks_done_count,omitempty"`
	TasksCanceledCount int `json:"project_tasks_canceled_count,omitempty"`
	// ColumnCounts is how many tasks each column of a board holds, by
	// built-in status or custom status id (see ColumnCounts). Never stored.
	ColumnCounts     map[string]int      `json:"project_column_counts,omitempty"`
	Attachments      []*DgraphAttachment `json:"project_attachments,omitempty"`
	Team             *DgraphTeam         `json:"project_team,omitempty"`
	TaskCount        uint64              `json:"project_task_count,omitempty"`
	IsProjectAdmin   uint8               `json:"project_is_admin,omitempty"`  // not used in DB only used in query
	IsProjectMember  uint8               `json:"project_is_member,omitempty"` // not used in DB only used in query
	Members          []*DgraphUser       `json:"project_members,omitempty"`
	MemberCount      uint32              `json:"project_member_count,omitempty"`
	NotificationType string              `json:"notification_type,omitempty"`
	Admins           []*DgraphUser       `json:"project_admins,omitempty"`
	CreatedBy        *DgraphUser         `json:"project_created_by,omitempty"`
	CreatedAt        *time.Time          `json:"project_created_at,omitempty"`
	UpdatedAt        *time.Time          `json:"project_updated_at,omitempty"`
	DeletedAt        *time.Time          `json:"project_deleted_at,omitempty"`
	LinkedDocs       []*DgraphDoc        `json:"linked_docs,omitempty"`
	LinkedBoards     []*DgraphBoard      `json:"linked_boards,omitempty"`
	// Access is what the person it was read for may do in it (Work Access,
	// set after the read). Never stored.
	Access *ProjectAccess `json:"project_access,omitempty"`
	// Key is the project's key ("Q4"), which lives in Postgres, laid over a
	// project read for the app (business/TaskKeys LayProjects); never stored
	// in the graph.
	Key string `json:"project_key,omitempty"`
	// Triage is the project's triage as its reader may see it, laid over the
	// single-project read (business/Triage Lay); never stored in the graph.
	// None where triage is off or the reader may not read its queue.
	Triage *ProjectTriage `json:"project_triage,omitempty"`
	// DefaultView is the id of the project's default view (linear-30), read
	// with a task list's first page in the same batch as its task facts
	// (business/Project) and lifted by the controller into its answer's
	// "default_view"; never stored, never in the project's own JSON.
	DefaultView string `json:"-"`
}

type DgraphTeam struct {
	Uid         string           `json:"uid,omitempty"`
	Uuid        string           `json:"team_uuid,omitempty"`
	DType       []string         `json:"dgraph.type,omitempty"`
	Projects    []*DgraphProject `json:"team_projects,omitempty"`
	Name        string           `json:"team_name,omitempty"`
	Members     []*DgraphUser    `json:"team_members,omitempty"`
	MemberCount uint32           `json:"team_member_count,omitempty"`
	IsAdmin     uint8            `json:"team_is_admin,omitempty"`
	IsMember    uint8            `json:"team_is_member,omitempty"`
	Admins      []*DgraphUser    `json:"team_admins,omitempty"`
	CreatedBy   *DgraphUser      `json:"team_created_by,omitempty"`
	CreatedAt   *time.Time       `json:"team_created_at,omitempty"`
	UpdatedAt   *time.Time       `json:"team_updated_at,omitempty"`
	DeletedAt   *time.Time       `json:"team_deleted_at,omitempty"`
}

type DgraphUserStatusEmoji struct {
	Uid       string     `json:"uid,omitempty"`
	DType     []string   `json:"dgraph.type,omitempty"`
	EmojiUuid string     `json:"status_user_emoji_id,omitempty"`
	EmojiDesc string     `json:"status_user_emoji_desc,omitempty"`
	ExpiryAt  *time.Time `json:"status_user_emoji_expiry_at,omitempty"`
	ExpiryIn  string     `json:"status_user_emoji_expiry_in,omitempty"`
	// When it was set: of a person's statuses in force, the one set last is
	// their status (domain/User CurrentEmojiStatus).
	SetAt *time.Time `json:"status_user_emoji_set_at,omitempty"`
}

// status_user_emoji_id
// 			status_user_emoji_desc
// 			status_user_emoji_expiry

const TASK_STATUS_TODO = "todo"
const TASK_STATUS_INPROGRESS = "inProgress"
const TASK_STATUS_BACKLOG = "backlog"
const TASK_STATUS_INREVIEW = "inReview"
const TASK_STATUS_CANCELED = "canceled"
const TASK_STATUS_DONE = "done"

var VALID_TASK_STATUSES = []string{TASK_STATUS_TODO, TASK_STATUS_INPROGRESS, TASK_STATUS_BACKLOG, TASK_STATUS_CANCELED, TASK_STATUS_DONE, TASK_STATUS_INREVIEW}

// TASK_OPEN_FILTER matches tasks still to do: not done and not canceled. A
// canceled task is finished too, so it is never overdue, never incomplete and
// never upcoming. A project's own statuses count as their category, which is
// what task_status holds, so this covers them. Every "open", "overdue" and
// "upcoming" query uses it rather than spelling its own.
const TASK_OPEN_FILTER = `not eq(task_status, "` + TASK_STATUS_DONE + `") AND not eq(task_status, "` + TASK_STATUS_CANCELED + `")`

// TASK_CLOSED_FILTER matches finished tasks, done or canceled: what
// TASK_OPEN_FILTER leaves out.
const TASK_CLOSED_FILTER = `(eq(task_status, "` + TASK_STATUS_DONE + `") OR eq(task_status, "` + TASK_STATUS_CANCELED + `"))`

// TASK_LIVE_FILTER keeps the tasks nobody deleted (a live task's
// task_deleted_at is the zero time).
const TASK_LIVE_FILTER = `not gt(task_deleted_at, "1970-01-01T00:00:00Z")`

// TASK_BLOCKED_OPEN counts the live, open tasks a task waits on: its
// "blocked" badge on a board, a list and the timeline.
// Only finish to start counts, as a dependency with no kind is: the task
// can't start while the other is open. The other kinds hang on the other
// starting, which an open task may well have, or on finishing. (A NOT facet
// filter keeps the edges without the facet.) Only blockers in a project the
// reader is in count (DG10b): a blocker in another project they can't see
// isn't there for them, not even as a number. The query must define
// readerProjects (ReaderProjectsVar).
const TASK_BLOCKED_OPEN = `task_blocked_open: count(task_blocked_by ` + TASK_OPEN_BLOCKERS + `)`

// TASK_BLOCKING_OPEN counts the live, open tasks that wait on a task, by the
// same edges TASK_BLOCKED_OPEN counts from the other end (finish to start,
// only in a project the reader is in): "Blocking N" in My work's focus order.
const TASK_BLOCKING_OPEN = `task_blocking_open: count(~task_blocked_by ` + TASK_OPEN_BLOCKERS + `)`

// TASK_OPEN_BLOCKERS is the task_blocked_by edges TASK_BLOCKED_OPEN counts,
// for a read that names them too (a calendar block's first blocker).
const TASK_OPEN_BLOCKERS = `@facets(NOT eq(kind, "ss") AND NOT eq(kind, "ff") AND NOT eq(kind, "sf")) @filter(` + TASK_LIVE_FILTER + ` AND ` + TASK_OPEN_FILTER + ` AND uid_in(task_project, uid(readerProjects)))`

const TASK_PRIORITY_URGENT = "urgent"
const TASK_PRIORITY_HIGH = "high"
const TASK_PRIORITY_MEDIUM = "medium"
const TASK_PRIORITY_LOW = "low"

// VALID_TASK_PRIORITIES are the priorities a task can have, from the most
// pressing; "" is none (priority.go).
var VALID_TASK_PRIORITIES = []string{TASK_PRIORITY_URGENT, TASK_PRIORITY_HIGH, TASK_PRIORITY_MEDIUM, TASK_PRIORITY_LOW}

const ACTIVITY_TYPE_NAME = "nameUpdate"
const ACTIVITY_TYPE_LABEL = "labelUpdate"
const ACTIVITY_TYPE_STATUS = "statusUpdate"
const ACTIVITY_TYPE_PRIORITY = "priorityUpdate"
const ACTIVITY_TYPE_ASSIGNEE = "assigneeUpdate"
const ACTIVITY_TYPE_START_DATE = "startDateUpdate"
const ACTIVITY_TYPE_END_DATE = "endDateUpdate"
const ACTIVITY_TYPE_DESC = "descUpdate"
const ACTIVITY_TYPE_ADD_ATACHMENT = "attachmentAdd"
const ACTIVITY_TYPE_REMOVE_ATACHMENT = "attachmentRemove"
const ACTIVITY_TYPE_ADD_SUB_TASK = "subTaskAdd"
const ACTIVITY_TYPE_DELETE_SUB_TASK = "subTaskDelete"
const ACTIVITY_TYPE_UNDELETE_SUB_TASK = "subTaskUnDelete"
const ACTIVITY_TYPE_ADD_COMMENT = "commentAdd"
const ACTIVITY_TYPE_UPDATE_COMMENT = "commentUpdate"
const ACTIVITY_TYPE_DELETE_COMMENT = "commentDelete"
const ACTIVITY_TYPE_DELETE_TASK = "taskDelete"
const ACTIVITY_TYPE_UNDELETE_TASK = "taskUnDelete"
const ACTIVITY_TYPE_CREATE_TASK = "taskCreate"

// A dependency added to or taken off the task that waits: NextState (added)
// or PrevState (taken off) holds the other task's uuid.
const ACTIVITY_TYPE_ADD_DEPENDENCY = "dependencyAdd"
const ACTIVITY_TYPE_ESTIMATE = "estimate"

// A task's points set or taken off: PrevState and NextState hold the points
// before and after, "" for none.
const ACTIVITY_TYPE_POINTS = "points"

// A custom field's value set or cleared: NextState holds the field's name.
const ACTIVITY_TYPE_FIELD = "fieldUpdate"

// A task's type changed: PrevState and NextState hold the types' names
// (business/WorkTaxonomy).
const ACTIVITY_TYPE_WORK_TYPE = "typeUpdate"
const ACTIVITY_TYPE_REMOVE_DEPENDENCY = "dependencyRemove"

// A typed link (relates, duplicates, clones) added to or taken off, on both
// its tasks: NextState holds the other task's uuid, PrevState the link as
// this task reads it ("relates to", "is duplicated by"). Blocking is a
// dependency, never a link.
const ACTIVITY_TYPE_ADD_LINK = "linkAdd"
const ACTIVITY_TYPE_REMOVE_LINK = "linkRemove"

// A task moved in the hierarchy: PrevState and NextState hold the uuids of
// the task it sat under and the one it sits under now, "" for the top. The
// task it left writes ACTIVITY_TYPE_REMOVE_SUB_TASK (NextState: the moved
// task's uuid); the one it went under, ACTIVITY_TYPE_ADD_SUB_TASK with its
// name, as making a sub-task does.
const ACTIVITY_TYPE_PARENT = "parentUpdate"
const ACTIVITY_TYPE_REMOVE_SUB_TASK = "subTaskRemove"

// TaskMilestone is a task's milestone on a list's row: its id and name.
type TaskMilestone struct {
	Id   string `json:"id"`
	Name string `json:"name"`
}
