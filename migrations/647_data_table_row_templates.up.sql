-- store-choice: a row template belongs to a data table, which is Postgres (STORE-OWNERSHIP.md: data_tables, class J; "a table is Postgres-owned", connectDgraphDB.go tab_target), and its cells are a row's cells by field id, as data_table_rows.values holds them, checked by the same row write that makes a row from it | dgraph-checked: connectDgraphDB.go types and predicates (no template type or predicate; tab_target, doc_*, board_*, task_*) and the Postgres template stores (task_templates 554 holds task bodies, project_templates 186 project shapes, marketplace_templates whole packages): none holds a table's rows
--
-- Migration 647 (airtable-17, tables B15): record templates. A table's named
-- row templates: a name, the cells a new row starts with (by field id, at
-- most a row's size), and a place in the list. Who may (business/DataTable
-- rowTemplates.go): those who manage the table make, change and delete them;
-- those who edit its rows list and use them, and a row made from one is
-- CreateRow's, its cells checked again as they are then (a field gone since
-- is left out). At most 50 live templates a table, counted when one is made.
-- A delete is soft (deleted_at, deleted_by); a table deleted for good takes
-- its templates (ON DELETE CASCADE).
CREATE TABLE IF NOT EXISTS data_table_row_templates (
    id          uuid PRIMARY KEY,
    table_id    uuid NOT NULL REFERENCES data_tables(id) ON DELETE CASCADE,
    name        varchar(120) NOT NULL CHECK (char_length(name) >= 1),
    cells       jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(cells) = 'object'),
    position    double precision NOT NULL DEFAULT 0,
    created_by  uuid NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT NOW(),
    updated_at  timestamptz NOT NULL DEFAULT NOW(),
    deleted_at  timestamptz,
    deleted_by  uuid
);
-- The foreign key's index (deleting a table for good looks here).
CREATE INDEX IF NOT EXISTS idx_fk_data_table_row_templates_table_id ON data_table_row_templates (table_id);
-- A table's live templates: listed, counted under the cap, and each name
-- once (case ignored).
CREATE UNIQUE INDEX IF NOT EXISTS idx_data_table_row_templates_live_name
    ON data_table_row_templates (table_id, lower(name)) WHERE deleted_at IS NULL;
