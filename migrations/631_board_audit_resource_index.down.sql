-- Down of 631. A plain DROP, not CONCURRENTLY: sqlx-cli 0.8 runs a revert in
-- a transaction whatever its first line says (migration 358's precedent), and
-- dropping an index is quick. lock_timeout keeps its brief ACCESS EXCLUSIVE
-- from queueing behind a long transaction; on a timeout nothing changes and
-- the revert can run again. No audit row is deleted.
SET LOCAL lock_timeout = '5s';
DROP INDEX IF EXISTS idx_admin_audit_log_board_events;
