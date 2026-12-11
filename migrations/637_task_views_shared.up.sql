-- store-choice: task_views is Postgres, the one saved task-view model since 176 (STORE-OWNERSHIP.md: task_views, class J); who sees a view and whether it is its project's default are facts of the view row, read with it, and the view's project is its existing scope | dgraph-checked: Project (project_*), Task (task_*), User; connectDgraphDB.go has no View, Favourite, Star or default-view type or predicate
-- linear-30: shared task views. A view is its owner's alone ('personal'), its
-- project's ('project': everyone in the project reads it; only on a
-- 'project:<uuid>' scope) or the workspace's ('workspace': every member reads
-- it on My Tasks; only on the 'mine' scope). A project's admins make one of
-- its project views the view its members open the project on (is_default),
-- one per project among live views.
ALTER TABLE task_views
    ADD COLUMN IF NOT EXISTS "visibility" varchar NOT NULL DEFAULT 'personal'
        CHECK (visibility IN ('personal', 'project', 'workspace')),
    ADD COLUMN IF NOT EXISTS "is_default" boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT task_views_visibility_scope CHECK (
        (visibility <> 'project' OR scope LIKE 'project:%')
        AND (visibility <> 'workspace' OR scope = 'mine')
        AND (NOT is_default OR visibility = 'project')),
    -- A scope is 'mine' or 'project:<uuid>' (44 bytes): bounded, so the
    -- indexes below that key it never meet Postgres's btree entry limit.
    ADD CONSTRAINT task_views_scope_bounded CHECK (octet_length(scope) <= 64);

-- The shared views of a list, read beside the person's own on every open
-- (uq_task_views_name_live leads with user_id for those). The octet_length
-- term is always true (the CHECK above); it says the key is bounded, and the
-- reads repeat it (domain/TaskView) so the planner matches the predicate.
CREATE INDEX IF NOT EXISTS idx_task_views_shared_live ON task_views (scope)
    WHERE visibility <> 'personal' AND deleted_at IS NULL AND octet_length(scope) <= 64;

-- One default view a project, among its live views.
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_views_default_live ON task_views (scope)
    WHERE is_default AND deleted_at IS NULL AND octet_length(scope) <= 64;
