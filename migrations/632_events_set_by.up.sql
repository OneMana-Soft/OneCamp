-- store-choice: events is Postgres, the calendar's single source since F1 (STORE-OWNERSHIP.md: events, class J); set_by is a fact of one event row, read with it | dgraph-checked: Event (event_created_by, event_is_away), CalEvent (cal_event_organiser, cal_event_with, cal_event_on); no set_by, time-off or setter predicate on any type
-- V-1705: who set a person's time off for them (an admin, through
-- /admin/calendar/people/{userId}/time-off). NULL for everything people set
-- themselves, as every event before this has it, so no back-fill. It clears
-- when the person changes the event themselves; the audit log keeps who set it.
ALTER TABLE events ADD COLUMN IF NOT EXISTS set_by uuid NULL;
