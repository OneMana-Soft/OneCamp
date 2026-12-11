package models

import (
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"

	domain "github.com/akashc777/OneCamp/domain/Milestone"
)

// Named is a milestone as a task list shows it on a row: what it is called,
// and which, for grouping a list by milestone (linear-30).
type Named struct {
	Id   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// OfTasksRead is the read, for pgexec.Together beside a list's other reads,
// of the live milestone each of tasks is in, and its answer by task once it
// has run.
func OfTasksRead(tasks []uuid.UUID) (*pgexec.Read, func() (map[uuid.UUID]Named, error)) {
	type row struct {
		task uuid.UUID
		m    Named
	}
	var rows []row
	read := pgexec.Rows(&rows, func(r pgexec.Row) (row, error) {
		var out row
		err := r.Scan(&out.task, &out.m.Id, &out.m.Name)
		return out, err
	}, domain.OfTasks, pq.Array(tasks))
	return read, func() (map[uuid.UUID]Named, error) {
		if read.Err != nil {
			return nil, read.Err
		}
		out := make(map[uuid.UUID]Named, len(rows))
		for _, r := range rows {
			out[r.task] = r.m
		}
		return out, nil
	}
}
