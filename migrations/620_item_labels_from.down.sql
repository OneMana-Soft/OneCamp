ALTER TABLE item_labels DROP CONSTRAINT IF EXISTS item_labels_from_check;
ALTER TABLE item_labels
    DROP COLUMN IF EXISTS "from_uuid",
    DROP COLUMN IF EXISTS "from_kind";
