package business

import (
	"context"
	"errors"

	"github.com/google/uuid"

	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
)

// A table op's refusals are the API's one refusal (v1api.Refuse), said by
// what the caller may know of the table the call names: one who can't open
// it is told nothing is there, in the words an id that names nothing gets;
// one who can is told they may not do that, with the rule's words as the
// hint. Every table op is served through refusing (APIOps), and the Legacy
// table routes through APIRefusal, so no op says a refusal its own way.

// errNoThing is a thread or comment that isn't the row's, or isn't there.
var errNoThing = errors.New("tables: there is no such thread or comment on this row")

// refusedFor is a rule's no in its own words (a thread's rule, a token's own
// comments): forbidden (errForbidden), with why as the hint for a caller who
// can open the table.
type refusedFor struct{ why string }

func (r *refusedFor) Error() string { return r.why }
func (r *refusedFor) Unwrap() error { return errForbidden }

// isRefusal is whether err refuses the call by what its caller may see or
// do: the table, or a row, field, view, version, thread or comment of it.
func isRefusal(err error) bool {
	return IsForbidden(err) || IsNotFound(err) || IsRowNotFound(err) || IsViewNotFound(err) ||
		IsVersionNotFound(err) || errors.Is(err, errFieldNotFound) || errors.Is(err, errNoThing)
}

// apiRefusal is a refusal (isRefusal) of a call about table as the API's one
// refusal. A thing that isn't there is Unseen as it is; a forbidden one is
// Seen only for a caller who opens the table (sight).
func apiRefusal(ctx context.Context, table uuid.UUID, actor Actor, err error) error {
	return refusalBy(err, func() (v1api.Sight, error) { return sight(ctx, actor, table) })
}

// lockedCode is the code of an edit rule's refusal (Seen): what is locked
// and who can change that are its hint.
const lockedCode = "locked"

// refusalBy is apiRefusal with the caller's sight of the table from sees,
// asked only for a forbidden refusal.
func refusalBy(err error, sees func() (v1api.Sight, error)) error {
	var rule *refusedFor
	var why string
	switch {
	case errors.As(err, &rule):
		why = rule.why
	case isLocked(err):
		why, _ = tableAccess.RefusalWords(err)
	case IsReadOnly(err):
		why = ReadOnlyWords
	case IsForbidden(err):
		why = tableAccess.AnswerForbidden
	default:
		return v1api.Refuse(v1api.Unseen, "")
	}
	s, serr := sees()
	if serr != nil {
		return apiErr(serr)
	}
	e := v1api.Refuse(s, why)
	if s == v1api.Seen && isLocked(err) {
		e.Code = lockedCode
	}
	return e
}

// sight is whether actor sees table: a live one by loadViewable's rule
// (opens); one in the trash (TablesByIDs reads those) by the trash's own rule,
// canManage, the one TablesTrash lists by and RestoreTable allows by: its
// owner and admins see it there, anyone else is told it isn't there. One
// read, made only on a refusal's path. A call that names no table (a create)
// is refused for what its caller may do: Seen.
func sight(ctx context.Context, actor Actor, table uuid.UUID) (v1api.Sight, error) {
	if table == uuid.Nil {
		return v1api.Seen, nil
	}
	found, err := tablesByIDs(ctx, []uuid.UUID{table})
	if err != nil {
		return v1api.Unseen, storeFailed("failed to load table")
	}
	if len(found) != 1 {
		return v1api.Unseen, nil
	}
	if found[0].DeletedAt != nil {
		return v1api.SightOf(canManage(found[0], actor)), nil
	}
	return v1api.SightOf(opens(ctx, found[0], actor)), nil
}

// onceSight is sight, read once at the first refusal that asks for it: a
// batch's refused items share one read.
func onceSight(ctx context.Context, actor Actor, table uuid.UUID) func() (v1api.Sight, error) {
	var s v1api.Sight
	var err error
	read := false
	return func() (v1api.Sight, error) {
		if !read {
			s, err = sight(ctx, actor, table)
			read = true
		}
		return s, err
	}
}

// refusing is a table op's Serve, its refusals said by apiRefusal (Serve),
// for the table its "id" names; every other answer, and an error the op
// said in the API's words already, goes out as it is.
type refusing func(context.Context, v1api.Call) (any, error)

func (serve refusing) Serve(ctx context.Context, call v1api.Call) (any, error) {
	v, err := serve(ctx, call)
	if err == nil || !isRefusal(err) {
		return v, err
	}
	actor, aerr := apiActor(ctx)
	if aerr != nil {
		return nil, aerr
	}
	id, _ := call.Args["id"].(string)
	table, _ := uuid.Parse(id)
	return nil, apiRefusal(ctx, table, actor, err)
}

// APIRefusal is a Legacy /v1 table route's refusal of err, for the table it
// names, as the API's one refusal (nil when err refuses nothing: the route
// answers it its own way), and the keys its legacy answer carried besides
// "msg" ("locked" for a write an edit rule refused, "read_only" for a
// refused write by someone who may only view), for a caller who sees it.
func APIRefusal(ctx context.Context, table uuid.UUID, actor Actor, err error) (*v1api.Error, map[string]any) {
	if !isRefusal(err) {
		return nil, nil
	}
	var e *v1api.Error
	if !errors.As(apiRefusal(ctx, table, actor, err), &e) {
		return nil, nil
	}
	switch {
	case isLocked(err) && e.Code == lockedCode:
		return e, map[string]any{"locked": true}
	case IsReadOnly(err) && e.Code == v1api.Refuse(v1api.Seen, "").Code:
		return e, map[string]any{"read_only": true}
	}
	return e, nil
}
