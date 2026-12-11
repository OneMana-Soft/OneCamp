package business

// The one rule for a saved task view (linear-30), for its list's reads and
// changes (business/TaskView) and for the resolver's KindView (a dashboard
// widget over a view, a starred view) alike:
//
//   - personal: its owner's alone, in full;
//   - project (a 'project:<uuid>' scope): read by everyone who may see the
//     project (NeedView); changed by its members who may edit its tasks
//     (NeedEditTask); deleted by its owner or the project's admins
//     (NeedManage), who alone make it the project's default;
//   - workspace (the 'mine' scope, My Tasks): read by every member inside the
//     workspace (never a guest or a bot); made, changed and deleted by
//     workspace admins acting themselves;
//   - a saved search (the 'search' scope): anyone's own, personal; shared
//     with the workspace by any member (never a guest or a bot), read by
//     every member, changed and deleted by its owner or a workspace admin.
//     Each reader runs it as themselves (business/SearchQuery saved.go).
//
// The owner of a shared view keeps changing and deleting it while they may
// still read it. Reading a view gives no task: a list opened through a view
// asks the server for its tasks as its reader (the view is filters, never
// rows).

import (
	"context"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/google/uuid"
)

// ViewScopeMine is My Tasks' scope; a project's list is ViewScopeProject + its uuid.
// ViewScopeSearch is saved searches' scope.
const (
	ViewScopeMine    = "mine"
	ViewScopeSearch  = "search"
	ViewScopeProject = "project:"
)

// viewExternal is the seam for whether a member is outside the workspace.
var viewExternal = taskViewModel.IsExternal

// ViewReader is the person a view's rights are worked out for.
type ViewReader struct {
	Person   uuid.UUID
	Admin    bool // a workspace admin acting themselves
	External bool // a guest or a bot
}

// ViewRights is what a reader may do with one view, or in one list.
type ViewRights struct {
	Read        bool `json:"read"`
	Change      bool `json:"change"`
	Delete      bool `json:"delete"`
	MakeDefault bool `json:"make_default"`
}

// ProjectOfViewScope is the project a scope is a list of ("" for My Tasks or
// a scope that names none), lower case.
func ProjectOfViewScope(scope string) string {
	id, ok := strings.CutPrefix(scope, ViewScopeProject)
	if !ok {
		return ""
	}
	return strings.ToLower(id)
}

// RightsOnView is what me may do with a view (owner, scope, visibility, as
// OwnersOf reads them); project is me's standing on the view's project (nil
// when it has none, or me has none there). Pure.
func RightsOnView(me ViewReader, v taskViewModel.Owner, project *Standing) ViewRights {
	can := func(n Need) bool { return project != nil && project.Can(n) }
	own := me.Person != uuid.Nil && v.Person == me.Person
	var r ViewRights
	switch v.Visibility {
	case taskViewModel.Project:
		r.Read = can(NeedView)
		r.Change = r.Read && (own || can(NeedEditTask))
		r.Delete = r.Read && (own || can(NeedManage))
		r.MakeDefault = can(NeedManage)
	case taskViewModel.Workspace:
		r.Read = !me.External
		r.Change = r.Read && (me.Admin || own && v.Scope == ViewScopeSearch)
		r.Delete = r.Change
	default:
		r = ViewRights{Read: own, Change: own, Delete: own}
	}
	return r
}

// ListRights is what someone may do in a list (a scope): read its shared
// views, save a view of each visibility (by visibility), and choose its
// default.
type ListRights struct {
	Read        bool
	Save        map[string]bool
	MakeDefault bool
}

// RightsInList is what me may do in a list (a scope). project is as
// RightsOnView's. Pure.
func RightsInList(me ViewReader, scope string, project *Standing) ListRights {
	can := func(n Need) bool { return project != nil && project.Can(n) }
	r := ListRights{Save: map[string]bool{}}
	if ProjectOfViewScope(scope) != "" {
		r.Read = can(NeedView)
		r.Save[taskViewModel.Personal] = r.Read
		r.Save[taskViewModel.Project] = can(NeedEditTask)
		r.MakeDefault = can(NeedManage)
		return r
	}
	if scope == ViewScopeSearch {
		r.Read = me.Person != uuid.Nil
		r.Save[taskViewModel.Personal] = r.Read
		r.Save[taskViewModel.Workspace] = r.Read && !me.External
		return r
	}
	r.Read = scope == ViewScopeMine
	r.Save[taskViewModel.Personal] = r.Read
	r.Save[taskViewModel.Workspace] = r.Read && me.Admin && !me.External
	return r
}

// ViewStandings is who's standing on the projects of scopes, by lower-case
// project id: one read of the projects and one of their roles, however many
// scopes name them. Scopes of no project are left out.
func ViewStandings(ctx context.Context, who accessBusiness.Subject, scopes []string) (map[string]Standing, error) {
	var ids []string
	seen := map[string]bool{}
	for _, s := range scopes {
		if id := ProjectOfViewScope(s); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return map[string]Standing{}, nil
	}
	return projectStandings(ctx, who, ids)
}

// ViewReaderOf is who as a view's reader: whether they are outside the
// workspace is read once, and only when asked about a workspace view.
func ViewReaderOf(ctx context.Context, who accessBusiness.Subject, needExternal bool) (ViewReader, error) {
	me := ViewReader{Admin: who.ActingAdmin()}
	me.Person, _ = uuid.Parse(who.UserUUID)
	if needExternal {
		ext, err := viewExternal(ctx, me.Person)
		if err != nil {
			return me, err
		}
		me.External = ext
	}
	return me, nil
}

// standingFor is the standing on a view's project, or nil.
func standingFor(standings map[string]Standing, scope string) *Standing {
	if s, ok := standings[ProjectOfViewScope(scope)]; ok {
		return &s
	}
	return nil
}
