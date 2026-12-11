package models

type OpenSearchPost struct {
	Uuid               string  `json:"post_id,omitempty"`
	PostBody           string  `json:"post_body,omitempty"`
	PostByUserUuid     string  `json:"post_by_user_id,omitempty"`
	PostByUserFullName string  `json:"post_by_user_full_name,omitempty"`
	PostByProfile      *string `json:"post_by_profile,omitempty"`
	PostChannelUuid    string  `json:"post_ch_id,omitempty"`
	PostCreatedAt      int64   `json:"created_date,omitempty"`
	PostUpdatedAt      int64   `json:"updated_date,omitempty"`
	PostDeletedAt      *int64  `json:"deleted_date"`
	PostChannelName    string  `json:"post_ch_name,omitempty"`
	// ChannelArchived is set while the post's channel is archived
	// (MarkChannelArchivedInOpenSearch), never by a writer of the entry.
	ChannelArchived *bool `json:"channel_archived,omitempty"`
}

type OpenSearchChatParticipants struct {
	Uuid       string  `json:"user_uuid,omitempty"`
	ProfileKey *string `json:"user_profile_object_key,omitempty"`
	Name       string  `json:"user_name,omitempty"`
}

type OpenSearchChat struct {
	Uuid               string                        `json:"chat_id,omitempty"`
	ChatBody           string                        `json:"chat_body,omitempty"`
	ChatByUserUuid     string                        `json:"chat_by_user_id,omitempty"`
	ChatByUserFullName string                        `json:"chat_by_user_full_name,omitempty"`
	ChatParticipants   []*OpenSearchChatParticipants `json:"chat_participants,omitempty"`
	ChatByProfile      *string                       `json:"chat_by_profile,omitempty"`
	ChatGrpId          string                        `json:"chat_grp_id,omitempty"`
	ChatCreatedAt      int64                         `json:"created_date,omitempty"`
	ChatUpdatedAt      int64                         `json:"updated_date,omitempty"`
	ChatDeletedAt      *int64                        `json:"deleted_date"`
}

type OpenSearchComment struct {
	Uuid                        string                        `json:"comment_id,omitempty"`
	CommentBody                 string                        `json:"comment_body,omitempty"`
	CommentByUserUuid           string                        `json:"comment_by_user_id,omitempty"`
	CommentByUserFullName       string                        `json:"comment_by_user_full_name,omitempty"`
	CommentByProfile            *string                       `json:"comment_by_profile,omitempty"`
	CommentChatGrpId            string                        `json:"comment_chat_grp_id,omitempty"`
	CommentChatFromUserUuid     string                        `json:"comment_chat_from_user_id,omitempty"`
	CommentChatFromUserFullName string                        `json:"comment_chat_from_user_full_name,omitempty"`
	CommentChatParticipants     []*OpenSearchChatParticipants `json:"comment_chat_participants,omitempty"`
	CommentDocUuid              string                        `json:"comment_doc_id,omitempty"`
	CommentDocTitle             string                        `json:"comment_doc_title,omitempty"`
	CommentChannelUuid          string                        `json:"comment_channel_id,omitempty"`
	CommentChannelName          string                        `json:"comment_channel_name,omitempty"`
	CommentPostUuid             string                        `json:"comment_post_id,omitempty"`
	CommentProjectUuid          string                        `json:"comment_project_id,omitempty"`
	CommentProjectName          string                        `json:"comment_project_name,omitempty"`
	CommentTaskUuid             string                        `json:"comment_task_id,omitempty"`
	CommentChatUuid             string                        `json:"comment_chat_id,omitempty"`
	// CommentDocPrivate is set for a comment on a doc only, and then written
	// out, false included: global search grants a public doc's comments by
	// comment_doc_private:false, and a plain bool left false out, so a comment
	// on a public doc was found by nobody it wasn't shared with. Nil for every
	// other comment, which must never carry it (the grant would open them all).
	CommentDocPrivate           *bool    `json:"comment_doc_private,omitempty"`
	CommentDocReadingUsers      []string `json:"comment_doc_reading_users,omitempty"`
	CommentDocEditingUsers      []string `json:"comment_doc_editing_users,omitempty"`
	CommentDocCommentingUsers   []string `json:"comment_doc_commenting_users,omitempty"`
	CommentDocCreatedByUserUuid string   `json:"comment_doc_created_by_user_id,omitempty"`
	// Board comment permission fields. CommentBoardPublic is set true only for
	// a comment on a public board so the search permission clause can grant it
	// to everyone without a blanket term that would leak other comment types.
	CommentBoardUuid              string   `json:"comment_board_id,omitempty"`
	CommentBoardTitle             string   `json:"comment_board_title,omitempty"`
	CommentBoardPublic            bool     `json:"comment_board_public,omitempty"`
	CommentBoardReadingUsers      []string `json:"comment_board_reading_users,omitempty"`
	CommentBoardEditingUsers      []string `json:"comment_board_editing_users,omitempty"`
	CommentBoardCommentingUsers   []string `json:"comment_board_commenting_users,omitempty"`
	CommentBoardCreatedByUserUuid string   `json:"comment_board_created_by_user_id,omitempty"`
	CommentCreatedAt              int64    `json:"created_date,omitempty"`
	CommentUpdatedAt              int64    `json:"updated_date,omitempty"`
	CommentDeletedAt              *int64   `json:"deleted_date"`
	// ChannelArchived: as OpenSearchPost's, for a reply in a channel.
	ChannelArchived *bool `json:"channel_archived,omitempty"`
}

type OpenSearchAttachment struct {
	Uuid                           string                        `json:"attachment_id,omitempty"`
	AttachmentByUserUuid           string                        `json:"attachment_by_user_id,omitempty"`
	AttachmentTaskUuid             string                        `json:"attachment_task_id,omitempty"`
	AttachmentProjectUuid          string                        `json:"attachment_project_id,omitempty"`
	AttachmentFileName             string                        `json:"attachment_file_name,omitempty"`
	AttachmentObjKey               string                        `json:"attachment_object_key,omitempty"`
	AttachmentByUserFullName       string                        `json:"attachment_by_user_full_name,omitempty"`
	AttachmentByProfile            *string                       `json:"attachment_by_profile,omitempty"`
	AttachmentCommentUuid          string                        `json:"attachment_comment_id,omitempty"`
	AttachmentChannelUuid          string                        `json:"attachment_channel_id,omitempty"`
	AttachmentChannelName          string                        `json:"attachment_channel_name,omitempty"`
	AttachmentProjectName          string                        `json:"attachment_project_name,omitempty"`
	AttachmentChatGrpId            string                        `json:"attachment_chat_grp_id,omitempty"`
	AttachmentPostUuid             string                        `json:"attachment_post_id,omitempty"`
	AttachmentChatUuid             string                        `json:"attachment_chat_id,omitempty"`
	AttachmentDocUuid              string                        `json:"attachment_doc_id,omitempty"`
	AttachmentDocTitle             string                        `json:"attachment_doc_title,omitempty"`
	AttachmentChatParticipants     []*OpenSearchChatParticipants `json:"attachment_chat_participants,omitempty"`
	AttachmentChatFromUserUuid     string                        `json:"attachment_chat_from_user_id,omitempty"`
	AttachmentChatFromUserFullName string                        `json:"attachment_chat_from_user_name,omitempty"`
	// AttachmentDocPrivate: as CommentDocPrivate, for a file in a doc's comment.
	AttachmentDocPrivate           *bool    `json:"attachment_doc_private,omitempty"`
	AttachmentDocReadingUsers      []string `json:"attachment_doc_reading_users,omitempty"`
	AttachmentDocEditingUsers      []string `json:"attachment_doc_editing_users,omitempty"`
	AttachmentDocCommentingUsers   []string `json:"attachment_doc_commenting_users,omitempty"`
	AttachmentDocCreatedByUserUuid string   `json:"attachment_doc_created_by_user_id,omitempty"`
	AttachmentCreatedAt            int64    `json:"created_date,omitempty"`
	AttachmentDeletedAt            *int64   `json:"deleted_date"`
	// ChannelArchived: as OpenSearchPost's, for a file in a channel.
	ChannelArchived *bool `json:"channel_archived,omitempty"`
}

type OpenSearchTask struct {
	Uuid                    string  `json:"task_id,omitempty"`
	TaskName                string  `json:"task_name,omitempty"`
	TaskDescription         *string `json:"task_desc,omitempty"`
	TaskAssigneeUuid        *string `json:"task_assignee_user_id,omitempty"`
	TaskAssigneeFullName    string  `json:"task_assignee_user_full_name,omitempty"`
	TaskAssigneeUserProfile *string `json:"task_assignee_profile,omitempty"`
	TaskCreatedAt           int64   `json:"created_date,omitempty"`
	TaskUpdatedAt           int64   `json:"updated_date,omitempty"`
	TaskDeletedAt           *int64  `json:"deleted_date"`
	TaskProjectUuid         string  `json:"task_project_id,omitempty"`
	TaskProjectName         string  `json:"task_project_name,omitempty"`
	TaskStatus              string  `json:"task_status,omitempty"`
	TaskPriority            string  `json:"task_priority,omitempty"`
	TaskLabel               *string `json:"task_label,omitempty"`
	TaskCreatedByUserUuid   string  `json:"task_created_by_user_id,omitempty"`
	// TaskKey is the task's key ("Q4-12"), laid over a search answer
	// (business/GlobalSearch exactKey.go); never indexed.
	TaskKey string `json:"task_key,omitempty"`
}

type OpenSearchDoc struct {
	Uuid                 string   `json:"doc_uuid,omitempty"`
	DocTitle             string   `json:"doc_title,omitempty"`
	DocBody              string   `json:"doc_body,omitempty"`
	DocSnippet           string   `json:"doc_snippet,omitempty"`
	DocCreatedByUserUuid string   `json:"doc_created_by_user_id,omitempty"`
	DocCreatedByFullName string   `json:"doc_created_by_user_full_name,omitempty"`
	DocCreatedByProfile  *string  `json:"doc_created_by_profile,omitempty"`
	DocPrivate           bool     `json:"doc_private,omitempty"`
	DocReadingUsers      []string `json:"doc_reading_users,omitempty"`
	DocEditingUsers      []string `json:"doc_editing_users,omitempty"`
	DocCommentingUsers   []string `json:"doc_commenting_users,omitempty"`
	DocOwnerUserUuid     string   `json:"doc_owner_user_id,omitempty"`
	DocFullAccessUsers   []string `json:"doc_full_access_users,omitempty"`
	DocTeamUUIDs         []string `json:"doc_team_uuids,omitempty"`
	DocSpaceKind         string   `json:"doc_space_kind,omitempty"`
	DocSpaceUUID         string   `json:"doc_space_uuid,omitempty"`
	DocCreatedAt         int64    `json:"created_date,omitempty"`
	DocUpdatedAt         int64    `json:"updated_date,omitempty"`
	DocDeletedAt         *int64   `json:"deleted_date"`
}

// OpenSearchDocEntry is a doc's whole entry in the docs index, as it is
// written: always whole (an index, never a partial update), and with every
// field global search filters by written out, false and empty included.
// OpenSearchDoc, the shape a hit is read back in, leaves those out when they
// are false or empty, and its partial updates left an entry's old values in
// place: no public doc said it was public, so nobody but the people it was
// shared with ever found one; a doc made public again stayed private; and a
// person a doc stopped being shared with went on finding its title and text.
// DeletedAt is left out for a live doc, which a whole write clears.
type OpenSearchDocEntry struct {
	Uuid                 string   `json:"doc_uuid"`
	DocTitle             string   `json:"doc_title"`
	DocBody              string   `json:"doc_body"`
	DocSnippet           string   `json:"doc_snippet"`
	DocCreatedByUserUuid string   `json:"doc_created_by_user_id"`
	DocCreatedByFullName string   `json:"doc_created_by_user_full_name"`
	DocCreatedByProfile  *string  `json:"doc_created_by_profile,omitempty"`
	DocPrivate           bool     `json:"doc_private"`
	DocReadingUsers      []string `json:"doc_reading_users"`
	DocEditingUsers      []string `json:"doc_editing_users"`
	DocCommentingUsers   []string `json:"doc_commenting_users"`
	// Who else reaches the doc (the Access Resolver's sources, I13): its
	// owner, its full-access people, the teams it is shared with at any level,
	// and the space whose members may open it. Written whole, empty included.
	DocOwnerUserUuid   string   `json:"doc_owner_user_id"`
	DocFullAccessUsers []string `json:"doc_full_access_users"`
	DocTeamUUIDs       []string `json:"doc_team_uuids"`
	DocSpaceKind       string   `json:"doc_space_kind"`
	DocSpaceUUID       string   `json:"doc_space_uuid"`
	DocCreatedAt       int64    `json:"created_date,omitempty"`
	DocUpdatedAt       int64    `json:"updated_date,omitempty"`
	DocDeletedAt       *int64   `json:"deleted_date,omitempty"`
}

type OpenSearchBoard struct {
	Uuid                   string   `json:"board_uuid,omitempty"`
	BoardTitle             string   `json:"board_title,omitempty"`
	BoardSnippet           string   `json:"board_snippet,omitempty"`
	BoardCreatedByUserUuid string   `json:"board_created_by_user_id,omitempty"`
	BoardCreatedByFullName string   `json:"board_created_by_user_full_name,omitempty"`
	BoardCreatedByProfile  *string  `json:"board_created_by_profile,omitempty"`
	BoardPrivate           bool     `json:"board_private"`
	BoardReadingUsers      []string `json:"board_reading_users,omitempty"`
	BoardEditingUsers      []string `json:"board_editing_users,omitempty"`
	BoardCommentingUsers   []string `json:"board_commenting_users,omitempty"`
	BoardCreatedAt         int64    `json:"created_date,omitempty"`
	BoardUpdatedAt         int64    `json:"updated_date,omitempty"`
	BoardDeletedAt         *int64   `json:"deleted_date"`
}

// OpenSearchEvent is a calendar event's entry in global search, written whole
// from the calendar's one store (business/Calendar searchEntries.go): a series
// once, never its changed instances, and no event in the trash. The notes, the people it is theirs to see
// and its guests' names are matched, and never sent back in a hit
// (business/GlobalSearch engine.go leaves them out of what a search returns).
type OpenSearchEvent struct {
	Uuid          string `json:"event_uuid,omitempty"`
	EventTitle    string `json:"event_title,omitempty"`
	EventNotes    string `json:"event_notes,omitempty"`
	EventLocation string `json:"event_location,omitempty"`
	EventKind     string `json:"event_kind,omitempty"`
	// When it starts and ends: a timed event's instants, in seconds, kept in
	// its zone EventZone; an all-day event's dates ("2026-10-29", the end the
	// day after its last). A series says when its first instance is.
	EventStart     int64  `json:"event_start,omitempty"`
	EventEnd       int64  `json:"event_end,omitempty"`
	EventStartDate string `json:"event_start_date,omitempty"`
	EventEndDate   string `json:"event_end_date,omitempty"`
	EventZone      string `json:"event_tz,omitempty"`
	EventRepeats   bool   `json:"event_repeats"`
	// Its organiser, or the person whose subscribed calendar it is on.
	EventOrganiserUuid     string `json:"event_organiser_id,omitempty"`
	EventOrganiserFullName string `json:"event_organiser_full_name,omitempty"`
	// EventPeople are those it is theirs to see: its organiser and its member
	// guests. EventGuestNames are its guests' names, kept only while its
	// guests may see one another, so a name never tells anyone who else is
	// invited.
	EventPeople     []string `json:"event_people"`
	EventGuestNames []string `json:"event_guest_names"`
	// The calendar it is on, and the project that calendar is, if any.
	EventCalendarUuid string `json:"event_calendar_id,omitempty"`
	EventProjectUuid  string `json:"event_project_id,omitempty"`
	EventPrivate      bool   `json:"event_private"`
	EventCreatedAt    int64  `json:"created_date,omitempty"`
	EventUpdatedAt    int64  `json:"updated_date,omitempty"`
}

type OpenSearchProject struct {
	Uuid             string `json:"project_id,omitempty"`
	ProjectName      string `json:"project_name,omitempty"`
	ProjectTeamUuid  string `json:"project_team_id,omitempty"`
	ProjectTeamName  string `json:"project_team_name,omitempty"`
	ProjectCreatedAt int64  `json:"created_date,omitempty"`
	ProjectUpdatedAt int64  `json:"updated_date,omitempty"`
	ProjectDeletedAt *int64 `json:"deleted_date"`
}

type OpenSearchChannel struct {
	Uuid             string `json:"ch_id,omitempty"`
	ChannelUUID      string `json:"-"`
	ChannelName      string `json:"ch_name,omitempty"`
	ChannelCreatedAt int64  `json:"created_date,omitempty"`
	ChannelUpdatedAt int64  `json:"updated_date,omitempty"`
	ChannelDeletedAt *int64 `json:"deleted_date"`
}

type OpenSearchUser struct {
	Uuid           string  `json:"user_id,omitempty"`
	UserName       string  `json:"user_name,omitempty"`
	UserEmail      string  `json:"user_email,omitempty"`
	UserCreatedAt  int64   `json:"created_date,omitempty"`
	UserUpdatedAt  int64   `json:"updated_date,omitempty"`
	UserDeletedAt  *int64  `json:"deleted_date"`
	UserFullName   string  `json:"user_full_name,omitempty"`
	UserProfileKey *string `json:"user_profile_object_key,omitempty"`
}

type OpenSearchTeam struct {
	Uuid          string `json:"team_id,omitempty"`
	TeamName      string `json:"team_name,omitempty"`
	TeamCreatedAt int64  `json:"created_date,omitempty"`
	TeamUpdatedAt int64  `json:"updated_date,omitempty"`
	TeamDeletedAt *int64 `json:"deleted_date"`
}

type DocInfoAttachment struct {
	IndexName string `json:"_index,omitempty"`
	DocId     string `json:"_id,omitempty"`
}

type BulkActions struct {
	Create *DocInfoAttachment `json:"create,omitempty"`
	Index  *DocInfoAttachment `json:"index,omitempty"`
	Update *DocInfoAttachment `json:"update,omitempty"`
	Delete *DocInfoAttachment `json:"delete,omitempty"`
}

// BulkUpdate is the body of a single-document update, {"doc": …}. Whether a
// missing document is created from it is opensearchInit's to say:
// UpdateDocument never does (a partial document), UpsertDocument always does
// (the whole of it).
type BulkUpdate struct {
	Doc interface{} `json:"doc,omitempty"`
}

// OpenSearchTranscript is one line said in a call, its entry in global
// search (business/TranscriptSearch): one entry per line, so a snippet is
// only ever that line's own words. Its recording is the line's home (the
// recording's egress id, or the call session's key for a call nobody
// recorded); its conversation is the channel or chat the call was in. Who
// finds it is read from the graph when a search runs, never from here.
type OpenSearchTranscript struct {
	Uuid        string `json:"transcript_id,omitempty"`
	Text        string `json:"transcript_text,omitempty"`
	OffsetMs    int64  `json:"transcript_offset_ms"`
	RecordingID string `json:"transcript_recording_id,omitempty"`
	// HasMedia is false for a call nobody recorded: its transcript plays
	// without a video.
	HasMedia   bool   `json:"transcript_has_media"`
	SessionKey string `json:"transcript_session_key,omitempty"`
	Room       string `json:"transcript_room,omitempty"`
	// ConvID is the channel's uuid or the chat's grouping id; ConvKind is
	// channel, dm or group.
	ConvID         string `json:"transcript_conv_id,omitempty"`
	ConvKind       string `json:"transcript_conv_kind,omitempty"`
	ByUserUuid     string `json:"transcript_by_user_id,omitempty"`
	ByUserFullName string `json:"transcript_by_user_full_name,omitempty"`
	// CallStartedAt is when the call (its recording) started, and CreatedAt
	// when the line was said, both in seconds.
	CallStartedAt int64   `json:"transcript_call_started_at,omitempty"`
	CreatedAt     int64   `json:"created_date,omitempty"`
	DeletedAt     *int64  `json:"deleted_date"`
	DeletedBy     *string `json:"deleted_by,omitempty"`
}

// OpenSearchTable is a table's entry in global search, written whole from
// the tables' store (business/DataTable searchEntries.go), and marked
// deleted (by "table") while it is in the trash. Who finds it is its creator, an admin, and everyone while it
// is shown to the workspace (TablePublic), as the tables list shows them.
type OpenSearchTable struct {
	Uuid        string  `json:"table_uuid,omitempty"`
	Name        string  `json:"table_name,omitempty"`
	Description string  `json:"table_description,omitempty"`
	Icon        string  `json:"table_icon,omitempty"`
	TablePublic bool    `json:"table_public"`
	CreatedBy   string  `json:"table_created_by,omitempty"`
	CreatedAt   int64   `json:"created_date,omitempty"`
	UpdatedAt   int64   `json:"updated_date,omitempty"`
	DeletedAt   *int64  `json:"deleted_date,omitempty"`
	DeletedBy   *string `json:"deleted_by,omitempty"`
}

// OpenSearchTableRow is a table row's entry in global search, written whole
// from the tables' store on every change the row ledger hears; none for a row
// in the trash, and marked deleted (by "table") while its table is in the
// trash. Title is its naming field's text (the primary field), Text the rest
// of its own cells as text. Who finds it is its table's (TablePublic,
// TableCreatedBy), kept in step with the table by update-by-query.
// TableName is never stored: search names the table as it is now on each
// page it returns (business/GlobalSearch readableTables.go).
type OpenSearchTableRow struct {
	Uuid           string  `json:"row_uuid,omitempty"`
	TableUuid      string  `json:"row_table_id,omitempty"`
	Title          string  `json:"row_title,omitempty"`
	Text           string  `json:"row_text,omitempty"`
	TablePublic    bool    `json:"row_table_public"`
	TableCreatedBy string  `json:"row_table_created_by,omitempty"`
	CreatedBy      string  `json:"row_created_by_user_id,omitempty"`
	CreatedAt      int64   `json:"created_date,omitempty"`
	UpdatedAt      int64   `json:"updated_date,omitempty"`
	DeletedAt      *int64  `json:"deleted_date,omitempty"`
	DeletedBy      *string `json:"deleted_by,omitempty"`
	TableName      string  `json:"row_table_name,omitempty"`
}

type GlobalSearchOpenSearchResp struct {
	Type       string                `json:"type,omitempty"`
	Comment    *OpenSearchComment    `json:"comment,omitempty"`
	Chat       *OpenSearchChat       `json:"chat,omitempty"`
	Post       *OpenSearchPost       `json:"post,omitempty"`
	Attachment *OpenSearchAttachment `json:"attachment,omitempty"`
	Task       *OpenSearchTask       `json:"task,omitempty"`
	Doc        *OpenSearchDoc        `json:"doc,omitempty"`
	Board      *OpenSearchBoard      `json:"board,omitempty"`
	Event      *OpenSearchEvent      `json:"event,omitempty"`
	User       *OpenSearchUser       `json:"user,omitempty"`
	Project    *OpenSearchProject    `json:"project,omitempty"`
	Team       *OpenSearchTeam       `json:"team,omitempty"`
	Channel    *OpenSearchChannel    `json:"channel,omitempty"`
	Transcript *OpenSearchTranscript `json:"transcript,omitempty"`
	Table      *OpenSearchTable      `json:"table,omitempty"`
	Row        *OpenSearchTableRow   `json:"row,omitempty"`
	Highlight  map[string][]string   `json:"highlight,omitempty"`
	// Sort is where the hit sorts (its score, then its time), for the cursor
	// of the page after it. Kept here, never sent.
	Sort []any `json:"-"`
}

const (
	TASK_INDEX       = "tasks"
	TASK_TYPE        = "task"
	PROJECT_INDEX    = "projects"
	PROJECT_TYPE     = "project"
	TEAM_INDEX       = "teams"
	TEAM_TYPE        = "team"
	USER_INDEX       = "users"
	USER_TYPE        = "user"
	COMMENT_INDEX    = "comments"
	COMMENT_TYPE     = "comment"
	ATTACHMENT_INDEX = "attachments"
	ATTACHMENT_TYPE  = "attachment"
	DOC_INDEX        = "docs"
	DOC_TYPE         = "doc"
	BOARD_INDEX      = "boards"
	BOARD_TYPE       = "board"
	EVENT_INDEX      = "events"
	EVENT_TYPE       = "event"
	CHAT_INDEX       = "chats"
	CHAT_TYPE        = "chat"
	POST_INDEX       = "posts"
	POST_TYPE        = "post"
	CHANNEL_INDEX    = "channels"
	CHANNEL_TYPE     = "channel"
	TRANSCRIPT_INDEX = "transcripts"
	TRANSCRIPT_TYPE  = "transcript"
	TABLE_INDEX      = "tables"
	TABLE_TYPE       = "table"
	TABLE_ROW_INDEX  = "table_rows"
	TABLE_ROW_TYPE   = "row"
	// TABLE_ROW_TABLE_FIELD is the field a row's entry names its table by: the
	// table's trash, restore and purge reach its rows' entries through it.
	TABLE_ROW_TABLE_FIELD = "row_table_id"
	// TRANSCRIPT_RECORDING_FIELD is the field a transcript entry names its
	// home by (the recording's egress id or the call session's key): a
	// home's delete, restore and purge reach its entries through it.
	TRANSCRIPT_RECORDING_FIELD = "transcript_recording_id"
)
