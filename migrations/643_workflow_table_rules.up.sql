-- rules83 (#83): a table's rules on the one engine. A rule may belong to a
-- table (as one may to a project) and start when a row is made or changed;
-- its runs carry the table so the table's history is one indexed read.
-- store-choice: rules, their runs and tables are all Postgres rows (workflows, workflow_runs, data_tables; a table is Postgres-owned); table_id joins two Postgres rows and copies no graph relation | dgraph-checked: initializers/dgraphInit/connectDgraphDB.go has no workflow, rule, run or data table type or predicate (only chat_section_rule, a sidebar section's rule)
ALTER TABLE workflows ADD COLUMN IF NOT EXISTS table_id uuid;
ALTER TABLE workflow_runs ADD COLUMN IF NOT EXISTS table_id uuid;

CREATE INDEX IF NOT EXISTS idx_workflows_table
    ON workflows (table_id)
    WHERE deleted_at IS NULL AND table_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_workflow_runs_table_started
    ON workflow_runs (table_id, started_at DESC)
    WHERE table_id IS NOT NULL;

-- The list 604 set plus row_created and row_changed, checked as it's added,
-- in one transaction (a small table), as 495 and 604 did.
ALTER TABLE workflows DROP CONSTRAINT IF EXISTS workflows_trigger_type_check;
ALTER TABLE workflows ADD CONSTRAINT workflows_trigger_type_check
    CHECK (trigger_type IN ('message_posted', 'reaction_added', 'user_joined_channel', 'task_created', 'task_status_changed', 'meeting_ended', 'task_assigned', 'task_field_changed', 'schedule', 'task_due_soon', 'task_overdue', 'form_submitted', 'approval_decided', 'task_arrived', 'row_created', 'row_changed'));
