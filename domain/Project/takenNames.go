package Domain

import (
	"context"

	"github.com/akashc777/OneCamp/models/pgexec"
	models "github.com/akashc777/OneCamp/models/postgres/Project"
	"github.com/google/uuid"
)

// TakenProjectNamesQuery is which of these names ($2) a live project in the
// team ($1) has (a deleted project frees its name: (project_name, team_id) is
// unique among live projects, migration 619), in one statement
// (CheckIfProjectExistByProjectNameAndTeamID asks for one).
const TakenProjectNamesQuery = `SELECT DISTINCT project_name FROM projects WHERE team_id = $1 AND project_name = ANY($2) AND deleted_at IS NULL`

// TakenProjectNames is which of these names a live project in the team has,
// in one read (the text here, run by the model).
func TakenProjectNames(ctx context.Context, team uuid.UUID, names []string) (map[string]bool, error) {
	return models.TakenProjectNames(ctx, TakenProjectNamesQuery, team, names)
}

// ProjectName is a project's name as Postgres has it, archived or not: what
// a restore that clashes names (the graph's copy it was handed may not).
func ProjectName(ctx context.Context, project uuid.UUID) (string, error) {
	return pgexec.Scalar[string](ctx, `SELECT project_name FROM projects WHERE id = $1`, project)
}
