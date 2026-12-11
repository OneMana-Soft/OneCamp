// Package domain holds the query text over access_grant_expiry that
// models/postgres/Access runs through models/pgexec.
package domain

// SetExpiries records when many grants of one resource end, one row per
// principal, in one statement: $1 resource kind, $2 resource uuid, $3
// principal kind, $4 the principals' uuids, $5 their levels and $6 their
// ends (each one row of the three arrays), $7 who set them (or NULL). An end
// already there is replaced, as SetExpiry's is. The principals must be
// distinct (an upsert may touch a row once).
const SetExpiries = `INSERT INTO access_grant_expiry (resource_kind, resource_uuid, principal_kind, principal_uuid, level, expires_at, created_by)
	SELECT $1::varchar, $2::uuid, $3::varchar, t.principal_uuid, t.level, t.expires_at, $7::uuid
	FROM unnest($4::uuid[], $5::varchar[], $6::timestamptz[]) AS t(principal_uuid, level, expires_at)
	ON CONFLICT (resource_kind, resource_uuid, principal_kind, principal_uuid)
	DO UPDATE SET level = EXCLUDED.level, expires_at = EXCLUDED.expires_at, created_by = EXCLUDED.created_by`
