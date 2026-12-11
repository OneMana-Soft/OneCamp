-- 637's rule again: a shared search becomes its owner's alone first, since
-- only My Tasks may hold a workspace view under it.
UPDATE task_views SET visibility = 'personal' WHERE scope = 'search' AND visibility = 'workspace';
ALTER TABLE task_views
    DROP CONSTRAINT IF EXISTS task_views_visibility_scope,
    ADD CONSTRAINT task_views_visibility_scope CHECK (
        (visibility <> 'project' OR scope LIKE 'project:%')
        AND (visibility <> 'workspace' OR scope = 'mine')
        AND (NOT is_default OR visibility = 'project'));
