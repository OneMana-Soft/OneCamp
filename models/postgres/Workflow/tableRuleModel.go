package models

// A table's rules and their runs (#83, migration 643): domain/Workflow
// tableRules.go's statements, run here.

import (
	"context"
	"time"

	workflowDomain "github.com/akashc777/OneCamp/domain/Workflow"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// MaxRulesPerTable bounds a table's rules, as MaxRulesPerProject a
// project's: every row event fans out to each of them.
const MaxRulesPerTable = 50

// ListByTable is a table's live rules, oldest first.
func ListByTable(ctx context.Context, tableID uuid.UUID) ([]*Workflow, error) {
	return pgexec.Query(ctx, workflowDomain.ListTableRules, func(r pgexec.Row) (*Workflow, error) {
		return scanWorkflow(r)
	}, tableID)
}

// CountByTable is how many live rules a table keeps.
func CountByTable(ctx context.Context, tableID uuid.UUID) (int, error) {
	return pgexec.Scalar[int](ctx, workflowDomain.CountTableRules, tableID)
}

// ListTableRuns is a table's runs (one rule's when workflowID is set), newest
// first, before a time (nil for the newest), at most limit (1 to 100, else
// 50).
func ListTableRuns(ctx context.Context, tableID uuid.UUID, workflowID *uuid.UUID, before *time.Time, limit int) ([]*Run, error) {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	out, err := pgexec.Query(ctx, workflowDomain.ListTableRuns, func(r pgexec.Row) (*Run, error) {
		return scanRun(r)
	}, tableID, before, limit, workflowID)
	if out == nil {
		out = []*Run{}
	}
	return out, err
}

// TickFields is which of these tables' live fields are checkboxes, by id.
func TickFields(ctx context.Context, tables []uuid.UUID) (map[string]bool, error) {
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.String()
	}
	found, err := pgexec.Query(ctx, workflowDomain.TickFields, pgexec.Text, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(found))
	for _, id := range found {
		out[id] = true
	}
	return out, nil
}
