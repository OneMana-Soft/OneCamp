-- Fixture: a table missing from the registry, whose columns (text, by) are
-- predicates of Dgraph's Comment (comment_text, comment_by).
CREATE TABLE comments2 (id uuid PRIMARY KEY, text text NOT NULL, by text NOT NULL);
