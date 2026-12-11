# Store ownership: every Postgres table, and why it is not in Dgraph

Dgraph (initializers/dgraphInit/connectDgraphDB.go) holds the graph: people,
channels, posts, chats, comments, reactions, mentions, docs, boards, tasks,
projects, recordings, events and their edges, grants included. Postgres holds
the rest. This file lists every live Postgres table with the feature that owns
it, its class and the reason it lives in Postgres. helpers/storeChoiceGuard_test.go
checks it against the migrations (sqlx reads only `<version>_<name>.sql` here,
so this file is never run).

Before a migration: grep connectDgraphDB.go, models/dgraph and domain for the
entity and its relations, and reuse the feature that already holds it (follows,
mentions, comments, links, grants, versions, feeds, approvals, status updates).
Every migration from 632 on starts with
`-- store-choice: <why Postgres> | dgraph-checked: <types/predicates searched>`.

Classes:
- J: justified. Postgres is the one store for these rows, or the rows sit beside
  the graph under a declared rule; the reason says which.
- DEBT-D: a feature Dgraph already implements, built again in Postgres.
- DEBT-P: a Postgres copy of graph data with no sync rule.
- DEBT-F: one feature built twice.

DEBT entries come from the store audit of 2 Dec 2026 (release-1011/logs/store-audit/AUDIT.md,
items D1-D4, P1-P3, F1-F9) and only go down: a head that retires one removes its
row and lowers storeDebtBaseline. A "table.column" row is a DEBT on one column of
a table listed as J.

| table | owner feature | class | reason | item |
|---|---|---|---|---|
| access_grant_expiry | Access requests and expiry | J | Declared companion of the graph grant (header: the grant stays in the graph): expires_at plus the level, both written by the one resolver call that writes the grant (resolver.go:416-424); the ... | |
| access_recoveries | Access requests and expiry | J | Append-only record of admin takeovers, shown to the owner (also in admin_audit_log by design) | |
| access_requests | Access requests and expiry | J | Request access workflow rows; one open request per person and resource (partial unique index) | |
| admin_audit_log | Admin audit log | J | an append-only log of admin actions, read by time | |
| admin_users | Admin users | J | which people are instance admins, by email | |
| agent_notes | Agent notes | J | the daily note from OneCamp AI per person (last day sent, opt-out) | |
| agent_routines | Agent routines | J | an agent's scheduled routines (prompt, recurrence, channel) | |
| ai_agent_action_log | Agent action log | J | an append-only log of what each AI agent did | |
| ai_agent_eval_results | Agent eval | J | scores of agent evaluation runs | |
| ai_agent_eval_scenarios | Agent eval | J | an agent's evaluation scenarios (prompt, expectations) | |
| ai_agent_runs | AI agents | J | each run of an AI agent (trigger, steps, tokens, result), a log | |
| ai_agent_skill_revisions | Agent skill revisions | J | versions of an agent's skills | |
| ai_agent_skills | Agent skills | J | the skills an agent has, with their text | |
| ai_agent_state | AI agent state | J | an agent's working state between runs | |
| ai_agent_tasks | AI agent tasks | J | work items an AI agent was handed, a queue with status | |
| ai_agents | AI agents | J | AI agent definitions (name, model, instructions, owner); an agent's bot user is in the graph | |
| ai_authorized_models | AI authorized models | J | which AI models an admin allows | |
| ai_chat_messages | AI chat sessions | J | the messages of a private AI chat session, read in order | |
| ai_chat_sessions | AI chat sessions | J | a person's private AI chat sessions | |
| ai_mcp_servers | AI MCP servers | J | connected MCP servers with encrypted auth (secrets) | |
| ai_memory_exclusions | AI memory exclusions | J | what an admin keeps out of AI memory | |
| ai_pending_actions | AI pending actions | J | AI actions waiting for a person's approval, with idempotency keys | |
| ai_providers | AI model config | J | custom AI providers with encrypted API keys (secrets) | |
| ai_settings | AI model config | J | workspace AI settings | |
| api_tokens | API tokens | J | API tokens (hashes) that act as members | |
| approval_decisions | Status rules approvals | J | Each approver's verdict (approve, changes, reject) with comment; append-style decisions keyed per approver | |
| approvals | Status rules approvals | J | A request to move a task (later any item) awaiting approvers; state machine with one pending per item (unique partial index) | |
| apps | Slash commands | J | installed apps with signing secrets and config | |
| archive_job_items | Archive job items | J | the items of an archive job, a work queue | |
| archive_jobs | Archive jobs | J | archive runs and their progress | |
| archive_policies | Archive policies | J | retention and archive rules per workspace | |
| attachments | Attachments | J | core rows beside the graph (dual store since migration 1; Dgraph Attachment) | |
| away_replies | Away replies | J | Once-per-DM-per-span claim (INSERT ON CONFLICT) for the away auto-line; transactional claim | |
| bases | Bases (airtable-17) | J | The container of Postgres-owned data tables (data_tables J): name, owner and audience, gating its tables in the same SQL read as their own visibility and grants; base snapshots reuse data_table_versions (snapshot_id), no values copied | |
| board_frame_notes | Board frame notes | J | Presenter notes per frame, kept apart from the board document so share-link guests and exports never get them; optimistic version check | |
| board_snapshots | Board snapshots | J | saved snapshots of a board's document for history | |
| booking_page_hosts | Booking questions | J | Hosts of a team booking page with accept/leave and round-robin last_booked_at; config + scheduling state | |
| booking_pages | Booking pages | J | Public scheduling page settings (unique slug, hours, buffer, notice) | |
| bookings | Booking pages | J | Guest booking: name, email, cancel token, held slot (taken before the event exists) | |
| calendar_event_files | Calendar event files | J | retired (D3): an event's docs, boards and tasks are EntityLink edges on its CalEvent node in the graph (linked_docs, linked_boards, linked_tasks); nothing writes the table; read only by the Once move calendar_event_files_moved_v1 into the graph (business/Calendar eventFilesMove.go) through its page reader (models/postgres/CalendarV2 fileModel.go LiveFilesAfter), until a later migration drops the table | D3 |
| calendar_events | Calendar (legacy store) | DEBT-F | the legacy calendar store (with is_focus) behind CALENDAR_STORE=graph, beside events | F1 |
| calendar_feeds | Calendar feeds | J | Secret ICS feed link per person and calendar: SHA-256 of the token, scope busy/full, revoked_at | |
| calendar_room_bookings | Calendar rooms | J | Room holds per event span; booking rows tied to Postgres events (claims) | |
| calendar_rooms | Calendar rooms | J | Meeting-room directory (name, building, capacity); config rows, live-unique name | |
| calendar_shares | Calendar containers | J | Per-person share of a calendar at a level (details, edit, manage) | |
| calendar_sync_calendars | Calendar sync | J | Each remote calendar of a link, the OneCamp calendar it lands in, and the provider cursor | |
| calendar_sync_conflicts | Calendar sync conflicts | J | Losing version of an event edited on both sides (Google/Outlook sync); append-only conflict records, one open per event | |
| calendar_sync_links | Calendar sync | J | A person's link to a provider (google, microsoft, caldav, ics), move progress, error, last sync | |
| calendar_sync_refs | Calendar sync | J | the provider id and etag of each pushed event for two-way sync (B6); the legacy copy on events is the F2 debt | |
| calendar_sync_refusals | Calendar sync refusals | J | A change the provider refused or could not take: tries, retry_at, why | |
| calendars | Calendar store | J | Calendars (personal/team/project/channel/external) with a cross-row unique personal calendar per owner | |
| call_admissions | Call admissions | J | Members let into a call through a link (guest grant), as long as the grant and call live | |
| call_attendance | Call sessions | J | The record of each call (one open session per room: cross-row unique) and who was in it, with seconds | |
| call_breakout_assignments | Call breakouts | J | Named breakout rooms of a call and who is assigned where (call identity) | |
| call_breakouts | Call breakouts | J | Named breakout rooms of a call and who is assigned where (call identity) | |
| call_declines | Call declines | J | Who declined a ringing call; append-only call facts on Postgres-only call sessions | |
| call_knocks | Call lobby | J | A guest knocking at a call and the decision (admitted, denied, gone) | |
| call_meetings | Call lobby | J | A meeting with its own link (instant, personal room, event call) and its lobby setting | |
| call_quality_daily | Call quality | J | Daily rollup of call quality percentiles | |
| call_quality_samples | Call quality | J | Per-participant network/CPU samples during a call (rtt, jitter, loss, fps) | |
| call_question_votes | Call activities | J | One upvote per question and keyed voter (unrecoverable key) | |
| call_questions | Call activities | J | a call's questions (body, state, pinned), call history in rows; the copied asker_name is the P3 debt | |
| call_questions.asker_name | Call Q&A | DEBT-P | the asker's name copied at ask time, with no sync rule | P3 |
| call_recordings | Call recordings | DEBT-P | copies Recording egress/start/end/status from Dgraph with no declared source | P1 |
| call_session_boards | Call board | J | Every board a call showed, for the call's post afterwards | |
| call_sessions | Call sessions | J | The record of each call (one open session per room: cross-row unique) and who was in it, with seconds | |
| capability_policies | Capability policies | J | which capabilities a role or agent may use | |
| channel_ai_settings | Channel AI settings | J | a channel's AI switches (team report) | |
| channels | Channels | J | core rows beside the graph (dual store since migration 1; Dgraph Channel) | |
| chats | Chats | J | core rows beside the graph (dual store since migration 1; Dgraph Chat) | |
| checkins | Checkins | J | Recurring question a channel asks (days bitmask, time, zone); next_run_at claimed in one UPDATE so one worker asks | |
| client_reviews | Client reviews | J | retired (F3): a client's verdict through their link is a decision in approval_decisions, on the request that names the link or one it opens settled; read only by the move into it (domain/Approvals clientVerdictQueries.go MoveClientReviewsSQL, run by models/postgres/Approvals clientVerdicts.go MoveClientReviews, started at boot by business/Approvals clientReviewMove.go StartClientReviewMove from cmd/server/main.go), and written or counted only by the integration tests of that move and the one ledger (tests/integration client_review_move_test.go, client_verdict_one_ledger_test.go, client_verdict_unasked_test.go, docs_client_loop_test.go), until a later migration drops the table | F3 |
| code_pr_runs | Agent code PR | J | runs of the code agent against pull requests | |
| comments | Comments | J | core rows beside the graph (dual store since migration 1; Dgraph Comment) | |
| content_io_jobs | Content io jobs | J | Queue: doc file import/export jobs claimed FOR UPDATE SKIP LOCKED. Conversion is shared (business/ContentCodec, ContentIO/adapters/notion also used by ... | |
| conversation_members | Conversations | J | Declared cache: index of who is in every channel/DM/group | |
| conversations | Conversations | J | Declared cache: index of who is in every channel/DM/group | |
| csp_violations | CSP violations | J | browser CSP reports, a log read by time | |
| custom_emoji | Custom emoji | J | A workspace's own emoji (chat B25b): name, aliases, its picture's attachment, who added it; soft-deleted so a :name: stays text. Reactions name an emoji by id in Dgraph; no graph relation lives here | |
| cycle_feeds | Cycle ICS feeds | DEBT-F | secret ICS feed tokens beside calendar_feeds: the same feature built again | F9 |
| cycle_schedules | Cycle schedules | J | A project's automatic cycle schedule (weeks, cooldown, anchor): config rows | |
| cycle_unfinished_tasks | Cycle unfinished tasks | J | History: the tasks a cycle had not finished when completed, with when they joined, so its burndown keeps them | |
| dashboard_widgets | Dashboards | J | Widget layout and a copied query (jsonb); config rows, no Dgraph data cached | |
| dashboards | Dashboards | J | Dashboard pages (personal/project/workspace); config rows; values are computed at read time, nothing cached | |
| data_sources | Data sources | J | external databases a table reads, with encrypted passwords (secrets) | |
| data_table_ai_fills | Table AI fills | J | An AI column fill job: totals, cursor, state; one running per column (unique partial) | |
| data_table_cell_index | Table row query | J | Typed per-cell values of data_table_rows for filter/sort indexes (6.5 s select filter at 100k rows) | |
| data_table_change_seen | Table row ledger | J | A read marker per person per table (when they last looked at what AI, agents and automations changed), compared with the Postgres row ledger; like last_seen_channel | |
| data_table_change_sets | Table row ledger | J | Append-only change log with before/after per cell: history, undo, restore | |
| data_table_changes | Table row ledger | J | Append-only change log with before/after per cell: history, undo, restore | |
| data_table_computed | Data table computed | J | Computed Store: per formula/rollup generation, filled generation, kind, tables reached | |
| data_table_computed_dirty | Data table computed | J | Rows whose stored values wait to be worked out again, marked in the write's transaction | |
| data_table_edit_rules | Data table edit rules | J | Row/column edit rules for a Postgres-only table; layered on 553's grants (who edits) with which rows/columns, one permission check per write | |
| data_table_fields | Data | J | the fields (columns) of a data table, typed and ordered | |
| data_table_grants | Data table edit access | J | Per-person edit grants on a Postgres-only table; live-unique (table,user) | |
| data_table_links | Table rollups | J | Relation-field links between data-table rows, one row per link, kept out of the row cells (the only copy) | |
| data_table_row_templates | Record templates (airtable-17) | J | A table's named row templates: the cells a new row starts with, by field id, written through the same row write (CreateRow) that checks every row; belongs to a Postgres-owned data table (data_tables J) | |
| data_table_rows | Data | J | the rows of a data table: cells in JSON, queried, sorted and summed by SQL | |
| data_table_versions | Data table versions | J | Named points in time on the existing row ledger (no values copied; restore-to reuses the ledger): not a second versioning system | |
| data_table_views | Data | J | saved views of a data table (filters, sorts, layout) | |
| data_tables | Data | J | data tables (Airtable-like), whose rows SQL filters and sums | |
| doc_export_consents | Doc export consents | J | An owner's consent to include a private doc in workspace exports | |
| doc_file_versions | Doc file versions | J | Versions of an uploaded file node: n, attachments row, name, size, mime, note | |
| doc_snapshots | Doc snapshots | J | saved versions of a doc's body for history and restore | |
| doc_task_links | Doc task links | J | Declared source for a to-do in a doc that became a task (rights checked at conversion) driving checkbox sync; business/Refs projects it into the graph's refers_to with a drift sweep | |
| edit_proposals | Edit proposals | J | Suggested changes (person, agent or AI) held off the live doc, with hunks, decision and an in-flight 'pending' claim so one proposal applies once | |
| event_attendees | Calendar store | J | an event's guest list (members and email guests, role, response), with events (MAIN D-CAL-1) | |
| event_instance_answers | Calendar attendance | J | Per-instance RSVP answers for recurring events, unique per person/email | |
| event_ooo_rules | Event ooo rules | J | An out-of-office event's decline rule (new or all) and its message | |
| event_reminders | Calendar reminders | J | Each person's reminder minutes for an event (settings), fired through the one scheduled_jobs queue | |
| events | Calendar store | J | the calendar's one declared store (MAIN D-CAL-1), projected to the graph as CalEvent; the legacy store is F1 | |
| events.google_event_id | Calendar Google sync | DEBT-F | the legacy per-event Google id beside calendar_sync_refs: an event may be pushed twice | F2 |
| evidence_receipts | Evidence receipts | J | compliance evidence packs per period (fingerprint, manifest, chain check) | |
| form_submissions | Project forms | J | Append-only record of each submission's answers and the task/row it made | |
| form_uploads | Form files and rows | J | A visitor's file waiting for a form send, against a hashed claim; purged by a sweep with backoff | |
| github_comment_mappings | GitHub comment mappings | J | GitHub comment id to OneCamp comment id, an id map for sync | |
| github_import_jobs | GitHub import jobs | J | GitHub import runs and their progress | |
| github_links | GitHub links | J | a project's linked GitHub repo and its sync settings | |
| github_pr_reviews | GitHub PR reviews | J | pull-request reviews synced from GitHub | |
| github_sync_queue | GitHub sync queue | J | a work queue of GitHub syncs | |
| github_task_activities | GitHub task activities | J | GitHub activity shown on a task (PRs, commits), synced in | |
| github_webhook_deliveries | GitHub webhook deliveries | J | GitHub webhook deliveries, kept for replay and dedup | |
| goal_checkins | Goals | DEBT-F | goal status updates beside project_updates: two validators, two health lists | F6 |
| goal_projects | Goals | J | Goal-to-project links; progress is computed from the projects, not copied | |
| goals | Goals | J | Goals: owner, dates, measure, manual metric values, status and final_progress frozen at close | |
| guest_comments | Guest doc comments | DEBT-F | replies to a guest's doc comment live here, not in Dgraph Comment replies | F4 |
| guest_grants | Guest grants | J | a guest's link grants (token hash, scope, expiry), checked by token | |
| import_access_changes | Import access reviews | J | Each change a re-check made with before/after so an admin can undo it | |
| import_access_reviews | Import access reviews | J | One import's project and access gap (jira_security, linear_teams...) re-checked or for an admin | |
| import_chunks | Import pipeline | J | chunks of an import job, a work queue | |
| import_errors | Import pipeline | J | errors an import met, a log per job | |
| import_id_map | Import pipeline | J | vendor id to OneCamp id per import, an id map | |
| import_jobs | Import pipeline | J | import runs and their progress | |
| import_member_reviews | Import member reviews | J | Admin review queue for people old Todoist/Notion imports made project members, with the admin's outcome | |
| import_oauth_tokens | Import pipeline | J | encrypted vendor tokens for imports (secrets) | |
| import_priority_mappings | Import pipeline | J | vendor priority to OneCamp priority per import | |
| import_status_mappings | Import pipeline | J | vendor status to OneCamp status per import | |
| import_workspace_id_map | Import pipeline | J | vendor workspace id to OneCamp id, an id map | |
| inbox_marks | Inbox marks | J | A person's own dismiss marks on Inbox items (opaque item key); per-user UI state, no graph copy | |
| integrations | Integrations | J | connected apps with encrypted credentials (secrets) | |
| invitations | Org invitations | J | pending invitations by email and token | |
| invoices | Invoices | J | Money: invoices with numbered, case-insensitive unique numbers, frozen lines/seller/client snapshots and totals in cents | |
| item_labels | Sensitivity labels | J | Which sensitivity label is on a doc/board, with set/unset history; enforcement + audit rows, one live per item | |
| last_seen_activity | Last seen activity | J | when a person last read their activity, a read marker | |
| last_seen_channel | Last seen channel | J | when a person last read a channel, a read marker | |
| last_seen_chat | Last seen chat | J | when a person last read a chat, a read marker | |
| marketplace_templates | Marketplace | J | templates in the marketplace (kind, payload, installs) | |
| message_drafts | Message drafts | J | Each person's unsent composer drafts per place (private, user-owned settings-like rows) | |
| message_pins | Message pins | J | A conversation's pinned messages (max 100), by kind/id and message uuid; pins of deleted messages are dropped on read | |
| messages | Conversations | J | Message ledger for idempotent sends (unique author+conversation+client_msg_id) and once-only history copies (unique conversation+copied_from): cross-row unique claims | |
| milestone_projects | Milestones | J | Which projects show a milestone (order) and a task's one milestone (task FK, Postgres tasks) | |
| milestones | Milestones | J | native milestones (name, target day, tasks, across projects); Linear imports still map milestones to a task type (audit F10, watch) | |
| notification_deliveries | Notification deliveries | J | Delivery ledger: one row per event/person/channel, unique key = dedup claim, held/waiting states for the sweeper | |
| notification_email_log | Email notifications | J | emails sent, a log for dedup and audit | |
| notification_email_queue | Email notifications | J | emails waiting to be sent, a work queue | |
| notification_email_suppressions | Email notifications | J | addresses that bounced or unsubscribed | |
| oauth_clients | OAuth MCP | J | registered OAuth clients (MCP and apps) | |
| oauth_codes | OAuth MCP | J | short-lived OAuth codes (secrets) | |
| oauth_grants | OAuth MCP | J | OAuth grants and rotating tokens (secrets) | |
| oauth_requests | OAuth MCP | J | OAuth requests in flight, short-lived | |
| outbox | Outbox | J | Transactional outbox (held/ready/done/dead, per-key order, claims) | |
| password_reset_tokens | Password reset tokens | J | password reset tokens (secrets), short-lived | |
| person_merge_backups | Person merge backups | J | Backup of each stray User node and edge a one-time merge changed, so it can be put back | |
| person_preferences | Person preferences | J | A person's own typed settings as key/value (zone first) | |
| policy_scoped_values | Policy scoped values | J | Config: a policy value for one scope (e.g | |
| poll_votes | Polls | J | One row per vote; PK (poll,user,option) is a cross-row unique constraint and a vote is replaced in one transaction | |
| polls | Polls | J | Poll question, options, close time for channel, call and board polls (one table, one implementation) | |
| posts | Posts | J | core rows beside the graph (dual store since migration 1; Dgraph Post) | |
| project_billing | Project rates | J | Money: a project's currency and default billing rate in cents | |
| project_cycles | Project cycles | J | Sprints per project: unique (project,number) numbering in one tx, dates, done/carried counts frozen at completion (history) | |
| project_estimate_scales | Estimate scales | J | A project's points scale (fibonacci, tshirt...) and its options | |
| project_forms | Project forms | J | Public intake form config (unique token, fields jsonb, defaults for the task it makes) | |
| project_key_aliases | Task keys and types | J | Project keys unique across the workspace, retired-key aliases, and per-project task numbers (counter + unique (project_id, task_number)): cross-row unique constraints and a counter claim | |
| project_keys | Task keys and types | J | Project keys unique across the workspace, retired-key aliases, and per-project task numbers (counter + unique (project_id, task_number)): cross-row unique constraints and a counter claim | |
| project_labels | Project plans | J | Managed label set for projects (name, colour); config rows, live-unique name | |
| project_links | Project links | J | External URL cards on a project (unfurled title, site, icon/image keys) | |
| project_person_rates | Project rates | J | Money: per-person billing rate in a project | |
| project_plan_labels | Project plans | J | Join of projects to project_labels; relation between two Postgres-only rows | |
| project_plans | Project plans | J | Project lead, start/target dates with resolution, priority, status | |
| project_roles | Project roles | J | Declared cache: graph edges say who is in, the row says how much (adds commenter/viewer); where they disagree the lower holds; parity sweep fills rows; no row = graph's answer | |
| project_settings | Project parallel cycles | J | One settings row per project (parallel cycles, later work hours/zone) | |
| project_status_order | Board columns | DEBT-F | column order beside task_statuses.position: order kept twice | F7 |
| project_statuses | Project plans | J | Workspace-defined project statuses (name, category, colour) | |
| project_templates | Project templates | J | Saved project shapes (statuses + tasks with day offsets, jsonb) to start projects from; a snapshot, not live data | |
| project_updates | Project updates | J | Append-only project status posts (health + body, client-shared flag); current health is derived from the latest post, not copied | |
| projects | Projects | J | core rows beside the graph (dual store since migration 1; Dgraph Project) | |
| release_stages | Releases | J | Build/deploy statuses reported by CI webhooks per release; event rows, unique per provider/repo/kind/name | |
| release_tasks | Releases | J | Many-to-many tasks in releases (Jira fix versions), soft delete; FK to Postgres tasks | |
| releases | Releases | J | A project's named shipment (name, target, state, git tag/sha, notes) | |
| resource_follows | Resource follows | J | the one follow choice per thing (all/mentions/none), chat threads included (kind thread, the thread's id; F5 retired thread_participants.follow) | |
| resource_mention_syncs | Doc mentions | J | retired (D1): a doc's Mention node is the record that its mentions were kept; read only by the move into the graph (business/Doc mentionMove.go) and by a doc's first keeping there, one read by its uuid (domain/Doc OldMentionsOf), until a later migration drops the table | D1 |
| resource_mention_tracking | Doc mentions | J | since when docs' people-mentions are kept (one row per kind, migration 344), so an upgrade's first save of an older doc tells nobody | |
| resource_mentions | Doc mentions | J | retired (D1): who a doc body @mentions is on the doc's Mention node in the graph (mention_doc); read only by the move into it (business/Doc mentionMove.go) and by a doc's first keeping there, one read by its uuid (domain/Doc OldMentionsOf), until a later migration drops the table | D1 |
| resource_notices | Resource follows | J | Inbox notices for things with no item of their own (doc body mention, shared with you, proposal); ids only, idempotent dedup_key, the queue for push/email | |
| resource_view_days | Resource view days | J | Daily doc/board view counts per viewer (time series, 400-day sweep), a do-not-record-my-views setting, and a pre-Oct admin_audit_log index | |
| resource_views | Resource views | J | who viewed what and when, counted by SQL | |
| retention_hold_people | Retention holds | J | Who is on each hold, with add/remove stamps; append-only audit rows (user_id kept without FK so a hold outlives the user) | |
| retention_holds | Retention holds | J | Legal holds (governance): append-only, never deleted; audit-style records | |
| sandbox_runs | Agent code sandbox | J | code sandbox runs and their output | |
| saved_items | Saved items | J | a person's saved items and their reminders, read by person | |
| scheduled_jobs | Scheduled jobs | J | the one scheduled job queue (run_at, attempts, locks) | |
| scim_tokens | Scim tokens | J | SCIM provisioning tokens (hashes) | |
| sensitivity_labels | Sensitivity labels | J | Admin-defined sensitivity labels with rules (no_guest_links, no_export); config rows, live-unique name | |
| sla_rules | Sla timers | J | SLA rules per project (config), soft delete | |
| slack_bridge | Slack bridge | J | the Slack workspace install with its encrypted bot token (secrets) | |
| slack_bridge_links | Slack bridge | J | which Slack channel bridges to which OneCamp channel | |
| slack_bridge_messages | Slack bridge | J | Slack message ts to OneCamp post or comment, an id map that keeps the bridge loop-safe | |
| slack_emoji_map | Import pipeline | J | Slack emoji names to OneCamp emoji, a lookup | |
| slash_commands | Slash commands | J | the slash command registry | |
| status_rules | Status rules approvals | J | Per project and status: who may move a task in, required fields, approvers and count | |
| system_configs | System configs | J | instance settings, key and value | |
| task_changes | Task changes | J | Append-only, workspace-sequenced change log of task writes (30-day prune) for the Changes feed, webhooks updatedFrom and outbox sinks: event log/cursor, J. Overlap to note: Dgraph Activity is the ... | |
| task_cycles | Project cycles | J | Which cycle a task is in (one per task, PK task_uuid) | |
| task_field_values | Task fields | J | One value per task per custom field (jsonb) | |
| task_fields | Task fields | J | A project's custom task fields (type, options, currency, position); unique (project, lower(name)) | |
| task_key_aliases | Task key aliases | J | An imported task's source key (ENG-7) when its project's key differs, so the old key still resolves | |
| task_milestones | Milestones | J | Which projects show a milestone (order) and a task's one milestone (task FK, Postgres tasks) | |
| task_recurrences | Task recurrence | J | Repeat rule per task (schedule or on completion); job config with a Take/Put claim when a task is done | |
| task_restriction_grants | Restricted tasks | DEBT-D | who may see a restricted task, beside the Dgraph grant edges; goes with task_restrictions | D4 |
| task_restrictions | Restricted tasks | DEBT-D | restricted-task access beside the Dgraph grant edges business/Access reads: permissions built twice | D4 |
| task_slas | Sla timers | J | One timer per task (due/risk/met/missed, warned/breach-told stamps): timer/job state with a sweeper | |
| task_statuses | Task statuses | J | core rows beside the graph (dual store since migration 1; Dgraph Status) | |
| task_templates | Task templates | J | Task templates (jsonb body, default per type) per project/workspace; config rows with live-unique names | |
| task_time_entries | Task time entries | J | Time tracking for billing: a ledger with one running timer per person (partial unique index) | |
| task_types | Task keys and types | J | Work taxonomy: built-in and project task types (unique name per project) and each task's type | |
| task_views | Task views | J | The one saved task-list view model (filters, sort, grouping, layout as state jsonb) per scope, unique (user,scope,name); who sees it (personal/project/workspace) and its project's default are facts of the row (637), its project is its scope | |
| tasks | Tasks | J | core rows beside the graph (dual store since migration 1; Dgraph Task) | |
| teams | Teams | J | core rows beside the graph (dual store since migration 1; Dgraph Team) | |
| thread_comment_reactions | Table-row comments | DEBT-D | a second reaction system beside Dgraph Reaction; goes with thread_comments | D2 |
| thread_comments | Table-row comments | DEBT-D | a second comment system beside Dgraph Comment; fix: Comment on a row's target, move rows | D2 |
| thread_participants | Threads | J | Who took part (highest role ever held, deliberately sticky) and how far each read; read state is Postgres-only. Its follow column is retired (F5): read once by the chat-thread follow move, written by nothing; the choice is resource_follows' | |
| threads | Threads | J | Anchored thread: where it sits (Yjs range/block/message/time/cell), open/resolved, linked task | |
| threads.last_reply_at | Chat threads | DEBT-P | a copy of a thread's latest reply time, which the graph's replies hold; only moves forward | P2 |
| triage_decisions | Triage | J | Insert-only decision log with reason; duplicate_of is the record of the decision, the live relation is the TaskLink | |
| triage_items | Triage | J | Intake queue: tasks waiting for a decision, snooze, requester (incl | |
| triage_mail_seen | Triage mail | J | Message-ID keys already taken in; dedup claim so a mail lands once | |
| triage_mailboxes | Triage mail | J | A project's IMAP mailbox (sealed secret), poll schedule and lease; config + job state | |
| urgent_pings | Urgent pings | J | Rate-limit log for notify-anyway pings (count per sender/recipient window) | |
| user_ai_model_preference | AI authorized models | J | a person's chosen AI model | |
| user_notices_seen | Project roles | J | Which one-time notices a person dismissed | |
| user_notification_keywords | Keywords and vips | J | A person's notification keywords and VIP people: personal settings with cross-row unique (user, lower(keyword)) | |
| user_passkeys | User passkeys | J | WebAuthn credentials: auth secrets, unique credential_id | |
| user_places | User places | J | A person's stars and pins of any kind, ordered by fractional key; unique (user,kind,resource) | |
| user_recovery_codes | Totp two factor | J | two-factor recovery codes (hashes) | |
| user_vips | Keywords and vips | J | A person's notification keywords and VIP people: personal settings with cross-row unique (user, lower(keyword)) | |
| users | User | J | core rows beside the graph (dual store since migration 1; Dgraph User) | |
| users_channel_notification | Users channel notification | J | a person's notification setting per channel | |
| users_chat_notification | Users chat notification | J | a person's notification setting per chat | |
| users_fcm_token | Users fcm token | J | push notification device tokens per person | |
| users_notification_preferences | Email notifications | J | a person's notification settings and quiet hours; quiet_hours_tz is the F8 debt | |
| users_notification_preferences.quiet_hours_tz | Quiet hours | DEBT-F | a person's time zone beside person_preferences zone | F8 |
| users_project_notification | Users project notification | J | a person's notification setting per project | |
| webhook_deliveries | Webhook deliveries | J | Durable outgoing-webhook queue, unique (webhook,event) | |
| webhook_logs | Webhook logs | J | webhook deliveries, a log read by time | |
| webhooks | Webhooks | J | incoming and outgoing webhooks with tokens and secrets | |
| who_knows_opt_outs | Who knows opt outs | J | People who opted out of Who-knows suggestions; a setting that filters a graph answer by uuid | |
| work_roles | Project roles | J | a workspace's own named sets of project capabilities (jira-14), assigned through project_roles.custom_role_id; configuration, not a relation between graph entities | |
| workflow_runs | Workflow rules | J | runs of a workflow rule on a task (time, matched count), a log read by rule | |
| workflows | Workflows | J | workflow rules (trigger, conditions, actions) run on events | |
| workspace_memory_items | Workspace memory | J | workspace AI memory items (kind, content, owner, due date) | |
| workspace_nudges | AI nudges | J | AI nudges shown to a person (overdue commitments, unreviewed PRs) | |
