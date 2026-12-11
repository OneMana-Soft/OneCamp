package business

import (
	"context"
	"time"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// Base snapshots (B15, airtable-17): a snapshot is a named version on each
// table of the base its taker edits, all at one time and grouped by one id
// (data_table_versions.snapshot_id). Nothing is copied: the row ledger keeps
// every point already, so a snapshot costs one row per table, within each
// table's cap of named versions (1,000 live, 5,000 in all). A restore puts
// each table back to the snapshot's time through PutBackTable, under that
// route's own rule: only tables the restorer manages, so it never brings back
// what they could not read. Each table's put back is one undoable operation.
//
// WHO: taking one, whoever may add tables to the base (its owner, admins, a
// workspace base's members at edit), naming only tables whose rows they edit;
// seeing them, whoever opens the base, each snapshot listed only when it named
// a table they open and counted by those; restoring, whoever opens the base,
// table by table as they manage it, the rest left as they are and counted,
// never named.

// maxSnapshotsListed is the newest snapshots a base's list answers.
const maxSnapshotsListed = 100

var (
	errNothingToSnapshot = refused("There's no table in this base you edit, so there's nothing to snapshot")
	errSnapshotGone      = refused("That snapshot isn't there")
)

// SnapshotInput names a snapshot.
type SnapshotInput struct {
	Name string `json:"name"`
}

// Snapshot is a base snapshot as its reader sees it: who took it, and how
// many of the tables they open it named.
type Snapshot struct {
	*tableModel.Snapshot
	ByName string `json:"by_name,omitempty"`
}

// Taken is a snapshot just taken: the tables it named, and those of the base
// the taker opens but doesn't edit, left out.
type Taken struct {
	Snapshot
	Skipped int `json:"skipped"`
}

// TakeSnapshot names a version of every table of base id that actor edits,
// at one time.
func TakeSnapshot(ctx context.Context, id uuid.UUID, in SnapshotInput, actor tableBusiness.Actor) (*Taken, error) {
	b, err := opened(ctx, id, actor)
	if err != nil {
		return nil, err
	}
	if !tableAccess.BaseAdds(tableBusiness.AudienceOf(b), tableBusiness.BaseWho(actor)) {
		return nil, tableBusiness.ErrForbidden
	}
	name, err := tableBusiness.VersionName(in.Name)
	if err != nil {
		return nil, err
	}
	tables, err := tableBusiness.TablesInBase(ctx, id, actor)
	if err != nil {
		return nil, tooBig(err, "a snapshot takes")
	}
	snap := &tableModel.Snapshot{Id: uuid.New(), Name: name, At: time.Now().Truncate(time.Microsecond), CreatedBy: actor.UserID}
	out := &Taken{Snapshot: Snapshot{Snapshot: snap}}
	for _, t := range tables {
		_, err := tableBusiness.NameSnapshotVersion(ctx, t.Id, snap.Id, name, snap.At, actor)
		switch {
		case err == nil:
			snap.Tables++
		case tableBusiness.IsStoreFailed(err):
			return nil, err
		default:
			// Read only to them, gone since, or at its cap: left out.
			out.Skipped++
		}
	}
	if snap.Tables == 0 {
		return nil, errNothingToSnapshot
	}
	return out, nil
}

// Snapshots is base id's snapshots that named a table actor opens, newest
// first.
func Snapshots(ctx context.Context, id uuid.UUID, actor tableBusiness.Actor) ([]Snapshot, error) {
	if _, err := opened(ctx, id, actor); err != nil {
		return nil, err
	}
	tables, err := tableBusiness.TablesInBase(ctx, id, actor)
	if err != nil {
		return nil, tooBig(err, "its snapshots are listed for")
	}
	ids := make([]uuid.UUID, 0, len(tables))
	for _, t := range tables {
		ids = append(ids, t.Id)
	}
	got, err := tableModel.Snapshots(ctx, ids, maxSnapshotsListed)
	if err != nil {
		return nil, failed(ctx, "load snapshots", err)
	}
	people := make([]uuid.UUID, 0, len(got))
	for _, s := range got {
		people = append(people, s.CreatedBy)
	}
	names, _ := tableModel.PeopleNames(ctx, people)
	out := make([]Snapshot, 0, len(got))
	for _, s := range got {
		out = append(out, Snapshot{Snapshot: s, ByName: names[s.CreatedBy]})
	}
	return out, nil
}

// RestoreInput restores a snapshot; Preview counts what it would change and
// writes nothing.
type RestoreInput struct {
	Preview bool `json:"preview,omitempty"`
}

// TableRestored is one table a restore put back (or would): what changed, or
// the words of why it couldn't.
type TableRestored struct {
	TableID uuid.UUID                    `json:"table_id"`
	Name    string                       `json:"name"`
	Result  *tableBusiness.PutBackResult `json:"result,omitempty"`
	Problem string                       `json:"problem,omitempty"`
}

// Restored is a restore's answer: the tables put back, and how many of the
// snapshot's tables were left as they are (those the restorer doesn't
// manage, or can't open, or gone since).
type Restored struct {
	Tables  []TableRestored `json:"tables"`
	Skipped int             `json:"skipped"`
	Preview bool            `json:"preview,omitempty"`
}

// RestoreSnapshot puts each table of snapshot that actor manages back to its
// time. A snapshot that named no table actor opens is not there for them.
func RestoreSnapshot(ctx context.Context, id, snapshot uuid.UUID, in RestoreInput, actor tableBusiness.Actor) (*Restored, error) {
	if _, err := opened(ctx, id, actor); err != nil {
		return nil, err
	}
	tables, err := tableBusiness.TablesInBase(ctx, id, actor)
	if err != nil {
		return nil, tooBig(err, "a restore puts back")
	}
	open := make(map[uuid.UUID]*tableModel.DataTable, len(tables))
	for _, t := range tables {
		open[t.Id] = t
	}
	versions, err := tableModel.SnapshotVersions(ctx, snapshot, tableBusiness.MaxBaseTables)
	if err != nil {
		return nil, failed(ctx, "load the snapshot", err)
	}
	out := &Restored{Tables: []TableRestored{}, Preview: in.Preview}
	for _, v := range versions {
		t := open[v.TableId]
		if t == nil {
			out.Skipped++
			continue
		}
		res, err := tableBusiness.PutBackTable(ctx, t.Id, tableBusiness.PutBackTableInput{At: v.At, Preview: in.Preview}, actor)
		switch {
		case err == nil:
			out.Tables = append(out.Tables, TableRestored{TableID: t.Id, Name: t.Name, Result: res})
		case tableBusiness.IsStoreFailed(err):
			return nil, err
		case tableBusiness.IsForbidden(err), tableBusiness.IsNotFound(err):
			out.Skipped++
		default:
			// Its own words: too many changes since, the table newer than
			// the snapshot. The others go on.
			out.Tables = append(out.Tables, TableRestored{TableID: t.Id, Name: t.Name, Problem: err.Error()})
		}
	}
	if len(out.Tables) == 0 && out.Skipped == len(versions) {
		if opensAny(versions, open) {
			return out, nil
		}
		return nil, errSnapshotGone
	}
	return out, nil
}

// opensAny is whether one of versions' tables is among open.
func opensAny(versions []tableModel.SnapshotVersion, open map[uuid.UUID]*tableModel.DataTable) bool {
	for _, v := range versions {
		if open[v.TableId] != nil {
			return true
		}
	}
	return false
}
