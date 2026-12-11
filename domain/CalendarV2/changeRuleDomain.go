package domain

// EventsWithTheirSeries is a page of events as the calendar's change rule for
// their calls reads them (business/Calendar changeable), in one read however
// many: the events $1, in the trash or not (the rule answers one in the trash
// as not found); the series of each of them that is a live override (an
// override's own id is the instance it is, whose call is its series'; one in
// the trash is not found before its series is asked); and the overrides, live
// or not, of the instances of series $2 that start at $3 (an instance's ref;
// the two lists zipped: an override in the trash is a cancelled instance). The
// primary key finds the first two, events_override_idx the third.
const EventsWithTheirSeries = `SELECT ` + EventColumns + ` FROM events e WHERE e.id IN (
		SELECT unnest($1::uuid[])
		UNION SELECT o.series_id FROM events o WHERE o.id = ANY($1::uuid[]) AND o.series_id IS NOT NULL AND o.deleted_at IS NULL
		UNION SELECT o.id FROM events o JOIN unnest($2::uuid[], $3::timestamptz[]) AS i (series_id, recurrence_id)
			ON o.series_id = i.series_id AND o.recurrence_id = i.recurrence_id)`
