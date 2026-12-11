-- Migration 627 (linear-45 P2, chat lane): an Inbox snooze can be a folded
-- row's. The Inbox folds one person's mentions in one thread, or their doc
-- shares in a day, into one row; snoozing the row snoozes every notice in it,
-- each its own saved_items entry, and the entries share group_id. Later lists,
-- changes, ends and brings back a group as one (domain/SavedItem). The id is
-- made by the server, never read from or sent to the app; NULL on entries
-- saved before groups, each its own group (COALESCE(group_id, id)). Every read
-- and write of group_id is also by user_id (the session's, or the due job's
-- person), served by the unique (user_id, item_type, item_id) index's prefix
-- over one person's rows: group_id needs no index of its own. No foreign key,
-- as the rest of saved_items. A nullable column without a default: no table
-- rewrite on Postgres 12.
ALTER TABLE saved_items ADD COLUMN IF NOT EXISTS group_id uuid;

-- The Inbox and its badge read, on every load, the snoozes that came back
-- since the person's last look (domain/SavedItem ReturnedMarks: item_type
-- 'inbox', done_at set, reminded_at after the look). The unique index's prefix
-- would read every Inbox snooze the person ever ended; this partial index
-- holds only ended Inbox snoozes, by person and the time each came back, so
-- the read is a range over what came back since the look. Two fixed-width
-- columns, no user text.
CREATE INDEX IF NOT EXISTS saved_items_returned_idx ON saved_items (user_id, reminded_at)
	WHERE item_type = 'inbox' AND done_at IS NOT NULL;
