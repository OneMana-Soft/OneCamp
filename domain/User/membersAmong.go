package domain

import (
	"context"

	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// MemberWhere is the one rule for a live member of the workspace, as a
// condition on users: not deactivated, not an external guest and not a bot
// (an app's included). Every read that asks who is a member builds its text
// from it: MembersAmong here, and a handover's people (domain/Departed).
const MemberWhere = `deleted_at IS NULL AND NOT is_external AND NOT is_bot`

// membersAmongQuery is which of $1 are live members (MemberWhere).
const membersAmongQuery = `SELECT id FROM users WHERE id = ANY($1) AND ` + MemberWhere

// MembersAmong is which of ids are live members (MemberWhere): one read for
// all of them. An id that is no one's is simply absent.
func MembersAmong(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	members, err := pgexec.Query(ctx, membersAmongQuery, func(r pgexec.Row) (uuid.UUID, error) {
		var id uuid.UUID
		err := r.Scan(&id)
		return id, err
	}, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range members {
		out[id] = true
	}
	return out, nil
}

// ownAccountsAtQuery is the workspace's own accounts at $1 (lower case): its
// members' rows, live or deactivated. An outsider's external row is not its
// own, and nor is a bot's (bots are external).
const ownAccountsAtQuery = `SELECT id FROM users WHERE LOWER(email_id) = $1 AND NOT is_external`

// OwnAccountsAt is the workspace's own accounts at addr (lower case), live or
// deactivated, in one read on users_email_id_lower_idx. Which of them are
// live members is MembersAmong's to say, never this read's.
func OwnAccountsAt(ctx context.Context, addr string) ([]uuid.UUID, error) {
	return pgexec.Query(ctx, ownAccountsAtQuery, func(r pgexec.Row) (uuid.UUID, error) {
		var id uuid.UUID
		err := r.Scan(&id)
		return id, err
	}, addr)
}
