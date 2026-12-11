package domain

// kindSpanColumns are what an overlap with someone's time off needs of an
// event, in models.KindSpansOf's scan order: its id and kind, its times and
// zone, its rule and exceptions, its series and the instance it replaces, its
// status and its trash time. Never a title or notes.
const kindSpanColumns = `e.id, e.kind, e.start_at, e.end_at, to_char(e.start_date, 'YYYY-MM-DD'), to_char(e.end_date, 'YYYY-MM-DD'), e.tz,
	e.rrule, e.until_at, e.series_id, e.recurrence_id,
	COALESCE(array_to_json(e.exdates), '[]'), COALESCE(array_to_json(e.rdates), '[]'), e.status, e.deleted_at`

// KindSpansOf is a person's ($1) own events of one kind ($7) that could touch
// the window ($2 from, $3 to, $4 from date, $5 to date), by their times and
// rules alone (V-1705: an admin setting someone's time off reads only their
// time off, never a title or notes), for the caller to expand: single events
// and series as liveInWindow finds them, not cancelled, the earliest first, at
// most $6; then those series' overrides that could touch the window, trashed
// and cancelled ones too (they take an instance away), by the instance they
// replace (back as far as the series' own instances last, as overridesFor
// reaches) or by their own times. One read.
const KindSpansOf = `WITH own AS (SELECT e.id, COALESCE(e.end_at - e.start_at, (e.end_date - e.start_date) * interval '1 day') AS lasts
		FROM events e
		WHERE e.created_by = $1 AND e.kind = $7 AND e.status <> 'cancelled' AND ` + liveInWindow + `
		` + byStartCapped + `)
	SELECT ` + kindSpanColumns + ` FROM events e JOIN own ON e.id = own.id
	UNION ALL
	SELECT ` + kindSpanColumns + ` FROM events e JOIN own ON e.series_id = own.id
		WHERE (e.recurrence_id >= $2::timestamptz - own.lasts - interval '2 days' AND e.recurrence_id <= $3::timestamptz + interval '2 days')
		   OR (e.start_at <= $3 AND e.end_at >= $2) OR (e.start_date <= $5::date AND e.end_date >= $4::date)`
