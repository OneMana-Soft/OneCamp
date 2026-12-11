package business

import (
	"context"

	taskStatusBusiness "github.com/akashc777/OneCamp/business/TaskStatus"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// moveSeams are where MoveTask changes a task's status and its place: seams
// for tests.
var moveSeams = struct {
	setStatus func(ctx context.Context, taskUUID uuid.UUID, next taskStatusBusiness.Resolved, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) error
	reorder   func(ctx context.Context, projectUUID string, moved []*dgraphStruct.DgraphTask, beforeUUID, afterUUID string) error
}{setStatus: setStatus, reorder: Reorder}

// MoveTask puts a task where it was dropped on a board: into status (a
// built-in key or one of the project's custom statuses), between
// the cards named beforeUUID (above it) and afterUUID (below it); either may be
// empty at the ends of a column. A change of status goes through
// UpdateTaskStatusByTaskUUID, so activity, search, GitHub sync and webhooks see
// it as they always have. The position is kept in the project's one order
// (Reorder) when place says the person may set it: a place is a change of the
// task (NeedEditTask). One who may set only its status (QA) moves the card into
// its column and it keeps its rank, so two drops never reorder a column that
// a direct reorder refuses them.
func MoveTask(ctx context.Context, taskUUID uuid.UUID, status string, beforeUUID, afterUUID string, place bool, dgraphTaskInfo *dgraphStruct.DgraphTask, userInfo *dgraphStruct.DgraphUser) error {
	projectUUID := ""
	if dgraphTaskInfo.Project != nil {
		projectUUID = dgraphTaskInfo.Project.Uuid
	}
	// An unknown column is refused before anything moves.
	next, err := taskStatusBusiness.Resolve(ctx, projectUUID, status)
	if err != nil {
		return err
	}
	// The drag's changes, its status and its place, are logged once, together.
	ctx, logChanges := holdChanges(ctx)
	defer logChanges()
	// Does nothing when the card stayed in its column.
	if err := moveSeams.setStatus(ctx, taskUUID, next, dgraphTaskInfo, userInfo); err != nil {
		return err
	}
	if !place {
		return nil
	}
	// Its place is in the project's one order, which every view shares.
	if err := moveSeams.reorder(ctx, projectUUID, []*dgraphStruct.DgraphTask{{Uuid: taskUUID.String()}}, beforeUUID, afterUUID); err != nil {
		helpers.LogErrorWithContext(ctx, "business/MoveTask failed to place the task err: %+v", err)
		return err
	}
	return nil
}
