package models

import (
	"context"
	"time"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// The tables side of bases (airtable-17): each statement is one of
// domain/DataTable baseTables.go.

// TablesInBase is base's live tables, by name, at most limit.
func TablesInBase(ctx context.Context, base uuid.UUID, limit int) ([]*DataTable, error) {
	return pgexec.Query(ctx, tableDomain.TablesInBaseSQL(tableColumns),
		func(r pgexec.Row) (*DataTable, error) { return scanTable(r) }, base, limit)
}

// TableCountOpenTo is how many of base's live tables open to user (every one
// for an admin), in a base that opens to them.
func TableCountOpenTo(ctx context.Context, base, user uuid.UUID, admin bool) (int, error) {
	n, _, err := pgexec.QueryOne(ctx, tableDomain.TableCountOpenToSQL, func(r pgexec.Row) (int, error) {
		var n int
		return n, r.Scan(&n)
	}, base, user, admin)
	return n, err
}

// Snapshot is a base snapshot as a reader sees it: Tables counts the
// versions it named among the tables they open.
type Snapshot struct {
	Id        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	At        time.Time `json:"at"`
	CreatedBy uuid.UUID `json:"created_by"`
	Tables    int       `json:"tables"`
}

// Snapshots is the base snapshots among tables' versions, newest first, at
// most limit.
func Snapshots(ctx context.Context, tables []uuid.UUID, limit int) ([]*Snapshot, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	return pgexec.Query(ctx, tableDomain.SnapshotsSQL, func(r pgexec.Row) (*Snapshot, error) {
		s := &Snapshot{}
		return s, r.Scan(&s.Id, &s.Name, &s.At, &s.CreatedBy, &s.Tables)
	}, pq.Array(tables), limit)
}

// SnapshotVersion is one table a snapshot named, and its time.
type SnapshotVersion struct {
	TableId uuid.UUID
	At      time.Time
	Name    string
}

// SnapshotVersions is snapshot's live versions, at most limit.
func SnapshotVersions(ctx context.Context, snapshot uuid.UUID, limit int) ([]SnapshotVersion, error) {
	return pgexec.Query(ctx, tableDomain.SnapshotVersionsSQL, func(r pgexec.Row) (SnapshotVersion, error) {
		var v SnapshotVersion
		return v, r.Scan(&v.TableId, &v.At, &v.Name)
	}, snapshot, limit)
}

// ViewsOfTables is the live views of tables that reader sees, by table, each
// table's in ListViews' order, at most limit in all, in one read.
func ViewsOfTables(ctx context.Context, tables []uuid.UUID, reader uuid.UUID, limit int) (map[uuid.UUID][]*View, error) {
	out := map[uuid.UUID][]*View{}
	if len(tables) == 0 {
		return out, nil
	}
	views, err := pgexec.Query(ctx, tableDomain.ViewsOfTablesSQL(viewColumns),
		func(r pgexec.Row) (*View, error) { return scanView(r) }, pq.Array(tables), reader, limit)
	for _, v := range views {
		out[v.TableId] = append(out[v.TableId], v)
	}
	return out, err
}
