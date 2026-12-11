-- Down of 613: drop the read marks (a catalog change on Postgres 12, no
-- rewrite). No notice is deleted; the previous binary never names read_at.
SET LOCAL lock_timeout = '5s';
ALTER TABLE resource_notices DROP COLUMN IF EXISTS read_at;
