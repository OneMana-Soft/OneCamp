-- 646 (forms06, the chat door): a request sent to a project's triage from a
-- message keeps which message it was, so the queue links back to it for those
-- who may read that message (business/Triage chat.go). A post in a channel is
-- 'post', a direct or group message 'chat'; both are graph ids (Dgraph keeps
-- the messages), held here as text. Every other door leaves both empty.
-- store-choice: triage_items is Postgres, triage's intake queue (STORE-OWNERSHIP.md: triage_items, class J); the message a request came by is where it came from, a fact of the one request row beside source and requester_uuid (itself a graph id), written once with it and read only with it, one row per queue page: no relation anything walks, no copy of an edge | dgraph-checked: connectDgraphDB.go types Task (no predicate naming the message it was made from), Post and Chat (post_*/chat_* name no task), refers_to (the work graph's edges, business/Refs keeps them in step with a message's text, so an edge its text doesn't name is taken off), EntityLink (sources task/project/event, refs doc/board/task: no message): no predicate for a task asked from a message
ALTER TABLE triage_items
    ADD COLUMN IF NOT EXISTS message_kind varchar(4),
    ADD COLUMN IF NOT EXISTS message_id   varchar(64);

-- Both or neither. message_kind IS NOT NULL is said outright: a NULL kind makes
-- "IN (...)" NULL, and a CHECK lets NULL through, so an id without its kind
-- would pass without it.
ALTER TABLE triage_items
    DROP CONSTRAINT IF EXISTS triage_items_message_check,
    ADD CONSTRAINT triage_items_message_check CHECK (
        (message_kind IS NULL AND message_id IS NULL)
        OR (message_kind IS NOT NULL AND message_kind IN ('post', 'chat') AND message_id IS NOT NULL AND message_id <> '')
    );
