-- store-choice: work_roles is a workspace's own named set of project capabilities (configuration, like capability_policies), assigned through project_roles, which is Postgres since 320 (STORE-OWNERSHIP.md: project_roles, class J); status_rules.roles extends the status rule row it belongs to | dgraph-checked: Project (project_members, project_admins), User, Team: no role type or predicate in connectDgraphDB.go; the graph's edges still say who is in a project
-- jira-14: custom project roles (Work Access, WA2d) and transition
-- permissions by role.
--
-- A custom role is a name and the member's capabilities it adds to reading
-- (business/WorkAccess: comment, create tasks, change them wholly or in
-- parts, delete one's own, log time, post updates, add files). Each added
-- capability is judged as a member's, so a project's own rules bind it and it
-- never reaches past a member. The workspace's admins make, change and remove
-- them; a removed role is kept (deleted_at), and those who held it go back to
-- the row's role.
CREATE TABLE IF NOT EXISTS work_roles (
    id          uuid        PRIMARY KEY,
    name        varchar(40) NOT NULL,
    adds        text[]      NOT NULL DEFAULT '{}',
    created_by  uuid        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT NOW(),
    updated_by  uuid        NOT NULL,
    updated_at  timestamptz NOT NULL DEFAULT NOW(),
    deleted_at  timestamptz NULL,
    deleted_by  uuid        NULL,
    CHECK (cardinality(adds) <= 16)
);
-- A live role's name is the workspace's only one (case aside).
CREATE UNIQUE INDEX IF NOT EXISTS uq_work_roles_name_live ON work_roles (lower(name)) WHERE deleted_at IS NULL;

-- Someone's custom role in a project. The row's role stays the custom role's
-- floor (commenter when it comments, else viewer), so every check that reads
-- the role alone answers no more than that.
ALTER TABLE project_roles ADD COLUMN IF NOT EXISTS custom_role_id uuid NULL REFERENCES work_roles(id);
CREATE INDEX IF NOT EXISTS project_roles_custom_role ON project_roles (custom_role_id) WHERE custom_role_id IS NOT NULL;

-- A status rule may let in roles: the project's admins and whoever holds one
-- of these (a built-in role's name, or a custom role's id).
ALTER TABLE status_rules ADD COLUMN IF NOT EXISTS roles text[] NOT NULL DEFAULT '{}';
ALTER TABLE status_rules DROP CONSTRAINT IF EXISTS status_rules_who_check;
ALTER TABLE status_rules ADD CONSTRAINT status_rules_who_check CHECK (who IN ('anyone', 'admins', 'people', 'roles'));
