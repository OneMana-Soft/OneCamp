// Package domain holds the guest invites' query text; models/postgres/Guest
// runs it.
package domain

// InsertInvite is the query that writes an invite: a guest grant ($1 id, $2
// token hash, $3 resource type, $4 resource id, $5 role, $6 its maker, $7 its
// end, $8 its password's hash or NULL) for one address ($9, trimmed and in
// lower case), unless that resource already holds a live invite for that
// address. live is the one predicate of a live grant (models/postgres/Guest
// liveSQL) with the workspace's link cap as $10. One statement: the check and
// the write are one, and a refused invite writes nothing. The resource's own
// index (idx_guest_grants_resource) finds its grants; the address is compared
// among them, never indexed.
func InsertInvite(live string) string {
	return `INSERT INTO guest_grants (id, token_hash, resource_type, resource_id, capability, created_by, expires_at, password_hash, invitee_email)
	SELECT $1::uuid, $2::bytea, $3::varchar, $4::varchar, $5::varchar, $6::uuid, $7::timestamptz, $8::text, $9::text
	WHERE NOT EXISTS (SELECT 1 FROM guest_grants
		WHERE resource_type = $3::varchar AND resource_id = $4::varchar AND invitee_email = $9::text AND ` + live + `)`
}
