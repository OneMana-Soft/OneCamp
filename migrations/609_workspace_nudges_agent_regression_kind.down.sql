-- Back to the kind check migration 75 wrote, validated: the schema the binary
-- before 609 shipped with. That binary can't write an agent_regression nudge,
-- and Postgres checks every row an UPDATE writes, so an agent_regression row
-- left as it was would make its owner's dismiss fail, and the old memory
-- pass's one UPDATE across everyone's nudges with it. So such a nudge is kept
-- (nothing is deleted; its title, body and link stay) and shown as generic,
-- at any status, as the check covers closed rows too. Going up again leaves
-- it generic. The open nudges' unique index is on dedup_key alone, so the
-- change of kind can't collide with another nudge.
UPDATE workspace_nudges SET kind = 'generic' WHERE kind = 'agent_regression';

ALTER TABLE workspace_nudges DROP CONSTRAINT IF EXISTS workspace_nudges_kind_check;

ALTER TABLE workspace_nudges ADD CONSTRAINT workspace_nudges_kind_check CHECK (kind IN (
    'overdue_commitment', 'stale_question', 'blocked_task',
    'unreviewed_pr', 'idle_decision', 'generic'
));
