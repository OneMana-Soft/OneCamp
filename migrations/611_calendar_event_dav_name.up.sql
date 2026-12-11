-- CalDAV write (gcal-8 H6): the name a calendar app gave an event it made
-- (its href, less ".ics"), served back exactly. NULL for events made
-- anywhere else, whose name is their id; nothing is back-filled.
-- varchar(255) bounds it (CalDAV.ValidName: at most 255 bytes) with no scan
-- of the table, as a CHECK added to it would make. Its unique index is 612,
-- built concurrently in a file of its own.
ALTER TABLE events ADD COLUMN IF NOT EXISTS dav_name varchar(255) NULL;
