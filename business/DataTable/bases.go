package business

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	mqttBusiness "github.com/akashc777/OneCamp/business/Mqtt"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/akashc777/OneCamp/models/pgexec"
	baseModel "github.com/akashc777/OneCamp/models/postgres/Base"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// The tables side of bases (airtable-17; business/Base keeps bases and asks
// these): a table's base when it is made, a base's tables as a reader opens
// them, what a base's audience change tells, and a base snapshot's versions.
// The rule is business/TableAccess base.go, asked by canView, canManage and
// tableDecision with the base's audience read with the table.

// MaxBaseTables is the most tables a base holds: what a base's reads, its
// snapshot and its restore walk, each bounded by it.
const MaxBaseTables = 500

var (
	errBaseGone = errors.New("base not found")
	errBaseFull = badInput("A base holds %d tables at most: make this one in another base", MaxBaseTables)
)

// IsBaseNotFound is a base that isn't there, or that its asker can't open:
// one answer for both (404), so no answer tells which bases exist.
func IsBaseNotFound(err error) bool { return errors.Is(err, errBaseGone) }

// BaseWho is actor as the base rule reads them.
func BaseWho(actor Actor) tableAccess.Who {
	return tableAccess.Who{User: actor.UserID, Admin: actor.IsAdmin}
}

// AudienceOf is base b's audience, as the rule reads it.
func AudienceOf(b *baseModel.Base) tableAccess.BaseAudience {
	return tableAccess.BaseAudience{
		Closed:  b.Visibility != tableAccess.BaseVisibilityWorkspace || b.DeletedAt != nil,
		Level:   b.GeneralLevel,
		Owner:   b.CreatedBy,
		Deleted: b.DeletedAt != nil,
	}
}

// BaseToAdd is base id when actor may make a table in it or move one into
// it: errBaseGone for one that isn't there or doesn't open to them,
// errForbidden for one they open but may not add to, errBaseFull for one
// holding MaxBaseTables. uuid.Nil is the "Tables" base, which everyone adds
// to, unread.
func BaseToAdd(ctx context.Context, id uuid.UUID, actor Actor) (uuid.UUID, error) {
	if id == uuid.Nil || id == tableAccess.DefaultBase {
		return tableAccess.DefaultBase, nil
	}
	b, err := baseModel.Get(ctx, id)
	if err != nil {
		return uuid.Nil, storeFailed("failed to load the base")
	}
	if b == nil || !tableAccess.BaseOpens(AudienceOf(b), BaseWho(actor)) {
		return uuid.Nil, errBaseGone
	}
	if !tableAccess.BaseAdds(AudienceOf(b), BaseWho(actor)) {
		return uuid.Nil, errForbidden
	}
	if err := roomIn(ctx, id); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// roomIn is nil while base holds fewer than MaxBaseTables live tables,
// errBaseFull once it holds that many. The "Tables" base has no cap.
func roomIn(ctx context.Context, base uuid.UUID) error {
	if base == tableAccess.DefaultBase {
		return nil
	}
	n, err := baseModel.TableCount(ctx, base, MaxBaseTables)
	if err != nil {
		return storeFailed("failed to load the base")
	}
	if n >= MaxBaseTables {
		return errBaseFull
	}
	return nil
}

// BaseTooBig is a base holding more live tables than a walk over it covers
// (MaxBaseTables): the Tables base, which has no cap. Tables is how many it
// holds, for the words a walk refuses in (business/Base).
type BaseTooBig struct{ Tables int }

func (e *BaseTooBig) Error() string {
	return fmt.Sprintf("This base has %d tables; at most %d are read at once", e.Tables, MaxBaseTables)
}

// BaseTooBigOf is err's BaseTooBig, when it is one.
func BaseTooBigOf(err error) (*BaseTooBig, bool) {
	var b *BaseTooBig
	ok := errors.As(err, &b)
	return b, ok
}

// BaseTables is base's live tables, by name, when it holds MaxBaseTables at
// most; past that, a *BaseTooBig naming how many it holds, so no walk over
// a base stops partway without saying so.
func BaseTables(ctx context.Context, base uuid.UUID) ([]*model.DataTable, error) {
	all, err := model.TablesInBase(ctx, base, MaxBaseTables+1)
	if err != nil {
		return nil, storeFailed("failed to load the base's tables")
	}
	if len(all) <= MaxBaseTables {
		return all, nil
	}
	n, err := baseModel.TableCount(ctx, base, math.MaxInt32)
	if err != nil {
		return nil, storeFailed("failed to load the base's tables")
	}
	return nil, &BaseTooBig{Tables: n}
}

// TablesInBase is base's live tables that actor opens (canView: the base
// opens to them and the table does), by name: a *BaseTooBig past
// MaxBaseTables (BaseTables). The caller has decided the base opens to
// actor; a table it can't open is left out, never named.
func TablesInBase(ctx context.Context, base uuid.UUID, actor Actor) ([]*model.DataTable, error) {
	all, err := BaseTables(ctx, base)
	if err != nil {
		return nil, err
	}
	return openTo(ctx, all, actor), nil
}

// openTo is those of tables that actor opens, each marked whether they
// manage it.
func openTo(ctx context.Context, tables []*model.DataTable, actor Actor) []*model.DataTable {
	out := make([]*model.DataTable, 0, len(tables))
	for _, t := range tables {
		if opens(ctx, t, actor) {
			t.CanManage = manages(ctx, t, actor)
			out = append(out, t)
		}
	}
	return out
}

// FirstTablesInBase is a base's home: the first MaxBaseTables of its live
// tables by name, those actor opens, and how many it holds that they open,
// counted past MaxBaseTables too (the home says how many it doesn't list).
func FirstTablesInBase(ctx context.Context, base uuid.UUID, actor Actor) ([]*model.DataTable, int, error) {
	all, err := model.TablesInBase(ctx, base, MaxBaseTables+1)
	if err != nil {
		return nil, 0, storeFailed("failed to load the base's tables")
	}
	if len(all) <= MaxBaseTables {
		out := openTo(ctx, all, actor)
		return out, len(out), nil
	}
	n, err := model.TableCountOpenTo(ctx, base, actor.UserID, actor.IsAdmin)
	if err != nil {
		return nil, 0, storeFailed("failed to load the base's tables")
	}
	return openTo(ctx, all[:MaxBaseTables], actor), n, nil
}

// BaseAudienceChanged tells what a base's audience change changed for each of
// its live tables, once it commits, as a table's own visibility change does
// (UpdateTable): open views read their table again (and those who no longer
// open it are refused), search entries and who finds them are worked out
// again, and so is who opens its rows' pages.
func BaseAudienceChanged(ctx context.Context, base uuid.UUID) error {
	all, err := BaseTables(ctx, base)
	if err != nil {
		return err
	}
	ids := make([]uuid.UUID, 0, len(all))
	for _, t := range all {
		ids = append(ids, t.Id)
	}
	tableMoved(ctx, ids...)
	return nil
}

// tableMoved tells, once it commits, that who may open tables changed with
// their base (a move, or the base's audience).
func tableMoved(ctx context.Context, ids ...uuid.UUID) {
	if len(ids) == 0 {
		return
	}
	pgexec.AfterCommit(ctx, func(ctx context.Context) {
		for _, id := range ids {
			mqttBusiness.PublishTableRow(id.String(), map[string]interface{}{"action": "table"})
		}
		TableSearchChanged(ctx, ids...)
		tablePagesChanged(ctx, ids...)
	})
}

// TableMoved is tableMoved for business/Base's move.
func TableMoved(ctx context.Context, id uuid.UUID) { tableMoved(ctx, id) }

// NameSnapshotVersion names table's version at at, as one of base snapshot
// snapshot, for whoever may edit its rows (NameVersion's rule): nil and the
// refusal (IsForbidden, IsNotFound, IsReadOnly) for a table actor may not.
func NameSnapshotVersion(ctx context.Context, table, snapshot uuid.UUID, name string, at time.Time, actor Actor) (*model.Version, error) {
	t, err := loadEditable(ctx, table, actor)
	if err != nil {
		return nil, err
	}
	if err := pointInTable(at, t.CreatedAt); err != nil {
		return nil, err
	}
	v, n, err := model.NameVersion(ctx, model.Version{Id: uuid.New(), TableId: table, Name: name, At: at, CreatedBy: actor.UserID, SnapshotID: snapshot}, maxVersions, maxVersionsEver)
	switch {
	case err != nil:
		return nil, storeFailed("failed to name the version")
	case v != nil:
		return v, nil
	case n.Live >= maxVersions:
		return nil, errTooManyVersions
	}
	return nil, errVersionsEver
}

// VersionName is a version's name as NameVersion takes it (trimmed, 1 to 120
// runes): a base snapshot's name is each of its versions'.
func VersionName(s string) (string, error) { return versionName(s) }

// For business/Base, which answers in this package's words: a base or table
// not there (or not opened), one opened but not allowed, and the store's
// failure (503 to try again).
var (
	ErrBaseGone  = errBaseGone
	ErrForbidden = errForbidden
	ErrNotFound  = errNotFound
)

// StoreFailed is the store's failure in words (IsStoreFailed).
func StoreFailed(words string) error { return storeFailed(words) }
