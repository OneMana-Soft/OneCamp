-- store-choice: a workspace's own emoji is a workspace asset (a name, its aliases and a stored picture), not a relation between graph entities; reactions keep naming an emoji by its id in Dgraph as before (reaction_emoji_id), and nothing in the graph points at a custom_emoji row; class J beside message_pins and message_drafts | dgraph-checked: Reaction, reaction_emoji_id, user_emoji_statuses, UserStatusEmoji, emoji (no type or predicate holds a workspace emoji or its picture)
-- Custom emoji (chat B25b, PROGRAM.md D-M8): a workspace's own emoji, added by
-- its members (or only its admins, policy chat.custom_emoji_admins_only), drawn
-- from a picture kept as an attachment (source "emoji", which no file route
-- serves: GET /emoji/{name}/picture does). A name, and each alias, belongs to
-- one live emoji at a time (business/Emoji checks names against aliases under
-- one lock; the index holds the names). A deleted one keeps its row, so a
-- message's :name: stays text and its reactions say it by name.
CREATE TABLE IF NOT EXISTS custom_emoji (
    id            uuid        PRIMARY KEY,
    name          varchar(64) NOT NULL,
    aliases       text[]      NOT NULL DEFAULT '{}',
    attachment_id uuid        NOT NULL,
    created_by    uuid        NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT NOW(),
    deleted_at    timestamptz,
    CONSTRAINT custom_emoji_name_shape CHECK (name ~ '^[a-z0-9][a-z0-9_+-]{0,63}$'),
    CONSTRAINT custom_emoji_aliases_bounded CHECK (cardinality(aliases) <= 10)
);

-- One live emoji by each name; the list reads the live ones in name order.
CREATE UNIQUE INDEX IF NOT EXISTS uq_custom_emoji_live_name ON custom_emoji (name) WHERE deleted_at IS NULL;
-- Who has a name as an alias (an add's check, a reaction or a picture by alias).
CREATE INDEX IF NOT EXISTS idx_custom_emoji_live_aliases ON custom_emoji USING gin (aliases) WHERE deleted_at IS NULL;
