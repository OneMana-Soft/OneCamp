package models

import (
	"context"
	"database/sql"
	"time"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
)

// Version is a name on a time of a table's row ledger (tables B1, migration
// 629): no values, only the point the table can be put back to (restore-to
// with At). Each statement here is one of domain/DataTable versions.go.
type Version struct {
	Id        uuid.UUID `json:"id"`
	TableId   uuid.UUID `json:"table_id"`
	Name      string    `json:"name"`
	At        time.Time `json:"at"`
	CreatedBy uuid.UUID `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// SnapshotID is the base snapshot this version is one of (business/Base
	// snapshots.go); uuid.Nil for the table's own. Written when named, never
	// read back into a table's list.
	SnapshotID uuid.UUID `json:"-"`
}

// VersionCounts are a table's versions as a refused name counted them, each
// no further than its cap: those not deleted, and all.
type VersionCounts struct{ Live, Ever int }

// VersionChange is who renames or deletes a version: whether the actor, and
// AlsoFor's person, manage the table, and who each is, for "named it". A
// namer that isn't valid names nobody.
type VersionChange struct {
	Manages, AlsoManages bool
	Namer, AlsoNamer     uuid.NullUUID
}

func scanVersion(r pgexec.Row) (*Version, error) {
	v := &Version{}
	err := r.Scan(&v.Id, &v.TableId, &v.Name, &v.At, &v.CreatedBy, &v.CreatedAt)
	return v, err
}

// NameVersion stores v unless table v.TableId has maxLive versions not
// deleted, or maxEver in all, counted in the same statement: the version
// made, or nil and the counts.
func NameVersion(ctx context.Context, v Version, maxLive, maxEver int) (*Version, VersionCounts, error) {
	type named struct {
		v *Version
		n VersionCounts
	}
	got, _, err := pgexec.QueryOne(ctx, tableDomain.VersionNameSQL, func(r pgexec.Row) (o named, err error) {
		var id, table, by uuid.NullUUID
		var name sql.NullString
		var at, made sql.NullTime
		if err = r.Scan(&id, &table, &name, &at, &by, &made, &o.n.Live, &o.n.Ever); err == nil && id.Valid {
			o.v = &Version{Id: id.UUID, TableId: table.UUID, Name: name.String, At: at.Time, CreatedBy: by.UUID, CreatedAt: made.Time}
		}
		return o, err
	}, v.Id, v.TableId, v.Name, v.At, v.CreatedBy, maxLive, maxEver, uuid.NullUUID{UUID: v.SnapshotID, Valid: v.SnapshotID != uuid.Nil})
	return got.v, got.n, err
}

// Versions is a page of table's versions not deleted, newest first: the
// first (a zero beforeAt), or the one after (beforeAt, beforeID).
func Versions(ctx context.Context, table uuid.UUID, beforeAt time.Time, beforeID uuid.UUID, limit int) ([]*Version, error) {
	if beforeAt.IsZero() {
		return pgexec.Query(ctx, tableDomain.VersionsSQL, scanVersion, table, limit)
	}
	return pgexec.Query(ctx, tableDomain.VersionsBeforeSQL, scanVersion, table, limit, beforeAt, beforeID)
}

// RenameVersion names version id of table name, if by may change it: the
// version, or nil when nothing was changed.
func RenameVersion(ctx context.Context, table, id uuid.UUID, name string, by VersionChange) (*Version, error) {
	v, _, err := pgexec.QueryOne(ctx, tableDomain.VersionRenameSQL, scanVersion, id, table, by.Manages, by.Namer, by.AlsoManages, by.AlsoNamer, name)
	return v, err
}

// DeleteVersion deletes, softly, version id of table, if by may change it:
// the version, or nil when nothing was changed.
func DeleteVersion(ctx context.Context, table, id uuid.UUID, by VersionChange) (*Version, error) {
	v, _, err := pgexec.QueryOne(ctx, tableDomain.VersionDeleteSQL, scanVersion, id, table, by.Manages, by.Namer, by.AlsoManages, by.AlsoNamer)
	return v, err
}

// VersionIsLive is whether version id of table is there, not deleted.
func VersionIsLive(ctx context.Context, table, id uuid.UUID) (bool, error) {
	_, found, err := pgexec.QueryOne(ctx, tableDomain.VersionLiveSQL, pgexec.Text, id, table)
	return found, err
}
