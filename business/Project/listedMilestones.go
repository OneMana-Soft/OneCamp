package business

import (
	"context"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/pgexec"
	milestoneModel "github.com/akashc777/OneCamp/models/postgres/Milestone"
	"github.com/google/uuid"
)

// milestonesPlanned lays on a list's tasks the milestone each is in, read
// beside the list's other Postgres reads (layListed): one query by the
// tasks' ids, so a list grouped by milestone (linear-30) needs no read a row.
// A failure is logged and the list still goes, without milestones.
func milestonesPlanned(ctx context.Context, tasks []*dgraphStruct.DgraphTask) pgexec.Planned {
	ids := make([]uuid.UUID, 0, len(tasks))
	for _, t := range tasks {
		if id, err := uuid.Parse(t.Uuid); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return pgexec.Planned{}
	}
	read, of := milestoneModel.OfTasksRead(ids)
	return pgexec.Planned{Reads: []*pgexec.Read{read}, Then: func() {
		byTask, err := of()
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/milestonesPlanned couldn't read %d tasks' milestones err: %+v", len(ids), err)
			return
		}
		for _, t := range tasks {
			id, _ := uuid.Parse(t.Uuid)
			if m, ok := byTask[id]; ok {
				t.Milestone = &dgraphStruct.TaskMilestone{Id: m.Id.String(), Name: m.Name}
			}
		}
	}}
}
