package domain

// DAVNamed is the live events (series and single ones) on calendar $1 a
// CalDAV app names: by the name it gave them ($2, dav_name), by their id
// ($3) when they have no such name, or by their iCalendar UID ($4, as
// stored: an import's may carry a ~calendar suffix). One read, however
// many names (gcal-8 H6). The name arm repeats the bound 612's partial
// index carries (ValidName keeps every name within it), so the planner may
// read that index.
const DAVNamed = `SELECT ` + EventColumns + ` FROM events e
	WHERE e.calendar_id = $1 AND e.series_id IS NULL AND e.deleted_at IS NULL
	AND ((e.dav_name = ANY($2::text[]) AND octet_length(e.dav_name) <= 255) OR (e.dav_name IS NULL AND e.id = ANY($3::uuid[])) OR e.ical_uid = ANY($4::text[]))`
