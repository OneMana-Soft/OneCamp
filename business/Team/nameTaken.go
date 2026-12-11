package business

import (
	"context"
	"fmt"

	domain "github.com/akashc777/OneCamp/domain/Team"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/google/uuid"
)

// teamNameKey is the index that keeps a team's name unique among live teams
// (migration 619): a deleted team frees its name.
const teamNameKey = "uq_teams_name_live"

// TeamNameTaken is the one answer to a team name another live team already
// has, for create (the controller's pre-check too), rename and restore
// (restoring: the namesake came after this one was deleted, so it says what
// to do). cause is the duplicate Postgres refused, if that found it.
func TeamNameTaken(name string, restoring bool, cause error) error {
	msg := fmt.Sprintf(`A team named "%s" already exists.`, name)
	if restoring {
		msg += " Rename that one, then restore this one."
	}
	return helpers.NameTaken(name, msg, cause)
}

// nameTaken is TeamNameTaken for a create or rename Postgres refused as a
// duplicate team name; any other error is returned as it is.
func nameTaken(err error, name string) error {
	if !helpers.IsUniqueViolationOn(err, teamNameKey) {
		return err
	}
	return TeamNameTaken(name, false, err)
}

// restoreNameTaken is nameTaken for a restore of the team: the name is its
// own, read from Postgres only when it clashed.
func restoreNameTaken(ctx context.Context, err error, team uuid.UUID) error {
	if !helpers.IsUniqueViolationOn(err, teamNameKey) {
		return err
	}
	name, nerr := domain.TeamName(ctx, team)
	if nerr != nil {
		helpers.LogErrorWithContext(ctx, "business/restoreNameTaken couldn't read team %s's name: %+v", team, nerr)
	}
	return TeamNameTaken(name, true, err)
}
