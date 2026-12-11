-- Migration 615: statistics for resource_notices.read_at (notifications M6).
--
-- 613 adds read_at with no statistics, and nothing makes autovacuum analyze
-- the table until a tenth of it changes. Until then Postgres guesses that a
-- person has almost no unread notices, so the badge's unread page
-- (domain/Follow UnreadNoticePage) reads EVERY one of them through 614's
-- partial index and sorts them, on every badge call, where with statistics
-- it reads resource_notices_user_idx and stops at its LIMIT of 50.
--
-- ANALYZE of one column samples at most 30,000 rows and takes SHARE UPDATE
-- EXCLUSIVE: reads and writes go on. Statistics are not schema, so a lock
-- it cannot get in 5s (an anti-wraparound vacuum holds it) skips the
-- ANALYZE instead of holding every server's start; autovacuum then
-- analyzes on its own schedule.
DO $$
BEGIN
  SET LOCAL lock_timeout = '5s';
  ANALYZE resource_notices (read_at);
EXCEPTION WHEN lock_not_available THEN
  RAISE NOTICE 'migration 615: resource_notices is locked; autovacuum will analyze read_at';
END $$;
