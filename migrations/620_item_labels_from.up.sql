-- A label a copy took from the item it was copied from remembers that item:
-- lowering or taking off the copy's label asks the right to lower the
-- source's (business/Label Put and Inherit). Both or neither; no foreign key,
-- as item_uuid has none (items live in the graph). The check is NOT VALID: the
-- columns are new, so every row already there holds it (both NULL), and
-- item_labels isn't scanned under its lock; every row written from now on is
-- checked.
ALTER TABLE item_labels
    ADD COLUMN IF NOT EXISTS "from_kind" varchar(20),
    ADD COLUMN IF NOT EXISTS "from_uuid" uuid;

ALTER TABLE item_labels DROP CONSTRAINT IF EXISTS item_labels_from_check;
ALTER TABLE item_labels
    ADD CONSTRAINT item_labels_from_check CHECK ((from_kind IS NULL) = (from_uuid IS NULL)) NOT VALID;
