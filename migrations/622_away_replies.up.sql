-- A DM's answer for someone away (calendar basecamp-37 B): when a teammate
-- writes to a person whose time off runs now, the server writes one system
-- line into that DM, "<first name> is away until <day>", once per DM per span
-- of time off. The claim on (person, DM, the span's end) is what makes it
-- once: INSERT ... ON CONFLICT DO NOTHING RETURNING 1 (domain/AwayReply), so
-- two sends at once insert one row and write one line. A new span ends at
-- another instant: a new row, a new line. Rows are never deleted.
CREATE TABLE IF NOT EXISTS away_replies (
    person_id   uuid        NOT NULL REFERENCES users(id),
    grouping_id text        NOT NULL,
    away_until  timestamptz NOT NULL,
    written_at  timestamptz NOT NULL DEFAULT NOW(),
    PRIMARY KEY (person_id, grouping_id, away_until)
);
