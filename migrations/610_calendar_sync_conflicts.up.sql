-- gcal-8 H3a: calendar sync's conflict record. When both sides changed an
-- event and Google's or Outlook's change won, the owner's losing version is
-- kept here, as the event edit takes it (losing: title, start, end, all-day,
-- location, notes, recurrence), for the owner to put back ("Keep mine") or
-- dismiss. A row is never deleted: it is resolved, kept, dismissed or
-- superseded by a newer conflict on the same event, and one event has at
-- most one open conflict. won_at is the winning change's own time, when the
-- provider said it.
--
-- Postgres 12: ids come from the application, and every statement can run
-- twice. No index holds user text (the btree entry limit): losing is read
-- by its row only.

CREATE TABLE IF NOT EXISTS calendar_sync_conflicts (
    "id"           uuid PRIMARY KEY NOT NULL,
    "event_id"     uuid NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    "owner_id"     uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    -- A link disconnected and gone leaves its conflicts to their owner.
    "link_id"      uuid REFERENCES calendar_sync_links(id) ON DELETE SET NULL,
    "provider"     varchar(16) NOT NULL CHECK (provider IN ('google', 'microsoft')),
    "losing"       jsonb NOT NULL CHECK (jsonb_typeof(losing) = 'object'),
    "won_at"       timestamptz,
    "created_at"   timestamptz NOT NULL DEFAULT NOW(),
    "resolved_at"  timestamptz,
    "resolved_how" varchar(12) CHECK (resolved_how IN ('kept', 'dismissed', 'superseded')),
    CONSTRAINT calendar_sync_conflicts_resolved_check CHECK ((resolved_at IS NULL) = (resolved_how IS NULL))
);

-- One open conflict per event; the owner's open ones, newest first; a link's
-- open ones (the admin's ledger counts them); and every one of an event.
CREATE UNIQUE INDEX IF NOT EXISTS calendar_sync_conflicts_open_event_idx ON calendar_sync_conflicts (event_id) WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS calendar_sync_conflicts_open_owner_idx ON calendar_sync_conflicts (owner_id, created_at DESC, id DESC) WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS calendar_sync_conflicts_open_link_idx ON calendar_sync_conflicts (link_id) WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS calendar_sync_conflicts_event_idx ON calendar_sync_conflicts (event_id);
CREATE INDEX IF NOT EXISTS calendar_sync_conflicts_owner_idx ON calendar_sync_conflicts (owner_id);
CREATE INDEX IF NOT EXISTS calendar_sync_conflicts_link_idx ON calendar_sync_conflicts (link_id) WHERE link_id IS NOT NULL;
