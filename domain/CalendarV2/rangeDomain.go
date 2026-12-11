package domain

// MovedInto is a series with a live instance moved by hand into the window
// over the same parameters as Overlaps: past the series' end or before its
// start, where the series itself doesn't reach.
const MovedInto = `(e.rrule <> '' AND EXISTS (SELECT 1 FROM events o
	WHERE o.series_id = e.id AND o.deleted_at IS NULL AND o.status <> 'cancelled'
	  AND ((o.start_at <= $3 AND o.end_at >= $2) OR (o.start_date <= $5::date AND o.end_date >= $4::date))))`

// Overlaps is the window test of RangeOf and AwayOf over $2 (from), $3 (to),
// $4 (from date) and $5 (to date), with the bounds counted in, as the graph
// read it replaces counted them (le(start, to) AND ge(end, from)): a moment's
// read (from = to) finds what is on at that moment. A series reaches the
// window when it starts by its end (an all-day one by its last date) and
// either never ends or its last start is no earlier than the window's start
// less its longest instance and a day.
const Overlaps = `(
	(e.rrule = '' AND ((e.start_at <= $3 AND e.end_at >= $2) OR (e.start_date <= $5::date AND e.end_date >= $4::date)))
	OR (e.rrule <> '' AND (e.start_at <= $3 OR e.start_date <= $5::date)
	    AND (e.until_at IS NULL OR e.until_at >= $2 - (COALESCE(e.end_at - e.start_at, (e.end_date - e.start_date) * interval '1 day') + interval '1 day')))
)`

// liveInWindow is an event not in the trash, not an instance, that could
// touch the window: a single event overlapping it, or a series that reaches
// it or has an instance moved into it.
const liveInWindow = `e.deleted_at IS NULL AND e.series_id IS NULL AND (` + Overlaps + ` OR ` + MovedInto + `)`

// byStartCapped is the range reads' order and cap ($6 rows).
const byStartCapped = `ORDER BY COALESCE(e.start_at, (e.start_date::timestamp AT TIME ZONE 'UTC')), e.id
		LIMIT $6`

// RangeOnCalendars is what is on the calendars $1 that could touch the
// window: at most $6 rows among them all, by start.
const RangeOnCalendars = `SELECT ` + EventColumns + ` FROM events e
		WHERE e.calendar_id = ANY($1::uuid[]) AND ` + liveInWindow + `
		` + byStartCapped

// RangeOnEachCalendar is RangeOnCalendars capped on each calendar instead:
// at most $6 rows on each, by start, so what a calendar holds read with
// others is what it holds read alone (a CalDAV home's ctags and each
// calendar's own). One read however many calendars.
const RangeOnEachCalendar = `SELECT ` + EventColumns + ` FROM unnest($1::uuid[]) AS c(id)
	CROSS JOIN LATERAL (SELECT e.* FROM events e
		WHERE e.calendar_id = c.id AND ` + liveInWindow + `
		` + byStartCapped + `) e`

// DeletedOnCalendarSince is what was put in the trash on calendar $1 after
// $2, oldest first, at most $3 rows: events, never instances. A CalDAV
// sync's tombstones (gcal-8 H5b).
const DeletedOnCalendarSince = `SELECT ` + EventColumns + ` FROM events e
		WHERE e.calendar_id = $1 AND e.series_id IS NULL AND e.deleted_at > $2
		ORDER BY e.deleted_at, e.id
		LIMIT $3`

// SetDeleted moves event $1 into the trash ($2 its time, $3 by whom) or,
// with $2 and $3 null, back out of it, at $4, adding one to its sequence
// when it is still $5 (any when null); it returns the new sequence. A
// series takes its instances along in the same statement: into the trash
// those that are live, and back out only those that went with it (its own
// deleted_at). An instance deleted on its own before stays in the trash.
// A restored event whose CalDAV name a live event on its calendar holds
// again (an app's undo stores it anew there) gives the name up in the same
// write: it is then served at its id (612 keeps one live row per name). The
// check runs only for a named row, and repeats 612's bound so it reads that
// index, not the calendar.
const SetDeleted = `WITH was AS (SELECT deleted_at FROM events WHERE id = $1),
	e AS (UPDATE events SET deleted_at = $2, deleted_by = $3, updated_at = $4, sequence = sequence + 1,
		dav_name = CASE WHEN $2::timestamptz IS NULL AND events.dav_name IS NOT NULL AND EXISTS (SELECT 1 FROM events l
			WHERE l.calendar_id = events.calendar_id AND l.dav_name = events.dav_name AND octet_length(l.dav_name) <= 255
			  AND l.deleted_at IS NULL AND l.id <> events.id) THEN NULL ELSE dav_name END
		WHERE id = $1 AND ($5::int IS NULL OR sequence = $5) RETURNING sequence),
	o AS (UPDATE events SET deleted_at = $2, deleted_by = $3, updated_at = $4
		WHERE series_id = $1 AND EXISTS (SELECT 1 FROM e)
		  AND deleted_at IS NOT DISTINCT FROM (SELECT deleted_at FROM was))
	SELECT sequence FROM e`
