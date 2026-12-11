-- Fixture: a rename is followed, and a drop inside a DO block counts.
ALTER TABLE items RENAME TO things;

ALTER TABLE things ADD COLUMN IF NOT EXISTS colour text, ADD CONSTRAINT things_label_unique UNIQUE (label);

DO $$
BEGIN
    IF to_regclass('gone') IS NOT NULL THEN
        DROP TABLE gone;
    END IF;
END $$;
