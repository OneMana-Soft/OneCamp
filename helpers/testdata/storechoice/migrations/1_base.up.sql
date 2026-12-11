-- Fixture for storeChoiceGuard_test.go: below storeChoiceFrom, so no header.
CREATE TABLE IF NOT EXISTS notes (
    id uuid PRIMARY KEY,
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT notes_body_unique UNIQUE (body)
);

CREATE TABLE items (id uuid PRIMARY KEY, label text);

CREATE TABLE gone (id int);

-- Named like a Dgraph type (Comment): registered J with no reason.
CREATE TABLE post_comments (id uuid PRIMARY KEY, body text);

CREATE TABLE ledgers (id uuid PRIMARY KEY, amount numeric(12, 2));
