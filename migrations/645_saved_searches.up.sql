-- store-choice: task_views is Postgres, the one saved-view model since 176 (STORE-OWNERSHIP.md: task_views, class J); a saved search is one more of its scopes ('search'), read and run with its row, and no table is added | dgraph-checked: Project (project_*), Task (task_*), User; connectDgraphDB.go has no View, SavedSearch, Search or Query type or predicate
-- Saved searches (rows asana-13, jira-13, linear-31): a saved search is a
-- task view whose scope is 'search', its state the query as its saver typed
-- it and the tree built from it as them (business/TaskView). It is its
-- owner's ('personal'), or the workspace's ('workspace': every member may run
-- it, each as themselves). So a 'workspace' view may now be on the 'search'
-- scope as well as on My Tasks ('mine'); every other rule of 637 stands.
ALTER TABLE task_views
    DROP CONSTRAINT IF EXISTS task_views_visibility_scope,
    ADD CONSTRAINT task_views_visibility_scope CHECK (
        (visibility <> 'project' OR scope LIKE 'project:%')
        AND (visibility <> 'workspace' OR scope IN ('mine', 'search'))
        AND (NOT is_default OR visibility = 'project'));
