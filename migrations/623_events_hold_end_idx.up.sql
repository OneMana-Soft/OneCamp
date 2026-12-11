-- no-transaction
-- basecamp-37 A: focus time and time off hold a person's notifications while
-- they run (models/postgres/UserNotificationPreference FocusStore
-- RunningKinds). Every push fan-out and every preference read asks it, for
-- every recipient, so it reads a person's holding events where the rule is
-- selective, by their end: a timed one ending after now (end_at > NOW()), a
-- whole-day one (end_at IS NULL) ending after yesterday (end_date). Past
-- events, however many, are never read. Only the two holding kinds, and only
-- events not in the trash.
-- CONCURRENTLY: built without blocking writes; one statement per file,
-- outside a transaction (sqlx reads the first line). A build that fails
-- leaves an INVALID index: drop it and run the migration again.
CREATE INDEX CONCURRENTLY IF NOT EXISTS events_hold_end_idx ON events (created_by, end_at, end_date)
    WHERE kind IN ('focus', 'out_of_office') AND deleted_at IS NULL;
