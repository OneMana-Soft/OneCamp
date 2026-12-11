package domain

import (
	"context"
	"strings"

	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	softDelete "github.com/akashc777/OneCamp/models/postgres/SoftDelete"
	"github.com/google/uuid"
)

// IsWorkspaceAdmin reports whether a member (by their uuid) is one of the
// workspace's admins now, as far as this call goes: an admin's powers never
// reach a call an API token made (helpers.ActsThroughToken). Unknown, or a
// database that doesn't answer, is no. Calls (who hosts) and boards (who may
// protect an object) ask it. An admin is a live member whose email is in
// admin_users, as everywhere else (GetActiveUserWithAdminFlagByUserUUID):
// GetUserByUUID never reads that, so through it every admin was a no.
func IsWorkspaceAdmin(ctx context.Context, userUUID string) bool {
	if helpers.ActsThroughToken(ctx) {
		return false
	}
	id, err := uuid.Parse(strings.TrimSpace(userUUID))
	if err != nil {
		return false
	}
	u, err := GetActiveUserWithAdminFlagByUserUUID(ctx, id)
	return err == nil && u != nil && u.IsAdmin
}

// ActiveAdminFlags is, of ids, whose accounts are live, each with whether
// they are an admin now (their email in admin_users, as
// GetActiveUserWithAdminFlagByUserUUID reads it), in one read past every
// cache: an id that is no one's, or whose account is gone, is absent. Who
// may open a table's rows is decided for many people at once with it
// (business/DataTable RowReadersOfMany).
func ActiveAdminFlags(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	type flag struct {
		id    uuid.UUID
		admin bool
	}
	flags, err := pgexec.Query(ctx, `SELECT u.id, EXISTS (SELECT 1 FROM admin_users au WHERE au.email_id = u.email_id AND `+softDelete.Live("au")+`)
		FROM users u WHERE u.id = ANY($1) AND u.deleted_at IS NULL`, func(r pgexec.Row) (f flag, err error) {
		err = r.Scan(&f.id, &f.admin)
		return f, err
	}, ids)
	if err != nil {
		return nil, err
	}
	for _, f := range flags {
		out[f.id] = f.admin
	}
	return out, nil
}
