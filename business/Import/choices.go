package business

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	taskPriority "github.com/akashc777/OneCamp/business/TaskPriority"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	importModels "github.com/akashc777/OneCamp/models/postgres/Import"
)

// Choices are what an admin chose for an import in its plan dialog: its
// options, and the task status and priority each of the source's maps to.
// One left nil is left as it was.
type Choices struct {
	Options          json.RawMessage
	StatusMappings   map[string]string
	PriorityMappings map[string]string
}

// KeepChoices saves an import's choices before it is planned or run, or
// answers a *helpers.Refusal saying which wasn't saved. A target no task can
// have is refused before anything is written (400, choice_refused), and a
// write that failed is ours (503, choice_not_saved: try again). Plan and Run
// answer it and stop (V-1493): they dropped these errors, so a map the store
// refused was lost, the dialog said "Import started", and the run used the
// provider's defaults in place of what was chosen.
func KeepChoices(ctx context.Context, jobId uuid.UUID, c Choices) error {
	if err := offTheScale(c.StatusMappings, "status", isTaskStatus, strings.Join(dgraphStruct.VALID_TASK_STATUSES, ", ")); err != nil {
		return err
	}
	if err := offTheScale(c.PriorityMappings, "priority", taskPriority.IsOrNone, strings.Join(dgraphStruct.VALID_TASK_PRIORITIES, ", ")+" or none"); err != nil {
		return err
	}
	err := keepChoice(ctx, jobId, "this import's options", c.Options != nil,
		func() error { return importModels.UpdateOptions(ctx, jobId, c.Options) })
	if err == nil {
		err = keepChoice(ctx, jobId, "how this import's statuses map", c.StatusMappings != nil,
			func() error { return importModels.SetStatusMappings(ctx, jobId, c.StatusMappings) })
	}
	if err == nil {
		err = keepChoice(ctx, jobId, "how this import's priorities map", c.PriorityMappings != nil,
			func() error { return importModels.SetPriorityMappings(ctx, jobId, c.PriorityMappings) })
	}
	return err
}

// keepChoice writes one of an import's choices (what), when one was given,
// or answers that it wasn't saved (KeepChoices).
func keepChoice(ctx context.Context, jobId uuid.UUID, what string, given bool, write func() error) error {
	if !given {
		return nil
	}
	if err := write(); err != nil {
		helpers.LogErrorWithContext(ctx, "Import.KeepChoices job=%s couldn't save %s: %+v", jobId, what, err)
		return &helpers.Refusal{Code: "choice_not_saved", Status: http.StatusServiceUnavailable,
			Msg: "Couldn't save " + what + ". Try again in a moment."}
	}
	return nil
}

// isTaskStatus is a status a task can have: what a status map may map to.
func isTaskStatus(s string) bool { return slices.Contains(dgraphStruct.VALID_TASK_STATUSES, s) }

// offTheScale refuses a map with a target no task can have (ok), naming it,
// what it was mapped from, and the scale to choose from.
func offTheScale(m map[string]string, what string, ok func(string) bool, scale string) error {
	for _, src := range slices.Sorted(maps.Keys(m)) {
		if tgt := m[src]; !ok(tgt) {
			return &helpers.Refusal{Code: "choice_refused", Status: http.StatusBadRequest,
				Msg: fmt.Sprintf("%q isn't a %s a task can have, so %q can't map to it: choose %s.", tgt, what, src, scale)}
		}
	}
	return nil
}
