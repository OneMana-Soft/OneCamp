-- claude-sheets-02: the seen markers go; the row ledger they were compared with stays.
DROP INDEX IF EXISTS idx_fk_data_table_change_seen_user_id;
DROP TABLE IF EXISTS data_table_change_seen;
