package Domain

import (
	"context"

	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// TeamName is a team's name as Postgres has it, archived or not: what a
// restore that clashes names (the graph's copy it was handed may not).
func TeamName(ctx context.Context, team uuid.UUID) (string, error) {
	return pgexec.Scalar[string](ctx, `SELECT team_name FROM teams WHERE id = $1`, team)
}
