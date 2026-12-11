-- Migration 644 down: tables stand alone again, and a base snapshot's versions
-- stay as each table's own.
DROP INDEX IF EXISTS idx_data_table_versions_snapshot_of;
DROP INDEX IF EXISTS idx_data_table_versions_snapshot;
ALTER TABLE data_table_versions DROP COLUMN IF EXISTS snapshot_id;
DROP INDEX IF EXISTS idx_fk_data_tables_base_id;
ALTER TABLE data_tables DROP COLUMN IF EXISTS base_id;
DROP TABLE IF EXISTS bases;
