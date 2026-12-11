package domain

// ListKind is which of a resource's live grants a list reads.
type ListKind int

const (
	// AllGrants is every live grant: its share links and its guest invites.
	AllGrants ListKind = iota
	// ShareLinks is the grants for no one in particular (no invitee): what
	// GET /guest/links with no kind has always meant. The LIVE web's board
	// card turns "Anyone with the link" off by revoking every row of it, so
	// it never carries an invite.
	ShareLinks
	// GuestInvites is the grants for one address each (an invitee).
	GuestInvites
)

// ListForResource is the query of one resource's live grants of kind ($1
// type, $2 id), newest first, at most 100: columns are the grant's, live the
// one predicate of a live grant (models/postgres/Guest liveSQL) with the
// workspace's link cap as $3. The resource's own index
// (idx_guest_grants_resource) finds its grants; the kind is compared among
// them.
func ListForResource(columns, live string, kind ListKind) string {
	q := `SELECT ` + columns + ` FROM guest_grants
		WHERE resource_type = $1 AND resource_id = $2 AND ` + live
	switch kind {
	case ShareLinks:
		q += ` AND invitee_email IS NULL`
	case GuestInvites:
		q += ` AND invitee_email IS NOT NULL`
	}
	return q + `
		ORDER BY created_at DESC LIMIT 100`
}
