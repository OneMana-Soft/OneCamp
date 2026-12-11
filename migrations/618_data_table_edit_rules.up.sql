-- gsheets-collab-05 + airtable-15 (tables, 23 Nov 2026): a table's edit rules
-- (business/DataTable editRules.go). Until now whoever edited a table's rows
-- edited every cell of every row. A table now may keep, in one row here:
--   rows_by 'anyone'             whoever edits its rows edits any of them;
--   rows_by 'owner_or_assignee'  a row is edited, deleted and brought back
--                                only by whoever added it and the people in
--                                its assignee_field (a people column);
--   columns {field id: [ids]}    a locked column, edited only by the members
--                                named (none: only the table's owner and
--                                admins); everyone else reads it.
-- The table's owner and admins always edit everything; only they change the
-- rules. Every row write reads this row once, by its key, in its own
-- transaction. Rules are cleared by an update, never deleted.
CREATE TABLE IF NOT EXISTS data_table_edit_rules (
    table_id       uuid PRIMARY KEY REFERENCES data_tables(id) ON DELETE CASCADE,
    rows_by        text NOT NULL DEFAULT 'anyone' CHECK (rows_by IN ('anyone', 'owner_or_assignee')),
    assignee_field uuid REFERENCES data_table_fields(id) ON DELETE SET NULL,
    columns        jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(columns) = 'object'),
    changed_by     uuid REFERENCES users(id) ON DELETE SET NULL,
    changed_at     timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_fk_data_table_edit_rules_assignee_field ON data_table_edit_rules (assignee_field) WHERE assignee_field IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fk_data_table_edit_rules_changed_by ON data_table_edit_rules (changed_by) WHERE changed_by IS NOT NULL;
