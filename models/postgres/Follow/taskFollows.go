package models

import (
	"context"

	followDomain "github.com/akashc777/OneCamp/domain/Follow"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// FollowedOfKind is the uuids of the things of kind the person follows, as
// one read onto *out for a caller's round trip (pgexec.Together).
func FollowedOfKind(userUUID uuid.UUID, kind string, out *[]string) *pgexec.Read {
	return pgexec.Rows(out, func(r pgexec.Row) (string, error) {
		var id string
		err := r.Scan(&id)
		return id, err
	}, followDomain.FollowedOfKind, userUUID, kind)
}

// FollowIfNone follows the thing for each person in modes, in one statement,
// where they have no row yet. A mode a row may not hold (ValidMode) follows
// nobody.
func FollowIfNone(ctx context.Context, kind, resourceUUID string, modes map[uuid.UUID]string) error {
	users, ms := make([]string, 0, len(modes)), make([]string, 0, len(modes))
	for u, m := range modes {
		if ValidMode(m) {
			users, ms = append(users, u.String()), append(ms, m)
		}
	}
	if len(users) == 0 {
		return nil
	}
	_, err := pgexec.Exec(ctx, followDomain.FollowIfNone, pgexec.Array(users), kind, resourceUUID, pgexec.Array(ms))
	return err
}
