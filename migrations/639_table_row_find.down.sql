-- The extension stays: another database object may use it, and dropping it
-- needs the same superuser that made it. The index is 641's, reverted first.
DROP FUNCTION IF EXISTS data_table_row_text(jsonb);
