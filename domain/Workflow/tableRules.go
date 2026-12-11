package workflowDomain

// A table's rules (#83 on the one engine, migration 643), run by
// models/postgres/Workflow tableRuleModel.go: the rules a table keeps and the
// runs they made. Every statement names the table the route names, so a rule
// or a run of another table, a project or the workspace answers as none.
//
// RuleColumns and RunColumns are the one list each read of a rule or a run
// scans, in models/postgres/Workflow's scanWorkflow and scanRun order.

// RuleColumns is a rule's columns, as scanWorkflow reads them.
const RuleColumns = `id, name, is_active, created_by, trigger_type, trigger_config,
	bot_name, channel_id, keywords, match_type, actions, run_count, last_run_at,
	last_error, created_at, updated_at, deleted_at, project_id, conditions, else_actions, paused_reason, table_id`

// RunColumns is a run's columns, as scanRun reads them.
const RunColumns = `id, workflow_id, trigger, project_id, COALESCE(subject_id, ''), COALESCE(subject, ''), status,
	COALESCE(branch, ''), COALESCE(error, ''), steps, started_at, finished_at, undone_by, undone_at, matched, table_id`

// ListTableRules is a table's live rules ($1), oldest first, at most 200
// (MaxRulesPerTable keeps a table far below it), on idx_workflows_table.
const ListTableRules = `SELECT ` + RuleColumns + ` FROM workflows
	WHERE deleted_at IS NULL AND table_id = $1 ORDER BY created_at, id LIMIT 200`

// CountTableRules is how many live rules a table ($1) keeps.
const CountTableRules = `SELECT count(*) FROM workflows WHERE deleted_at IS NULL AND table_id = $1`

// ListTableRuns is a table's ($1) runs newest first, before a time ($2,
// NULL for the newest), at most $3; one rule's when $4 names it (NULL for
// every rule's). The table is named either way, so a rule id from elsewhere
// finds nothing. On idx_workflow_runs_table_started.
const ListTableRuns = `SELECT ` + RunColumns + ` FROM workflow_runs
	WHERE table_id = $1
	  AND ($2::timestamptz IS NULL OR started_at < $2)
	  AND ($4::uuid IS NULL OR workflow_id = $4)
	ORDER BY started_at DESC LIMIT $3`

// TickFields is the checkbox fields of the tables ($1) a table's rules test,
// live ones only, as text: the engine reads a box nobody ticked as not
// ticked (business/Workflow markTicks). One read for every table, when the
// engine loads its rules, on idx_fk_data_table_fields_table_id.
const TickFields = `SELECT id::text FROM data_table_fields
	WHERE table_id = ANY($1::uuid[]) AND type = 'checkbox' AND deleted_at IS NULL`
