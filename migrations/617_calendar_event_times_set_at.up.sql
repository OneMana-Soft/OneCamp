-- V-816: when an event's time (start, end, all-day dates or zone) was last
-- set. An answer given before it reads as awaiting for the new time, the
-- answer itself kept as history. NULL, as every event before this has it,
-- means every answer stands, so existing rows are left as they are.
ALTER TABLE events ADD COLUMN IF NOT EXISTS times_set_at timestamptz NULL;
