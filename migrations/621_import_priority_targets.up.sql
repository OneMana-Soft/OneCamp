-- V-1493: an import's priority map was never saved when a row mapped to
-- Urgent or to No priority. The import wizard offers both, every provider's
-- default map prefills them, and the task worker applies them
-- (business/Import/provider ApplyPriorityMap), but the check migration 60
-- wrote kept only low, medium and high, so the one transaction that saves the
-- map failed on its first urgent or none row and the whole map was lost. The
-- check now admits what business/TaskPriority's IsOrNone accepts, the one
-- scale a task's priority is set on: urgent, high, medium, low, and '' (none).
-- tests/integration/import_checks_fit_test.go holds it to that list.
--
-- The check is added NOT VALID and then validated, as 609 does. sqlx runs the
-- migration in one transaction, so the lock DROP and ADD CONSTRAINT take is
-- held through VALIDATE's scan to the commit: no more than a plain ADD
-- CONSTRAINT would. The table is small (a few rows per import), and every row
-- passes (the old list is a subset of the new).
ALTER TABLE import_priority_mappings DROP CONSTRAINT IF EXISTS import_priority_mappings_target_priority_check;

ALTER TABLE import_priority_mappings ADD CONSTRAINT import_priority_mappings_target_priority_check
    CHECK (target_priority IN ('urgent', 'high', 'medium', 'low', '')) NOT VALID;

ALTER TABLE import_priority_mappings VALIDATE CONSTRAINT import_priority_mappings_target_priority_check;
