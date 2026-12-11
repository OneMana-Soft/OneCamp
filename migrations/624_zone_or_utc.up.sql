-- basecamp-37 A: a whole-day day off runs on its days in its own zone, and a
-- zone Postgres can't read is read as UTC (as business/Calendar spanOf reads
-- one Go can't load), so one bad row never fails the push gate for everyone.
-- Asking pg_timezone_names whether it knows a zone reads every zone file
-- (about 40 ms a query on Postgres 12); this asks the zone code itself, which
-- caches what it loads, and only for the rows a query hands it. Every zone a
-- row is written with is one Go loads (business/Calendar loadZone): never an
-- abbreviation nor a POSIX rule.
CREATE OR REPLACE FUNCTION zone_or_utc(zone text) RETURNS text
    LANGUAGE plpgsql STABLE AS $$
BEGIN
    PERFORM now() AT TIME ZONE zone;
    RETURN zone;
EXCEPTION WHEN invalid_parameter_value THEN
    RETURN 'UTC';
END
$$;
