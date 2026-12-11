package dgraphInit

import (
	"context"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/dgraph-io/dgo/v230"
	"github.com/dgraph-io/dgo/v230/protos/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/encoding/gzip"
)

type DgraphConfig struct {
	Endpoint string
	User     string
	Password string
}

var DgraphClient *dgo.Dgraph

func ConnectDgraph(ctx context.Context, dgraph *DgraphConfig) (err error, conn *grpc.ClientConn) {
	//ctx := context.Background()
	// Board canvas state (board_state) is a base64 Yjs blob that can exceed the
	// gRPC default 4 MB message limit on large boards, which would fail reads
	// with ResourceExhausted. Raise the max recv/send message size so large
	// boards (and any other big node) load reliably.
	const maxDgraphMsgBytes = 64 * 1024 * 1024 // 64 MB
	dialOpts := append([]grpc.DialOption{},
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.UseCompressor(gzip.Name),
			grpc.MaxCallRecvMsgSize(maxDgraphMsgBytes),
			grpc.MaxCallSendMsgSize(maxDgraphMsgBytes),
		))
	conn, err = grpc.Dial(dgraph.Endpoint, dialOpts...)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "dgraphInit/ConnectDgraph Failed to create dgraph client")
		return
	}

	DgraphClient = dgo.NewDgraphClient(api.NewDgraphClient(conn))

	//err = DgraphClient.Login(context.Background(), dgraph.User, dgraph.Password)
	//if err != nil {
	//	helpers.LogErrorWithContext(ctx,"dgraphInit/ConnectDgraph Failed to login to dgraph")
	//	return
	//}

	err = createSchema()
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"dgraphInit/ConnectDgraph failed to create dgraph schema err: %+v",
			err)
	}

	helpers.MessageLogs.InfoLog.Println("Successfully connected with Dgraph server !")

	return
}

func createSchema() (err error) {
	ctx := context.Background()
	op := &api.Operation{}
	op.Schema = `
		user_uuid: string @index(exact) @upsert .
		user_email_id: string @index(exact) @upsert .
		user_created_at: dateTime .
		user_updated_at: dateTime .
		user_deleted_at: dateTime .
		user_posts: [uid] .
		user_channels: [uid] @reverse .
		user_name: string @index(exact) @upsert .
		user_full_name: string @index(trigram) .
		# Where people searches start (domain/User SearchName): their name,
		# full name, job title and department in one value, without @upsert,
		# so its trigrams are never conflict keys and people joining at once
		# with like names don't abort each other (c925fc70).
		user_search_name: string @index(trigram) .
		user_job_title: string .
		user_department: string .
		user_app_lang: string .
		user_theme_color: string .
		user_theme_mode: string .
		user_docs: [uid] .
		user_hobbies: string .
		user_device_connected: int .
		user_emoji_statuses: [uid] .
		user_status: string .
		user_profile_object_key: string .
		user_dms: [uid] .
		user_teams: [uid] @reverse .
		user_projects: [uid] .
		# How many tasks a week the person takes on, as the workload view
		# measures them; unset, the default applies. business/Project/workload.go
		user_weekly_capacity: int .
		# How many hours a week they work, for the workload counted in hours;
		# unset, the default applies.
		user_weekly_hours: int .
		user_tasks: [uid] .
		user_events: [uid] .
		user_fav_channels: [uid] @reverse .
		# Bots (an agent's or the automation's) and external identities (imported
		# or synced people who never sign in). Written on every user node since
		# long ago and declared only now (F-24), so type User (and with it
		# expand(_all_) and a node's deletion) covers them and filters on them
		# use an index. Declaring them builds the index once, at the first start
		# after upgrading.
		is_bot: bool @index(bool) .
		is_external: bool @index(bool) .

		comment_uuid: string @index(exact) @upsert .
		comment_text: string .
		comment_by: uid .
		comment_attachments: [uid] .
		comment_reactions: [uid] @reverse .
		comment_mentions: [uid] .
		comment_post: uid .
		comment_on_content_added_by: uid @reverse .
		comment_chat_grouping_id: string .
		comment_chat: uid .
		comment_replies: [uid] .
		comment_created_at: dateTime @index(hour) .
		comment_updated_at: dateTime .
		comment_deleted_at: dateTime .
		comment_doc: uid .
		comment_board: uid @reverse .
		comment_task: uid .
		# The anchored thread a doc comment belongs to (business/Thread, A8).
		comment_thread_id: string @index(exact) .

		ch_moderators: [uid] .
		ch_members: [uid] @reverse .
		ch_name: string @index(trigram) .
		ch_about: string .
		ch_icon: string .
		ch_poster: string .
		ch_posts: [uid] .
		ch_created_at: dateTime .
		ch_updated_at: dateTime .
		ch_deleted_at: dateTime .
		ch_uuid: string @index(exact) @upsert .
		ch_created_by: uid .
		ch_private: bool .
		ch_post_policy: string .
		ch_recording: [uid] .
		# Kept out of the idle-channel archive whatever the workspace's rule
		# (business/Channel idleArchive.go); indexed for Admin's list of them.
		ch_idle_exempt: bool @index(bool) .
		# A channel's topic: one short line any member sets, shown in its header
		# (chat B2, D-S11). Its description stays ch_about.
		ch_topic: string .
		# A channel's tabs (chat B16): its ConversationTab nodes, in tab_rank order.
		ch_tabs: [uid] .

		status_user_emoji_id: string .
		status_user_emoji_desc: string .
		status_user_emoji_expiry_at: dateTime .
		status_user_emoji_expiry_in: string .
		status_user_emoji_set_at: dateTime .

		post_text: string .
		post_by: uid .
		# Indexed by the hour: every page of a channel sorts its posts by it
		# (F-4). The index is built once, at the first start after upgrading.
		post_created_at: dateTime @index(hour) .
		post_updated_at: dateTime .
		post_deleted_at: dateTime .
		post_comments: [uid] .
		post_attachments: [uid] .
		post_channel: uid .
		# Walked backwards by the work graph (DG5): the posts that shared a doc,
		# and through them the channels it was shared in. The reverse index is
		# built once, at the first start after upgrading.
		post_doc: uid @reverse .
		# The work graph's references (DG6): the docs, tasks and projects a
		# message, a direct message, a comment or a doc's body links to, kept
		# by business/Refs from the body as saved (and, for a doc, its to-dos'
		# tasks, doc_task_links). Walked both ways, so @reverse; no @upsert and
		# no token index (a list edge needs neither, and either would add
		# conflict keys to every save). The reverse index is built once, at the
		# first start after upgrading.
		refers_to: [uid] @reverse .
		post_mentions: [uid] .
		post_uuid: string @index(exact) @upsert .
		post_reactions: [uid] @reverse .
		post_fwd_msg_post: uid .
		post_fwd_msg_chat: uid .
		post_reply_to: uid .
		post_broadcast_of: uid @reverse .
		# A line the server writes about the conversation rather than a person's
		# message: kind "system", and system its facts as JSON (who did what to
		# whom). Never notified or counted unread. business/Conversation writes
		# its group lines with them; chat B28 adds joins, leaves and renames.
		post_kind: string @index(exact) .
		post_system: string .
		# Who removed someone else's post: a channel manager or an admin (B24).
		post_deleted_by: uid .
		# The huddle a post records (B7).
		post_call_session: string @index(exact) .
		# The message a shared history copied this one from (business/Conversation).
		post_copy_of: string @index(exact) .

		# A DM's id is its two people's ids with a space between, looked up whole
		# (exact) and by one person's id (term) (F-25).
		dm_grouping_id: string @index(exact, term) .
		# A group's name, which any of its people may set (business/Conversation).
		dm_name: string .
		dm_participants: [uid] @reverse .
		dm_chats: [uid] .
		# When a DM's newest message was written: the DM list reads newest first,
		# a page at a time, by it (DG4; models/dgraph dmLastChat.go).
		dm_last_chat_at: dateTime @index(hour) .
		dm_recording: [uid] .
		# A group's tabs (chat B16), as ch_tabs is a channel's.
		dm_tabs: [uid] .

		# A conversation's tab (chat B16, business/ConversationTab): an item
		# pinned beside its messages and shown live. tab_node is the edge to the
		# item's own node (a Doc, Board or Project); a table is Postgres-owned,
		# so its tab names it by tab_target (its uuid); a link has only tab_url.
		# tab_label is the tab's own name (a rename, or a link's name). Removing
		# stamps tab_removed_at and _by and keeps the node (every delete is soft).
		tab_uuid: string @index(exact) @upsert .
		tab_kind: string .
		tab_node: uid .
		tab_target: string .
		tab_url: string .
		tab_label: string .
		tab_rank: int .
		tab_added_by: uid .
		tab_added_at: dateTime .
		tab_removed_at: dateTime .
		tab_removed_by: uid .

		chat_from: uid .
		chat_to: uid .
		# Indexed by the hour, as post_created_at is: every page of a DM or group
		# sorts by it (F-4).
		chat_created_at: dateTime @index(hour) .
		chat_updated_at: dateTime .
		chat_deleted_at: dateTime .
		chat_body_text: string .
		chat_attachments: [uid] .
		chat_reactions: [uid] @reverse .
		chat_comments: [uid] .
		chat_mentions: [uid] .
		chat_uuid: string @index(exact) @upsert .
		chat_fwd_msg_post: uid .
		chat_fwd_msg_chat: uid .
		chat_reply_to: uid .
		chat_dm: uid .
		# A line about the conversation, as post_kind and post_system are.
		chat_kind: string @index(exact) .
		chat_system: string .
		# Who removed someone else's message (B24).
		chat_deleted_by: uid .
		# The message a shared history copied this one from (business/Conversation).
		chat_copy_of: string @index(exact) .

		attachment_uuid: string @index(exact) .
		attachment_file_name: string .
		attachment_obj_key: string .
		attachment_created_at: dateTime .
		attachment_deleted_at: dateTime .
		attachment_raw_type: string .
		attachment_type: string .
		attachment_width: int .
		attachment_height: int .
		attachment_duration: float .
		attachment_size: int .

		transcript_from: uid .
		transcript_text: string .
		transcript_timestamp: int .
		transcript_offset_ms: int .
		transcript_original_text: string .
		transcript_corrected_at: dateTime .
		transcript_corrected_by: uid .
		transcript_translations: string .

		recording_egress_id: string @index(exact) .
		recording_stared_at: dateTime .
		recording_ended_at: dateTime .
		recording_duration: float .
		recording_obj_key: string .
		recording_transcript: [uid] .
		recording_started_by: uid .
		recording_channel: uid .
		recording_dm: uid .
		recording_size: int .
		recording_deleted_at: dateTime .
		recording_transcript_only: bool .
		recording_status: string .
		recording_event: string @index(exact) .
		recording_notes_doc: string @index(exact) .
		recording_recap_chat: string .
		recording_recap: string .
		recording_action_items: string .
		recording_action_tasks: [string] .

		reaction_added_at: dateTime .
		reaction_emoji_id: string .
		reaction_added_by: uid .
		reaction_on_content_added_by: uid @reverse .
		# One person's one emoji on one message or comment (domain/Reaction Key):
		# @upsert, so two adds of the same reaction at once can't both land.
		reaction_key: string @index(exact) @upsert .

		mention_users: [uid] @reverse .
		mention_chat_uuid: string @index(exact) . 
		mention_post_uuid: string @index(exact) . 
		mention_task_uuid: string @index(exact) . 
		mention_comment_uuid: string @index(exact) . 
		mention_doc_uuid: string @index(exact) @upsert .
		mention_post: uid .
		mention_chat: uid .
		mention_comment: uid .
		mention_doc: uid .
		mention_created_at:  dateTime .
		mention_updated_at:  dateTime .

		doc_uuid: string @index(exact) @upsert .
		doc_title: string @index(trigram) .
		doc_body: string .
		# The first 1,000 characters as plain text, which lists and search show.
		# Written since long ago but declared only now, so type Doc (and with it
		# expand(_all_) and a node's deletion) covers it.
		doc_snippet: string .
		doc_yjs_state: string .
		doc_yjs_body_hash: string .
		# The Yjs history the stored state belongs to (the Live Doc Writer, A4).
		doc_yjs_lineage: string .
		# Sharing. @reverse reads what is shared with someone: Shared with me,
		# the trash, the sidebar's sections. Adding it to the three older lists
		# rebuilds their reverse index once, at the first start after upgrading.
		doc_editing_users: [uid] @reverse .
		doc_reading_users: [uid] @reverse .
		doc_commenting_users: [uid] @reverse .
		doc_full_access_users: [uid] @reverse .
		doc_team_editors: [uid] @reverse .
		doc_team_commenters: [uid] @reverse .
		doc_team_viewers: [uid] @reverse .
		doc_public_comment: bool .
		doc_public_edit: bool .
		doc_private: bool @index(bool) .
		doc_created_by: uid @reverse .
		# Who owns the doc now: its maker, until it is handed on. Unset on docs
		# made before it existed, whose maker is their owner.
		doc_owner: uid @reverse .
		doc_comments: [uid] .
		doc_created_at: dateTime @index(hour) .
		doc_updated_at: dateTime @index(hour) .
		doc_updated_by: uid .
		doc_deleted_at: dateTime .
		# What went to the trash together, and comes back together; and who put
		# it there (business/Doc docTrash.go).
		doc_deleted_batch: string @index(exact) .
		doc_deleted_by: uid .
		doc_archived_at: dateTime @index(hour) .
		# The page tree: a doc's parent, and its place among its siblings, a
		# fractional key (business/Tree/position). @reverse is a page's level.
		doc_parent: uid @reverse .
		doc_position: string @index(exact) .
		# The project's or team's space a doc is in. None: its owner's own or
		# the workspace's, by its privacy.
		doc_space_kind: string @index(exact) .
		doc_space_uuid: string @index(exact) .
		# What a hosted doc belongs to (docs D-18): a table row's page is
		# hosted by the row, set once when it is made. Its level is its
		# host's; it is in no docs list. @upsert on the host's id, so two
		# makes of one host's doc at once conflict and one doc is made.
		doc_host_kind: string @index(exact) .
		doc_host_uuid: string @index(exact) @upsert .
		# What a node of the tree is when it isn't a page (docs F1, Docs &
		# Files): "folder", "file" or "link", one set in domain/Doc. A
		# page has none, so nothing writes "" or "page"; the exact index is
		# what a page-only read and a folder's count filter on. A node's
		# colour, a camp hue's name (helpers.CampHues); a link's address,
		# https only. A file's name, size and versions are in Postgres
		# (doc_file_versions).
		doc_node_kind: string @index(exact) .
		doc_color: string .
		doc_link_url: string .
		# How it looks.
		doc_icon: string .
		doc_cover_key: string .
		doc_cover_offset: int .
		doc_full_width: bool .
		doc_font: string .
		doc_small_text: bool .
		# The docs it links to; @reverse is its backlinks.
		doc_mentions: [uid] @reverse .
		# A lock (soft or hard), and who verified it until when.
		doc_lock_level: string .
		doc_locked_by: uid .
		doc_locked_at: dateTime .
		doc_verified_by: uid .
		doc_verified_until: dateTime @index(hour) .
		doc_is_wiki: bool .

		# A tree's stamp (business/Tree/graph): every change to a tree's shape
		# writes it, so two changes that would collide (a move each way between
		# two pages) are run one after the other.
		tree_stamp_kind: string @index(exact) @upsert .
		tree_stamp_at: dateTime .
		doc_restored_at: dateTime .

		board_uuid: string @index(exact) @upsert .
		board_title: string @index(trigram) .
		board_snippet: string .
		board_thumbnail_key: string .
		board_state: string .
		board_state_key: string .
		board_private: bool @index(bool) .
		board_editing_users: [uid] @reverse .
		board_reading_users: [uid] @reverse .
		board_commenting_users: [uid] @reverse .
		board_owning_users: [uid] @reverse .
		board_editors_share: bool .
		board_created_by: uid @reverse .
		board_created_at: dateTime .
		board_updated_at: dateTime .
		board_deleted_at: dateTime .
		board_scratch: bool @index(bool) .

		activity_uuid: string @index(exact) @upsert .
		activity_by: uid .
		activity_type: string .
		activity_time: dateTime .
		activity_prev_state: string .
		activity_next_state: string .

		task_uuid: string @index(exact) @upsert .
		task_name: string @index(trigram) .
		task_status: string @index(term) .
		task_custom_status: string @index(exact) .
		task_custom_status_name: string .
		task_label: string .
		task_priority: string @index(term) .
		task_type: string .
		task_sub_tasks: [uid] .
		task_parent_task: uid .
		task_description: string .
		task_assignee: uid @reverse .
		task_google_calendar_id: string .
		task_github_issue_number: int .
		task_github_issue_url: string .
		task_github_pr_number: int .
		task_github_pr_url: string .
		task_github_branch: string .
		task_due_date: dateTime .
		task_start_date: dateTime .
		task_project: uid .
		task_comments: [uid] .
		task_attachments: [uid] .
		task_activities: [uid] .
		task_mentions: [uid] .
		task_created_by: uid @reverse .
		task_created_at: dateTime .
		task_updated_at: dateTime .
		task_status_since: dateTime .
		task_deleted_at: dateTime .
		task_rank: float .
		# A task waits on these (finish-to-start): it can start once they are
		# done. @reverse reads the tasks waiting on it. business/Task/taskDependency.go
		task_blocked_by: [uid] @reverse .
		# Typed links between tasks (jira-01 J-H): relates, duplicates, clones.
		# Blocking is never a link: it is task_blocked_by, the date dependency.
		# One node per pair and kind, named by tasklink_key ("relates:<lower
		# uuid>:<higher>", "duplicates:<from>:<to>"); removing a link stamps
		# tasklink_deleted_at and _by, and adding it again revives the node.
		# A live link's tasklink_deleted_at is the zero time.
		# business/Task/taskLink.go, domain/Task/taskLinkDomain.go
		tasklink_key: string @index(exact) @upsert .
		tasklink_kind: string .
		tasklink_from: uid @reverse .
		tasklink_to: uid @reverse .
		tasklink_created_by: uid .
		tasklink_created_at: dateTime .
		tasklink_deleted_at: dateTime .
		tasklink_deleted_by: uid .
		# Customer requests (linear-25): a customer asked for a task, in their own
		# words. One node per customer, task and source, named by custreq_key
		# ("<customer row>:<task>:<source kind>:<source id>"), so adding the same
		# quote again changes nothing; the customer is a row of the workspace's
		# Customers table (Postgres, business/DataTable), named by its uuid. The
		# task's ~custreq_task reads its requests. Removing one stamps
		# custreq_deleted_at and _by; adding it again revives the node. A live
		# request's custreq_deleted_at is the zero time.
		# business/Customer, domain/Customer/requestDomain.go
		custreq_uuid: string @index(exact) .
		custreq_key: string @index(exact) @upsert .
		custreq_customer: string @index(exact) .
		custreq_quote: string .
		custreq_source_kind: string .
		custreq_source_id: string .
		custreq_source_link: string .
		custreq_task: uid @reverse .
		custreq_created_by: uid .
		custreq_created_at: dateTime .
		custreq_deleted_at: dateTime .
		custreq_deleted_by: uid .
		# A person's own sidebar sections (slack-02 B1): custom ones they name,
		# rule ones (chat_section_rule unread, external, agents) they turn on,
		# and Starred's place among them (rule starred; its rows stay the
		# stars). Only the owner reads or changes one. A conversation is in at
		# most one of the owner's sections (chat_section_channels, _dms);
		# deleting a section stamps chat_section_deleted_at and its
		# conversations fall back to Channels and Direct messages. Positions
		# are business/Tree/position keys. business/ChatSection,
		# domain/ChatSection.
		chat_section_uuid: string @index(exact) @upsert .
		chat_section_name: string .
		chat_section_owner: uid @reverse .
		chat_section_position: string .
		chat_section_rule: string .
		chat_section_only_here: bool .
		chat_section_collapsed: bool .
		chat_section_channels: [uid] .
		chat_section_dms: [uid] .
		chat_section_created_at: dateTime .
		chat_section_updated_at: dateTime .
		chat_section_deleted_at: dateTime .
		# How long the task should take, in minutes; unset or 0, no estimate.
		# The workload counts it in hours. business/Task/taskEstimate.go
		task_estimate_minutes: int .
		# How big the task is on its project's estimate scale; unset is none, as
		# zero can be a size. business/EstimateScale
		task_estimate_points: float .

		event_uuid: string @index(exact) @upsert .
		event_title: string @index(trigram) .
		event_description: string .
		event_start_time: dateTime .
		event_end_time: dateTime .
		event_created_by: uid @reverse .
		event_google_calendar_id: string @index(exact) .
		event_created_at: dateTime .
		event_updated_at: dateTime .
		event_participants: [uid] @reverse .
		event_deleted_at: dateTime .
		event_is_focus: bool .
		# Time off: the creator is away while it runs, and the workload takes
		# those days off their capacity. Indexed to find the away events of a
		# window without walking every user. business/Project/workload.go
		event_is_away: bool @index(bool) .

		# A meeting in the work graph (DG13): a thin node business/Refs keeps
		# from the calendar's events in Postgres, which it never reads back from
		# here (the legacy event_* above are the old graph store's). Its uuid
		# takes exact alone, as an @upsert predicate must; each edge is @reverse
		# because the allow-list walks it back (a person's meetings, a project's).
		cal_event_uuid: string @index(exact) @upsert .
		cal_event_deleted_at: dateTime .
		cal_event_updated_at: dateTime .
		cal_event_organiser: [uid] @reverse .
		cal_event_with: [uid] @reverse .
		cal_event_on: [uid] @reverse .

		team_uuid: string @index(exact) @upsert .
		team_name: string .
		team_members: [uid] @reverse .
		team_admins: [uid] @reverse .
		team_projects: [uid] @reverse .
		team_created_by: uid .
		team_created_at: dateTime .
		team_updated_at: dateTime .
		team_deleted_at: dateTime .
	

		project_uuid: string @index(exact) @upsert .
		project_name: string .
		project_status: string .
		project_tasks: [uid] .
		project_attachments: [uid] .
		project_team: uid .
		project_members: [uid] @reverse .
		project_admins: [uid] @reverse .
		project_created_by: uid .
		project_created_at: dateTime .
		project_updated_at: dateTime .
		project_deleted_at: dateTime .
		# When a dependency between the project's tasks last changed. Every change
		# writes it, so two at once conflict and one is run again, seeing the
		# other: two links made at the same moment can't close a loop together.
		project_dependencies_at: dateTime .

		# Generic entity links: a task or project can link docs and boards, and
		# an event (its CalEvent node) docs, boards and tasks (store audit D3).
		# @reverse lets a doc/board/task surface what links it.
		linked_docs: [uid] @reverse .
		linked_boards: [uid] @reverse .
		linked_tasks: [uid] @reverse .

		type Transcript {
			transcript_from: User
			transcript_text
			transcript_timestamp
			transcript_offset_ms
			transcript_original_text
			transcript_corrected_at
			transcript_corrected_by: User
			transcript_translations
		}

		type Recording {
			recording_egress_id
			recording_stared_at
			recording_ended_at
			recording_duration
			recording_obj_key
			recording_transcript: [Transcript]
			recording_channel: Channel
			recording_dm: Dm
			recording_size
			recording_deleted_at
			recording_transcript_only
			recording_status
			recording_event
			recording_notes_doc
			recording_recap_chat
			recording_recap
			recording_action_items
			recording_action_tasks
		}

		type Doc {
			doc_uuid
			doc_title
			doc_body
			doc_snippet
			doc_yjs_state
			doc_yjs_body_hash
			doc_yjs_lineage
			doc_created_by: User
			doc_owner: User
			doc_comments: [Comment]
			doc_private
			doc_public_comment
			doc_public_edit
			doc_editing_users: [User]
			doc_reading_users: [User]
			doc_commenting_users: [User]
			doc_full_access_users: [User]
			doc_team_editors: [Team]
			doc_team_commenters: [Team]
			doc_team_viewers: [Team]
			doc_created_at
			doc_updated_at
			doc_updated_by: User
			doc_deleted_at
			doc_deleted_batch
			doc_deleted_by: User
			doc_archived_at
			doc_parent: Doc
			doc_position
			doc_space_kind
			doc_space_uuid
			doc_host_kind
			doc_host_uuid
			doc_node_kind
			doc_color
			doc_link_url
			doc_icon
			doc_cover_key
			doc_cover_offset
			doc_full_width
			doc_font
			doc_small_text
			doc_mentions: [Doc]
			doc_lock_level
			doc_locked_by: User
			doc_locked_at
			doc_verified_by: User
			doc_verified_until
			doc_is_wiki
			doc_restored_at
			refers_to
		}

		type TreeStamp {
			tree_stamp_kind
			tree_stamp_at
		}

		type Board {
			board_uuid
			board_title
			board_snippet
			board_thumbnail_key
			board_state_key
			board_state
			board_created_by: User
			board_private
			board_editing_users: [User]
			board_reading_users: [User]
			board_commenting_users: [User]
			board_owning_users: [User]
			board_editors_share
			board_created_at
			board_updated_at
			board_deleted_at
			board_scratch
		}

		type Status {
			status_user_emoji_id
			status_user_emoji_desc
			status_user_emoji_expiry_at
			status_user_emoji_expiry_in
			status_user_emoji_set_at
		}

		type Comment {
			comment_uuid
			comment_text
			comment_attachments: [Attachment]
			comment_reactions: [Reaction]
			comment_mentions: [User]
			comment_post: Post
			comment_doc: Doc
			comment_board: Board
			comment_chat_grouping_id
			comment_chat: Chat
			comment_by : User
			comment_task: Task
			comment_on_content_added_by: User 
			comment_replies: [Comment]
			comment_thread_id
			comment_created_at
			comment_updated_at
			comment_deleted_at
			refers_to
		}

		type Channel {
			ch_uuid
			ch_name
			ch_about
			ch_moderators: [User]
			ch_members: [User]
			ch_posts: [Post]
			ch_icon
			ch_poster
			ch_created_at
			ch_updated_at
			ch_deleted_at
			ch_created_by: User
			ch_private
			ch_post_policy
			ch_idle_exempt
			ch_recording: [Recording]
			ch_topic
			ch_tabs: [ConversationTab]
		}

		type ConversationTab {
			tab_uuid
			tab_kind
			tab_node
			tab_target
			tab_url
			tab_label
			tab_rank
			tab_added_by: User
			tab_added_at
			tab_removed_at
			tab_removed_by: User
		}
		
		type Post {
			post_uuid
			post_text
			post_attachments: [Attachment]
			post_created_at
			post_updated_at
			post_deleted_at
			post_channel: Channel
			post_doc: Doc
			post_comments: [Comment]
			post_mentions: [User]
			post_reactions: [Reaction]
			post_by: User
			post_fwd_msg_post: Post
			post_fwd_msg_chat: Chat
			post_reply_to: Post
			post_broadcast_of: Comment
			post_kind
			post_system
			post_deleted_by: User
			post_call_session
			post_copy_of
			refers_to
		}

		type User {
			user_uuid
			user_name
			user_email_id
			user_app_lang
			user_created_at
			user_updated_at
			user_teams: [Team]
			user_projects: [Project]
			user_tasks: [Task]
			user_events: [Event]
			user_deleted_at
			user_posts: [Post]
			user_channels: [Channel]
			user_docs: [Doc]
			user_full_name
			user_search_name
			user_job_title
			user_department
			user_hobbies
			user_weekly_capacity
			user_weekly_hours
			user_profile_object_key
			user_dms: [Dm]
			user_device_connected
			user_emoji_statuses: [Status]
			user_status
			is_bot
			is_external
		}

		type Attachment {
			attachment_uuid
			attachment_file_name
			attachment_obj_key
			attachment_width
			attachment_height
			attachment_raw_type
			attachment_type
			attachment_duration
			attachment_size
			attachment_created_at
			attachment_deleted_at
		}

		type Chat {
			chat_from: User
			chat_to: User
			chat_created_at
			chat_comments: [Comment]
			chat_updated_at
			chat_deleted_at
			chat_body_text
			chat_reactions: [Reaction]
			chat_attachments: [Attachment]
			chat_uuid
			chat_mentions: [User]
			chat_fwd_msg_post: Post
			chat_fwd_msg_chat: Chat
			chat_reply_to: Chat
			chat_dm: Dm
			chat_kind
			chat_system
			chat_deleted_by: User
			chat_copy_of
			refers_to
		}

		type Dm {
			dm_grouping_id
			dm_name
			dm_chats: [Chat]
			dm_last_chat_at
			dm_participants: [User]
			dm_recording: [Recording]
			dm_tabs: [ConversationTab]
		}

		type Reaction {
			reaction_added_at
			reaction_emoji_id
			reaction_added_by: User
			reaction_on_content_added_by: User
			reaction_key
		}

		type Mention {
			mention_users: [User]
			mention_chat_uuid
			mention_post_uuid
			mention_task_uuid
			mention_comment_uuid
			mention_doc_uuid
			mention_post: Post
			mention_chat: Chat
			mention_comment: Comment
			mention_doc: Doc
			mention_created_at
			mention_updated_at
		}

		type Activity {
			activity_uuid
			activity_by: [User]
			activity_type
			activity_time
			activity_prev_state
			activity_next_state
		}

		type Team {
			team_uuid
			team_name
			team_members: [User]
			team_projects: [Project]
			team_admins: [User]
			team_created_by: User
			team_created_at
			team_updated_at
			team_deleted_at
		}

		type Task {
			task_uuid
			task_name
			task_status
			task_custom_status
			task_custom_status_name
			task_description
			task_assignee: User
			task_google_calendar_id: string
			task_github_issue_number
			task_github_issue_url
			task_github_pr_number
			task_github_pr_url
			task_github_branch
			task_due_date
			task_mentions: [User]
			task_start_date
			task_activities: [Activity]
			task_sub_tasks: Task
			task_parent_task: Task
			task_type
			task_project: Project
			task_comments: [Comment]
			task_attachments: [Attachment]
			task_created_by: User
			task_label
			task_priority
			task_created_at
			task_updated_at
			task_status_since
			task_deleted_at
			task_rank
			task_blocked_by: [Task]
			task_estimate_minutes
			task_estimate_points
			linked_docs: [Doc]
			linked_boards: [Board]
			refers_to
		}

		type TaskLink {
			tasklink_key
			tasklink_kind
			tasklink_from: Task
			tasklink_to: Task
			tasklink_created_by: User
			tasklink_created_at
			tasklink_deleted_at
			tasklink_deleted_by: User
		}

		type CustomerRequest {
			custreq_uuid
			custreq_key
			custreq_customer
			custreq_quote
			custreq_source_kind
			custreq_source_id
			custreq_source_link
			custreq_task: Task
			custreq_created_by: User
			custreq_created_at
			custreq_deleted_at
			custreq_deleted_by: User
		}

		type ChatSection {
			chat_section_uuid
			chat_section_name
			chat_section_owner: User
			chat_section_position
			chat_section_rule
			chat_section_only_here
			chat_section_collapsed
			chat_section_channels: [Channel]
			chat_section_dms: [Dm]
			chat_section_created_at
			chat_section_updated_at
			chat_section_deleted_at
		}

		type Event {
			event_uuid
			event_title
			event_description
			event_start_time
			event_end_time
			event_created_by: User
			event_google_calendar_id
			event_is_focus
			event_is_away
			event_participants: [User]
			event_created_at
			event_updated_at
			event_deleted_at
		}

		type CalEvent {
			cal_event_uuid
			cal_event_deleted_at
			cal_event_updated_at
			cal_event_organiser
			cal_event_with
			cal_event_on
			refers_to
			linked_docs
			linked_boards
			linked_tasks
		}

		type Project {
			project_uuid
			project_name
			project_status
			project_tasks: [Task]
			project_attachments: [Attachment]
			project_team: Team
			project_members: [User]
			project_admins: [User]
			project_created_by: User
			project_created_at
			project_updated_at
			project_deleted_at
			project_dependencies_at
			linked_docs: [Doc]
			linked_boards: [Board]
		}

		mem_uuid: string @index(exact) @upsert .
		mem_kind: string @index(exact) .
		mem_content: string .
		mem_status: string @index(exact) .
		mem_confidence: int .
		mem_due_at: dateTime @index(hour) .
		mem_grp_id: string @index(exact) .
		mem_created_at: dateTime .
		mem_updated_at: dateTime .
		mem_owner: uid @reverse .
		mem_channel: uid @reverse .
		mem_project: uid @reverse .

		type MemoryItem {
			mem_uuid
			mem_kind
			mem_content
			mem_status
			mem_confidence
			mem_due_at
			mem_grp_id
			mem_created_at
			mem_updated_at
			mem_owner: User
			mem_channel: Channel
			mem_project: Project
		}

	`
	err = DgraphClient.Alter(ctx, op)
	if err != nil {
		helpers.LogErrorWithContext(ctx,
			"dgraphInit/createSchema failed to create dgraph schema err: %+v",
			err)
	}

	return
}
