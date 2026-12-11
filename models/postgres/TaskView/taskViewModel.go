package models

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	domain "github.com/akashc777/OneCamp/domain/TaskView"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	softDelete "github.com/akashc777/OneCamp/models/postgres/SoftDelete"
	"github.com/google/uuid"
)

// TaskView is a saved task-list view (migration 176): filters, sort, columns
// and how the list is arranged, as state; who sees it (637: Visibility) and
// whether it is its project's default.
//
// A view that is deleted is kept, marked by whom and when (V-184 head 5a,
// the owner's rule that every delete of a business record is soft). Every
// read here but OwnersOf sees live views only, and a name is unique among a
// person's live views in a scope, so saving a deleted view's name again
// makes a new view. The query text is domain/TaskView's.
type TaskView struct {
	Id         uuid.UUID       `json:"id"`
	Owner      uuid.UUID       `json:"owner_id"`
	Scope      string          `json:"scope"`
	Name       string          `json:"name"`
	State      json.RawMessage `json:"state"`
	Visibility string          `json:"visibility"`
	IsDefault  bool            `json:"is_default"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// Who sees a view (task_views.visibility).
const (
	Personal  = "personal"
	Project   = "project"
	Workspace = "workspace"
)

func withTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), postgresInit.DBConn.DBTimeout)
}

func scanView(row pgexec.Row) (TaskView, error) {
	var v TaskView
	err := row.Scan(&v.Id, &v.Owner, &v.Scope, &v.Name, &v.State, &v.Visibility, &v.IsDefault, &v.UpdatedAt)
	return v, err
}

// Visible is a list's views the person may read, by name: their own in the
// scope and the ones shared there (withWorkspace false leaves out the
// workspace's, for a member outside it), at most limit. The caller has
// decided the person may read the list's shared views at all.
func Visible(ctx context.Context, userID uuid.UUID, scope string, withWorkspace bool, limit int) ([]TaskView, error) {
	out, err := pgexec.Query(ctx, domain.Visible, scanView, scope, userID, withWorkspace, limit)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []TaskView{}
	}
	return out, nil
}

// Count is how many views the person has in a scope.
func Count(userID uuid.UUID, scope string) (int, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return pgexec.Scalar[int](ctx, domain.CountOwn, userID, scope)
}

// Save makes the person's view of a name in a scope, or replaces the state
// and visibility of the live one of that name they have.
func Save(userID uuid.UUID, scope, name string, state json.RawMessage, visibility string) (*TaskView, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return one(pgexec.QueryOne(ctx, domain.Save, scanView, userID, scope, name, []byte(state), visibility))
}

// one is a statement's one returned view, or an error when it returned none.
func one(v TaskView, ok bool, err error) (*TaskView, error) {
	if err == nil && !ok {
		err = errors.New("task view: the statement returned no row")
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Exists says whether the person already has a live view of this name in the scope.
func Exists(userID uuid.UUID, scope, name string) (bool, error) {
	ctx, cancel := withTimeout()
	defer cancel()
	return pgexec.Scalar[bool](ctx, domain.ExistsOwn, userID, scope, name)
}

// Change is what an update changes of a view; nil keeps it.
type Change struct {
	Name       *string
	State      json.RawMessage
	Visibility *string
}

// Update changes a live view by its id; ok false when it isn't there (or was
// deleted). Whoever asks has been allowed by the rule (business/TaskView).
func Update(ctx context.Context, id uuid.UUID, c Change) (*TaskView, bool, error) {
	var state []byte
	if c.State != nil {
		state = []byte(c.State)
	}
	v, ok, err := pgexec.QueryOne(ctx, domain.Update, scanView, id, c.Name, state, c.Visibility)
	if err != nil || !ok {
		return nil, ok, err
	}
	return &v, true, nil
}

// Delete takes a live view away by its id: it is kept, marked by who and
// when. False when it was taken away already.
func Delete(ctx context.Context, id, by uuid.UUID) (bool, error) {
	n, err := pgexec.Exec(ctx, domain.Delete, id, softDelete.By(by))
	return n > 0, err
}

// SetDefault makes the live project view id its scope's default, and no
// other (uuid.Nil: none). False when id isn't a live project view of scope.
func SetDefault(ctx context.Context, scope string, id uuid.UUID) (bool, error) {
	var of any
	if id != uuid.Nil {
		of = id
	}
	rows, err := pgexec.Query(ctx, domain.SetDefault, func(r pgexec.Row) (uuid.UUID, error) {
		var got uuid.UUID
		return got, r.Scan(&got)
	}, scope, of)
	return id == uuid.Nil || len(rows) == 1, err
}

// DefaultOfRead is the read, for pgexec.Together beside a list's other
// reads, of scope's live default view, and its answer once it has run: the
// view, or uuid.Nil when it has none.
func DefaultOfRead(scope string) (*pgexec.Read, func() (uuid.UUID, error)) {
	var ids []uuid.UUID
	read := pgexec.Rows(&ids, func(r pgexec.Row) (uuid.UUID, error) {
		var got uuid.UUID
		return got, r.Scan(&got)
	}, domain.DefaultOf, scope)
	return read, func() (uuid.UUID, error) {
		if read.Err != nil || len(ids) == 0 {
			return uuid.Nil, read.Err
		}
		return ids[0], nil
	}
}

// IsExternal says whether the member is outside the workspace (a guest or a
// bot); one that isn't there is.
func IsExternal(ctx context.Context, userID uuid.UUID) (bool, error) {
	return pgexec.Scalar[bool](ctx, domain.IsExternal, userID)
}

// Owner is a saved view's person, where it is and who sees it, and whether
// it was deleted.
type Owner struct {
	Person     uuid.UUID
	Scope      string
	Visibility string
	Deleted    bool
}

// OwnersOf is each saved view's owner, by the view's id, live or deleted: the
// access rules answer a deleted view as none with what it was, as they do a
// deleted doc or task (business/Access, I9). A view that isn't there is left
// out.
func OwnersOf(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]Owner, error) {
	out := make(map[uuid.UUID]Owner, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	type owned struct {
		id    uuid.UUID
		owner Owner
	}
	rows, err := pgexec.Query(ctx, domain.OwnersOf,
		func(r pgexec.Row) (owned, error) {
			var o owned
			err := r.Scan(&o.id, &o.owner.Person, &o.owner.Scope, &o.owner.Visibility, &o.owner.Deleted)
			return o, err
		}, ids)
	if err != nil {
		return nil, err
	}
	for _, o := range rows {
		out[o.id] = o.owner
	}
	return out, nil
}

// LiveByID is each live view of ids, by its id, whoever's it is: callers read
// only the views the access rules let them (business/Dashboard reads a
// widget's view as its reader). A deleted view, and one that isn't there,
// is left out.
func LiveByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]TaskView, error) {
	out := make(map[uuid.UUID]TaskView, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := pgexec.Query(ctx, domain.LiveByID, scanView, ids)
	if err != nil {
		return nil, err
	}
	for _, v := range rows {
		out[v.Id] = v
	}
	return out, nil
}
