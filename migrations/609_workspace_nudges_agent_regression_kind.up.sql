-- V-1283: an agent that started failing its tests never told its owner. Its
-- nudge (kind agent_regression, business/AIAgent/agentRegressionNudge.go) was
-- refused by the kind check migration 75 wrote, so none was ever stored. The
-- check now admits every kind the code writes: the Kind constants of
-- models/postgres/WorkspaceNudge, the one list the writers use.
--
-- The check is added NOT VALID and then validated. sqlx runs the migration in
-- one transaction, so the ACCESS EXCLUSIVE lock DROP and ADD CONSTRAINT take
-- is held through VALIDATE's scan to the commit: it locks no less than a plain
-- ADD CONSTRAINT would. The scan is short (the open nudges and 30 days of
-- closed ones), and every row passes (the old list is a subset of the new).
ALTER TABLE workspace_nudges DROP CONSTRAINT IF EXISTS workspace_nudges_kind_check;

ALTER TABLE workspace_nudges ADD CONSTRAINT workspace_nudges_kind_check CHECK (kind IN (
    'overdue_commitment', 'stale_question', 'blocked_task',
    'unreviewed_pr', 'idle_decision', 'agent_regression', 'generic'
)) NOT VALID;

ALTER TABLE workspace_nudges VALIDATE CONSTRAINT workspace_nudges_kind_check;
