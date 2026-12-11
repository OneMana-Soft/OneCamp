// Package models runs the claims that keep a DM's answer for someone away to
// one line per span of time off (domain/AwayReply holds their text).
package models

import (
	"context"
	"time"

	awayReplyDomain "github.com/akashc777/OneCamp/domain/AwayReply"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// Claim is whether this send is the first to answer for person in the DM
// groupingID during the time off that ends at until: true for exactly one of
// any number of sends, at once or after (a unique key, not a read then a
// write).
func Claim(ctx context.Context, person uuid.UUID, groupingID string, until time.Time) (bool, error) {
	got, err := pgexec.Query(ctx, awayReplyDomain.Claim,
		func(r pgexec.Row) (n int, err error) { return n, r.Scan(&n) }, person, groupingID, until.UTC())
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/AwayReply Claim %s in %s: %+v", person, groupingID, err)
		return false, err
	}
	return len(got) == 1, nil
}
