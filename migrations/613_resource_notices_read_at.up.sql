-- Migration 613: a notice's own read mark (notifications M6).
--
-- An Inbox notice (resource_notices, migration 210) had no read: opening the
-- doc or board it is about, from its push, the Inbox or anywhere, left it
-- counted. read_at is when its person opened the thing it is about
-- (business/ResourceView Opened -> domain/Activity ReadNotices, pgexec);
-- the Inbox's one rule (business/Activity unreadInInbox) counts a notice with
-- a read mark as read, as it does an item read in its conversation or thread.
--
-- resource_notices is big (a row per recipient per event; swept after 90
-- days, business/Follow cleanup.go). A nullable column with no default is a
-- catalog change on Postgres 12: no row is rewritten. It still takes ACCESS
-- EXCLUSIVE for that instant, so lock_timeout keeps it from queueing behind a
-- long transaction (and every query behind it): on a timeout the migration's
-- transaction rolls back, nothing changes, and the deploy reruns it. SET LOCAL
-- ends with this transaction. Its index is migration 614 (CONCURRENTLY).
SET LOCAL lock_timeout = '5s';
ALTER TABLE resource_notices ADD COLUMN IF NOT EXISTS read_at TIMESTAMP WITH TIME ZONE;
