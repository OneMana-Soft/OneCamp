-- Migration 639 (airtable-16, V-521): a view's find through an index.
--
-- A find (business/RowQuery searchSQL, the find box of a view) keeps a row
-- when each of its words is in some cell, ignoring case. It read every row's
-- cells (jsonb_each_text) on every first window: 644 to 802 ms at 100,000
-- rows. data_table_row_text is a row's cells as one text, lower case, each
-- cell on a line of its own: a word has no whitespace in it, so a word is in
-- that text exactly when it is in some cell, and the find means what it
-- meant. A trigram index on it (pg_trgm) answers LIKE '%word%' for words of
-- three letters or more; shorter words read the rows as before.
--
-- This file makes the function and pg_trgm; the index is migration 641's,
-- built CONCURRENTLY in a file of its own, so the rows' writes go on while
-- it is built over a big table.
--
-- CREATE EXTENSION on Postgres 12 needs a superuser (trusted extensions came
-- in 13); the installs' compose files make DB_USER the image's superuser, as
-- the migrations' uuid-ossp and pgcrypto already need, and pg_trgm is
-- contrib, as they are. A database whose migrating role isn't a superuser
-- needs its superuser to run CREATE EXTENSION pg_trgm in it first, as for
-- those two: then this line finds it made. Where the index is missing all
-- the same (its build failed and left it invalid), the find reads the rows
-- as before, and the server says why once at start (business/RowQuery
-- find.go).

-- store-choice: data_table_rows is Postgres, a data table's rows queried, sorted and summed by SQL (STORE-OWNERSHIP.md: data_table_rows, class J); a find reads those rows, and data_table_row_text is a function of one row's cells: no table, no column, no copy | dgraph-checked: connectDgraphDB.go types and predicates for DataTable, data_table, table_row, row, cell, find, search: no type for tables or rows (a row's page is a Doc whose doc_host_kind/doc_host_uuid name the row by id, docs D-18; untouched)

-- It never fails: the index works it out on every row's write, so a row
-- whose cells aren't an object (none should be) is an empty text, never an
-- error that would refuse the write or this migration.
CREATE OR REPLACE FUNCTION data_table_row_text(cells jsonb) RETURNS text
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$ SELECT CASE WHEN jsonb_typeof(cells) = 'object'
    THEN (SELECT lower(coalesce(string_agg(value, E'\n'), '')) FROM jsonb_each_text(cells))
    ELSE '' END $$;

CREATE EXTENSION IF NOT EXISTS pg_trgm;
