DROP INDEX IF EXISTS uq_task_views_default_live;
DROP INDEX IF EXISTS idx_task_views_shared_live;
ALTER TABLE task_views DROP CONSTRAINT IF EXISTS task_views_scope_bounded, DROP CONSTRAINT IF EXISTS task_views_visibility_scope;
ALTER TABLE task_views DROP COLUMN IF EXISTS is_default, DROP COLUMN IF EXISTS visibility;
