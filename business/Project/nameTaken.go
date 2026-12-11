package business

import (
	"context"
	"fmt"

	domain "github.com/akashc777/OneCamp/domain/Project"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// projectNameKey is the index that keeps a project's name unique in its team
// among live projects (migration 619): a deleted project frees its name.
const projectNameKey = "uq_projects_team_name_live"

// nameTaken is the one answer to a project name another live project in the
// team already has, for create, rename and restore (restoring: the namesake
// came after this one was deleted, so it says what to do). Any other error is
// returned as it is.
func nameTaken(err error, name string, restoring bool) error {
	if !helpers.IsUniqueViolationOn(err, projectNameKey) {
		return err
	}
	msg := fmt.Sprintf(`This team already has a project named "%s".`, name)
	if restoring {
		msg += " Rename that one, then restore this one."
	}
	return helpers.NameTaken(name, msg, err)
}

// restoreNameTaken is nameTaken for a restore of the project: the name is
// its own, read from Postgres only when it clashed.
func restoreNameTaken(ctx context.Context, err error, project uuid.UUID) error {
	if !helpers.IsUniqueViolationOn(err, projectNameKey) {
		return err
	}
	name, nerr := domain.ProjectName(ctx, project)
	if nerr != nil {
		helpers.LogErrorWithContext(ctx, "business/restoreNameTaken couldn't read project %s's name: %+v", project, nerr)
	}
	return nameTaken(err, name, true)
}
