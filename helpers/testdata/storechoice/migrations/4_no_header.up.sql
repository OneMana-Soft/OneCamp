-- Fixture: the first migration from storeChoiceFrom (4 here), with no
-- store-choice line.
ALTER TABLE notes ADD COLUMN pinned boolean NOT NULL DEFAULT false;
