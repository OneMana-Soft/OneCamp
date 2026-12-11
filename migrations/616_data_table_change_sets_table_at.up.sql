-- no-transaction
-- A table's change sets by time: a table put back counts and then reads its
-- changes after a time (s.table_id = $1 AND s.at > $2, domain/DataTable
-- putBack.go), and the only index led by table_id puts actor before at, so
-- with many tables Postgres read every table's change sets instead. Not
-- partial: the put back reads every kind of change set.
-- CONCURRENTLY: built without blocking writes; one statement per file, outside
-- a transaction (sqlx reads the first line). A build that fails leaves an
-- INVALID index: drop it and run the migration again.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_data_table_change_sets_table_at ON data_table_change_sets (table_id, at);
