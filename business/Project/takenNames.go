package business

import (
	"context"

	domain "github.com/akashc777/OneCamp/domain/Project"
	"github.com/google/uuid"
)

// TakenProjectNames is which of these names a live project in the team has
// (a deleted project frees its name), in one read.
func TakenProjectNames(ctx context.Context, team uuid.UUID, names []string) (map[string]bool, error) {
	return domain.TakenProjectNames(ctx, team, names)
}
