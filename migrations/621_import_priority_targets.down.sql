-- Back to the check migration 60 wrote: the schema the binary before 621
-- shipped with. That check refuses urgent and none, and Postgres checks every
-- row, so a row mapping to either would stop the check being added. Such a row
-- is kept (nothing is deleted: an import that runs again still reads a map)
-- and moved to the nearest priority the old scale has: urgent to high, as the
-- old binary itself read an urgent priority, and none to low, the least
-- pressing it has. Going up again leaves them as they are.
UPDATE import_priority_mappings SET target_priority = 'high' WHERE target_priority = 'urgent';
UPDATE import_priority_mappings SET target_priority = 'low' WHERE target_priority = '';

ALTER TABLE import_priority_mappings DROP CONSTRAINT IF EXISTS import_priority_mappings_target_priority_check;

ALTER TABLE import_priority_mappings ADD CONSTRAINT import_priority_mappings_target_priority_check
    CHECK (target_priority IN ('low', 'medium', 'high'));
