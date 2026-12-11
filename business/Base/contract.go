// Package business (Base) is where tables live (design/tables-vs-airtable/
// PROGRAM.md §4.2 #67 and D-TB-2; airtable-17 builds it, migration 644): a
// base holds related tables, has an owner and an audience, and is what
// snapshots, duplicates, templates and imports work on.
//
// Every table is in a base: the workspace's "Tables" base (DefaultBase) holds
// every table made before bases and every one made without naming a base. Who
// opens, adds to and changes a base is business/TableAccess base.go; a table
// opens only when its base does and its own rule does (business/DataTable
// canView), so neither is a back door into the other.
package business

import (
	"context"

	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// DefaultBase is the workspace's "Tables" base: migration 644 makes it with
// this id, which BaseOf answered for every table before bases existed.
var DefaultBase = tableAccess.DefaultBase

// Finder says which base a table is in.
type Finder interface {
	BaseOf(ctx context.Context, table uuid.UUID) (uuid.UUID, error)
}

// Bases is the finder everything asks.
var Bases Finder = storedBases{}

// storedBases reads a live table's base_id; uuid.Nil for a table that isn't
// there.
type storedBases struct{}

func (storedBases) BaseOf(ctx context.Context, table uuid.UUID) (uuid.UUID, error) {
	t, err := tableModel.GetTableByID(ctx, table)
	if err != nil || t == nil {
		return uuid.Nil, err
	}
	return t.BaseID, nil
}

// SweepSyncRun is the sweep B9 registers to run tables' one-way syncs.
const SweepSyncRun = "tables.sync.run"
