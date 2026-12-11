-- 646 down: requests forget the message they were sent from.
ALTER TABLE triage_items DROP CONSTRAINT IF EXISTS triage_items_message_check;
ALTER TABLE triage_items
    DROP COLUMN IF EXISTS message_id,
    DROP COLUMN IF EXISTS message_kind;
