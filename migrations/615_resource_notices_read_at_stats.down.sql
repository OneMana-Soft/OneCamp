-- Migration 615 down: statistics are not schema; there is nothing to undo,
-- and the previous binary runs on the database as it is. (613's down drops
-- read_at, and its statistics with it.)
SELECT 1;
