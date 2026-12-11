package models

import (
	"context"

	callStateDomain "github.com/akashc777/OneCamp/domain/CallState"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// RecorderStage answers the board on the stage of the call session while it
// goes on in room and a recording of it runs (uuid.Nil while its stage has
// none), and whether there is such a call (callStateDomain.RecorderStageQuery).
func RecorderStage(ctx context.Context, session uuid.UUID, room string) (uuid.UUID, bool, error) {
	return pgexec.QueryOne(ctx, callStateDomain.RecorderStageQuery, func(r pgexec.Row) (uuid.UUID, error) {
		var board uuid.NullUUID
		err := r.Scan(&board)
		return board.UUID, err
	}, session, room)
}
