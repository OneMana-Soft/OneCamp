-- Migration 647 down: a table's row templates go.
DROP INDEX IF EXISTS idx_data_table_row_templates_live_name;
DROP INDEX IF EXISTS idx_fk_data_table_row_templates_table_id;
DROP TABLE IF EXISTS data_table_row_templates;
