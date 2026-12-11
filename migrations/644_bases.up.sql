-- store-choice: a base holds data tables, which are Postgres (STORE-OWNERSHIP.md: data_tables, class J; "a table is Postgres-owned", connectDgraphDB.go tab_target), and its audience gates them in the same SQL read as their own visibility, general level and grants (data_tables, data_table_grants, J); a base snapshot is the existing named versions (data_table_versions, J) grouped by one id, no values copied | dgraph-checked: connectDgraphDB.go types Doc, Board, Project, Team, TreeStamp, Channel, ConversationTab and predicates tab_target, tab_node, doc_parent, board_*, project_*: no base, folder or space type holds tables, and no table is a Dgraph node
--
-- Migration 644 (airtable-17, tables A5/B15): bases. Every table lives in a
-- base (D-TB-2): the workspace's one "Tables" base holds every table there is,
-- with the id business/Base DefaultBase has answered since day 0, shown to the
-- workspace at the edit level, which is today's behaviour for every table.
--
-- Who opens a base (business/TableAccess base.go): its owner (created_by),
-- admins, and every member when visibility is 'workspace'. general_level is
-- what a workspace base's members do with it: 'edit' adds tables to it,
-- 'view' opens it alone. A table opens only when its base opens AND its own
-- rule does (visibility, general level, grants): a base never opens a private
-- table, and a table never opens its base. A base with no owner (the "Tables"
-- base) is the admins' to change, as a table with no creator is.
-- A delete is soft (deleted_at, deleted_by), and only of a base holding no live
-- table; a table in a deleted base opens to nobody but admins.
CREATE TABLE IF NOT EXISTS bases (
    id            uuid PRIMARY KEY,
    name          text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    description   text CHECK (char_length(description) <= 2000),
    icon          text CHECK (char_length(icon) <= 64),
    visibility    text NOT NULL DEFAULT 'private' CHECK (visibility IN ('private', 'workspace')),
    general_level text NOT NULL DEFAULT 'edit' CHECK (general_level IN ('view', 'edit')),
    created_by    uuid REFERENCES users(id) ON DELETE SET NULL,
    created_at    timestamptz NOT NULL DEFAULT NOW(),
    updated_at    timestamptz NOT NULL DEFAULT NOW(),
    deleted_at    timestamptz,
    deleted_by    uuid REFERENCES users(id) ON DELETE SET NULL
);
-- Every foreign key has an index leading with it (deleting a user looks here).
CREATE INDEX IF NOT EXISTS idx_fk_bases_created_by ON bases (created_by) WHERE created_by IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fk_bases_deleted_by ON bases (deleted_by) WHERE deleted_by IS NOT NULL;

INSERT INTO bases (id, name, visibility, general_level)
VALUES ('7ab1e5ba-5e00-4000-8000-000000000001', 'Tables', 'workspace', 'edit')
ON CONFLICT (id) DO NOTHING;

-- Every table there is goes into the "Tables" base, and a table made without
-- naming one does too (a constant default: Postgres 11+ adds it without a
-- rewrite). data_tables holds tables, not rows: the foreign key's check reads
-- a few hundred.
ALTER TABLE data_tables ADD COLUMN IF NOT EXISTS base_id uuid NOT NULL
    DEFAULT '7ab1e5ba-5e00-4000-8000-000000000001' REFERENCES bases(id);
-- A base's tables, and the foreign key's.
CREATE INDEX IF NOT EXISTS idx_fk_data_tables_base_id ON data_tables (base_id);

-- A base snapshot (B15) is the named versions one take made on the base's
-- tables, at one time: snapshot_id groups them. NULL is a table's own version.
ALTER TABLE data_table_versions ADD COLUMN IF NOT EXISTS snapshot_id uuid;
-- A restore reads one snapshot's versions; a base's list reads each of its
-- tables' snapshot versions, newest first.
CREATE INDEX IF NOT EXISTS idx_data_table_versions_snapshot ON data_table_versions (snapshot_id) WHERE snapshot_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_data_table_versions_snapshot_of ON data_table_versions (table_id, at DESC) WHERE snapshot_id IS NOT NULL AND deleted_at IS NULL;
