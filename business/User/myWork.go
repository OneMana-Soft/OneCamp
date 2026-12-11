package business

import (
	"context"
	"time"

	taskKeys "github.com/akashc777/OneCamp/business/TaskKeys"
	followDomain "github.com/akashc777/OneCamp/domain/Follow"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	domain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/models/pgexec"
	cycleModels "github.com/akashc777/OneCamp/models/postgres/Cycle"
	followModels "github.com/akashc777/OneCamp/models/postgres/Follow"
	"github.com/akashc777/OneCamp/models/taskread"
	"github.com/google/uuid"
)

// GetDgraphUserWorkList is My work (linear-33): the caller's tasks in a view
// (assigned, made or following), only those they may read now (in the one
// query), with keys and SLA laid. focus ranks the view's open tasks by what
// to do first (domain/Task SortFocus): it reads them all in one snapshot (one
// Dgraph read for each 5,000, dgraphquery.ReadAllPage; never cut), lays them
// and reads which are in a current cycle in one Postgres round trip, then
// pages in memory. userUUID is the caller's own (the session's or token's
// member), never one a request names. Store calls: 1 Dgraph (a page of
// 5,000) and what LIVE's My Tasks costs in Postgres trips, the follows read
// riding in the task-read decision's (tests/integration
// TestMyWorkFocusStoreCalls).
func GetDgraphUserWorkList(ctx context.Context, view domain.WorkView, userUUID, userDgraphUID, filterQuery, sortQuery string, pageSize, pageIndex int, getAll, focus bool, now time.Time) (*dgraphStruct.DgraphUser, error) {
	// The follows read rides in the round trip the task-read decision makes
	// for the caller anyway (taskread.Planned): Following costs what
	// Assigned and Made cost.
	var (
		followed []string
		follows  *pgexec.Read
	)
	if view == domain.WorkFollowing {
		me, err := uuid.Parse(userUUID)
		if err != nil {
			return nil, err
		}
		follows = followModels.FollowedOfKind(me, followDomain.KindTask, &followed)
	}
	pgexec.Together(ctx, taskread.Planned(ctx), pgexec.Planned{Reads: []*pgexec.Read{follows}})
	if follows != nil && follows.Err != nil {
		helpers.LogErrorWithContext(ctx, "business/GetDgraphUserWorkList Failed to read follows: %+v", follows.Err)
		return nil, follows.Err
	}
	if !focus {
		u, err := domain.GetDgraphUserWorkList(ctx, view, followed, userUUID, userDgraphUID, filterQuery, sortQuery, pageSize, pageIndex, getAll, true)
		if err == nil && u != nil {
			taskKeys.Lay(ctx, u.Tasks...)
		}
		return u, err
	}
	u, err := domain.GetDgraphUserWorkList(ctx, view, followed, userUUID, userDgraphUID, filterQuery, sortQuery, 0, 0, true, true)
	if err != nil || u == nil {
		return u, err
	}
	ids := make([]string, 0, len(u.Tasks))
	for _, t := range u.Tasks {
		if !t.Hidden {
			ids = append(ids, t.Uuid)
		}
	}
	plans := []pgexec.Planned{taskKeys.Planned(ctx, u.Tasks...)}
	var current []string
	var cycles *pgexec.Read
	if len(ids) > 0 {
		cycles = cycleModels.CurrentAmong(ids, now, &current)
		plans = append(plans, pgexec.Planned{Reads: []*pgexec.Read{cycles}})
	}
	pgexec.Together(ctx, plans...)
	if cycles != nil && cycles.Err != nil {
		// The order still goes, without "this cycle".
		helpers.LogErrorWithContext(ctx, "business/GetDgraphUserWorkList Failed to read current cycles: %+v", cycles.Err)
	}
	in := make(map[string]bool, len(current))
	for _, id := range current {
		in[id] = true
	}
	taskDomain.SortFocus(u.Tasks, in)
	u.TaskCount = uint64(len(u.Tasks))
	if !getAll && pageSize > 0 {
		from := min(pageIndex*pageSize, len(u.Tasks))
		u.Tasks = u.Tasks[from:min(from+pageSize, len(u.Tasks))]
	}
	return u, nil
}
