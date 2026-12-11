-- Down 627: the group and the index of returned snoozes go. The binary before
-- it never names group_id, lists a folded row's snoozes as one entry each and
-- never reads what came back since a look; no row is deleted, nothing else
-- changes.
DROP INDEX IF EXISTS saved_items_returned_idx;
ALTER TABLE saved_items DROP COLUMN IF EXISTS group_id;
