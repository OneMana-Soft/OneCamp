-- Named versions (tables B1): a name on a time of a table's row ledger. No
-- values are copied: the table goes back to one through restore-to with its
-- at. A delete is soft (deleted_at); a purged table takes its versions by the
-- foreign key. A table keeps 1,000 live and 5,000 in all (counted in the
-- naming INSERT). No index on name: it is user text (btree's 2,704 bytes).
CREATE TABLE IF NOT EXISTS data_table_versions (
    id          uuid PRIMARY KEY,
    table_id    uuid NOT NULL REFERENCES data_tables(id) ON DELETE CASCADE,
    name        text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
    at          timestamptz NOT NULL,
    created_by  uuid NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT NOW(),
    deleted_at  timestamptz
);
-- The foreign key's (the purge's cascade) and the 5,000 ceiling's count.
CREATE INDEX IF NOT EXISTS idx_fk_data_table_versions_table_id ON data_table_versions (table_id);
-- The list's pages, newest first, and the 1,000 live cap's count.
CREATE INDEX IF NOT EXISTS idx_data_table_versions_live ON data_table_versions (table_id, at DESC, id DESC) WHERE deleted_at IS NULL;
