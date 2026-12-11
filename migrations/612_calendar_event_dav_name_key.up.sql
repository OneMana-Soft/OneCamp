-- no-transaction
-- CalDAV write (gcal-8 H6): one live event per app-given name on a calendar
-- (611's dav_name). The predicate bounds every name to 255 bytes for the
-- btree's entry limit. CONCURRENTLY: events is big, so the build doesn't
-- block its writes; one statement, outside a transaction (sqlx reads the
-- first line). A build that fails leaves an INVALID index: drop it and run
-- the migration again.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS events_calendar_dav_name_key ON events (calendar_id, dav_name) WHERE dav_name IS NOT NULL AND deleted_at IS NULL AND octet_length(dav_name) <= 255;
