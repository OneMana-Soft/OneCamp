-- store-choice: a read marker beside the table row ledger, which is Postgres (data_table_change_sets, data_table_changes; class J) and is what it is compared with; data tables have no Dgraph type; same class as last_seen_channel and last_seen_chat | dgraph-checked: connectDgraphDB.go types and predicates for DataTable, data_table, table_row, seen, last_seen, read_at: none for tables or a table's rows; channel/chat read markers are Postgres (last_seen_channel, last_seen_chat)
-- claude-sheets-02: when a person last looked at what changed in a table.
-- The grid marks the cells OneCamp's AI, an agent or an automation changed
-- after it (business/DataTable changesSeen.go), and "Changes since you
-- looked" lists them; opening that list, or "Mark all seen", moves it. One
-- row per person per table, written only by that person, never moved back.
-- No row: the table reads as last looked at a window ago (changesSeen.go).
CREATE TABLE IF NOT EXISTS data_table_change_seen (
    table_id uuid NOT NULL REFERENCES data_tables(id) ON DELETE CASCADE,
    user_id  uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    seen_at  timestamptz NOT NULL,
    PRIMARY KEY (table_id, user_id)
);

-- users(id) is deleted with the person's rows: their markers go too.
CREATE INDEX IF NOT EXISTS idx_fk_data_table_change_seen_user_id
    ON data_table_change_seen (user_id);
