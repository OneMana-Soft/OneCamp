// Package business (TaskView) keeps saved task-list views (linear-30): a
// named set of a list's filters, sort, columns, grouping and layout, kept as
// its state, that its owner keeps to themselves, shares with their project
// or, as a workspace admin, with every member's My Tasks; and the view a
// project's members open its list on.
//
// Who may do what is the one rule in business/WorkAccess (viewRights.go),
// which the resolver's KindView answers by too: personal views are their
// owner's; a project's are read by everyone who may see the project, changed
// by its members who may edit its tasks, deleted by their owner or the
// project's admins, who alone choose its default; the workspace's are read by
// every member inside it and made, changed and deleted by workspace admins.
// A view holds no tasks: a list opened through one asks for its tasks as its
// reader, so a view never shows what its reader can't see.
//
// A saved search is a view on the 'search' scope (rows asana-13, jira-13):
// its state is kept as business/SearchQuery's SavedState makes it (the text
// and its tree, built as the saver), never served back (every read below
// gives it as {}), and it runs through SearchSpec, as whoever runs it.
package business

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	querySpec "github.com/akashc777/OneCamp/business/QuerySpec"
	searchQuery "github.com/akashc777/OneCamp/business/SearchQuery"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/models/pgexec"
	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/google/uuid"
)

const (
	// MaxViewsPerScope is how many views a person keeps in one list.
	MaxViewsPerScope = 30
	// MaxState bounds a view's state.
	MaxState    = 8 << 10
	maxViewName = 60
	// listLimit bounds one list's views: a person's 30 and the shared ones.
	listLimit = 200
)

// Refusals, each said to the person as it is.
var (
	ErrNotAList   = errors.New("That isn't a task list.")
	ErrNoName     = errors.New("Give the view a name.")
	ErrLongName   = errors.New("Keep the name under 60 characters.")
	ErrBadState   = errors.New("That view can't be saved.")
	ErrVisibility = errors.New("A view here can't be shared that way.")
	ErrTooMany    = errors.New("You have 30 views here. Delete one to save another.")
	ErrNotFound   = errors.New("View not found")
	ErrForbidden  = errors.New("You can't change this view.")
)

// Seams for tests.
var (
	standingsOf = workAccess.ViewStandings
	readerOf    = workAccess.ViewReaderOf
	ownersOf    = taskViewModel.OwnersOf
	visibleIn   = taskViewModel.Visible
	// searchState is a saved search's state as kept, built as its saver.
	searchState = searchQuery.SavedState
)

// View is a saved view as its reader stands to it.
type View struct {
	taskViewModel.TaskView
	Rights workAccess.ViewRights `json:"rights"`
}

// List is a list's views a reader may read, and what they may do there.
type List struct {
	Views []View `json:"views"`
	// Save is which visibilities the reader may save a view with here.
	Save map[string]bool `json:"save"`
	// MakeDefault is whether the reader chooses the list's default view.
	MakeDefault bool `json:"make_default"`
}

// CheckScope says whether scope names a task list (My Tasks or a project's)
// or is saved searches'.
func CheckScope(scope string) error {
	if scope == workAccess.ViewScopeMine || scope == workAccess.ViewScopeSearch {
		return nil
	}
	id, ok := strings.CutPrefix(scope, workAccess.ViewScopeProject)
	if _, err := uuid.Parse(id); !ok || err != nil {
		return ErrNotAList
	}
	return nil
}

// tidyName is a view's name as it is kept, or why it can't be. Pure.
func tidyName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		return "", ErrNoName
	}
	if utf8.RuneCountInString(name) > maxViewName {
		return "", ErrLongName
	}
	return name, nil
}

// checkState says whether state is a view's state: an object, bounded. Pure.
func checkState(state json.RawMessage) error {
	var obj map[string]json.RawMessage
	if len(state) > MaxState || json.Unmarshal(state, &obj) != nil {
		return ErrBadState
	}
	return nil
}

// keptState is the state a view is kept with: a saved search's built as
// who (SavedState), any other bounded as sent.
func keptState(ctx context.Context, who accessBusiness.Subject, scope string, state json.RawMessage) (json.RawMessage, error) {
	if scope == workAccess.ViewScopeSearch {
		built, err := searchState(ctx, who, state)
		if errors.Is(err, searchQuery.ErrNoSearch) {
			return nil, ErrBadState
		}
		if err != nil {
			return nil, err
		}
		state = built
	}
	return state, checkState(state)
}

// served is a view as it is given back: a saved search without its state
// (the text names what its saver saw, the tree holds ids).
func served(v taskViewModel.TaskView) taskViewModel.TaskView {
	if v.Scope == workAccess.ViewScopeSearch {
		v.State = json.RawMessage("{}")
	}
	return v
}

// sharedOutside is whether a reader's standing outside the workspace decides
// what they may do in scope: My Tasks' and saved searches' workspace views.
func sharedOutside(scope string) bool {
	return scope == workAccess.ViewScopeMine || scope == workAccess.ViewScopeSearch
}

// standing is who's standing on scope's project, read once, and who as a
// view's reader.
func standing(ctx context.Context, who accessBusiness.Subject, scope string, needExternal bool) (workAccess.ViewReader, *workAccess.Standing, error) {
	me, err := readerOf(ctx, who, needExternal)
	if err != nil {
		return me, nil, err
	}
	standings, err := standingsOf(ctx, who, []string{scope})
	if err != nil {
		return me, nil, err
	}
	if s, ok := standings[workAccess.ProjectOfViewScope(scope)]; ok {
		return me, &s, nil
	}
	return me, nil, nil
}

// ListFor is scope's views who may read, each with what who may do with it:
// one read of who's standing on the project and one of the views. A reader
// who may not see the list gets ErrNotFound, never its views' names.
func ListFor(ctx context.Context, who accessBusiness.Subject, scope string) (*List, error) {
	if err := CheckScope(scope); err != nil {
		return nil, err
	}
	me, project, err := standing(ctx, who, scope, sharedOutside(scope))
	if err != nil {
		return nil, err
	}
	rights := workAccess.RightsInList(me, scope, project)
	if !rights.Read {
		return nil, ErrNotFound
	}
	rows, err := visibleIn(ctx, me.Person, scope, !me.External, listLimit)
	if err != nil {
		return nil, err
	}
	out := &List{Views: make([]View, 0, len(rows)), Save: rights.Save, MakeDefault: rights.MakeDefault}
	for _, v := range rows {
		r := workAccess.RightsOnView(me, ownerOf(v), project)
		if r.Read {
			out.Views = append(out.Views, View{TaskView: served(v), Rights: r})
		}
	}
	return out, nil
}

func ownerOf(v taskViewModel.TaskView) taskViewModel.Owner {
	return taskViewModel.Owner{Person: v.Owner, Scope: v.Scope, Visibility: v.Visibility}
}

// Save keeps who's view of a name in scope (the same name again replaces
// it), shared as visibility says when who may share it that way.
func Save(ctx context.Context, who accessBusiness.Subject, scope, name string, state json.RawMessage, visibility string) (*View, error) {
	if err := CheckScope(scope); err != nil {
		return nil, err
	}
	name, err := tidyName(name)
	if err != nil {
		return nil, err
	}
	if visibility == "" {
		visibility = taskViewModel.Personal
	}
	me, project, err := standing(ctx, who, scope, visibility == taskViewModel.Workspace)
	if err != nil {
		return nil, err
	}
	rights := workAccess.RightsInList(me, scope, project)
	if !rights.Read {
		return nil, ErrNotFound
	}
	if !rights.Save[visibility] {
		return nil, ErrVisibility
	}
	// Checked once who may save here: a saved search is built as them.
	if state, err = keptState(ctx, who, scope, state); err != nil {
		return nil, err
	}
	// Replacing a view never counts against the limit; a new one might.
	exists, err := taskViewModel.Exists(me.Person, scope, name)
	if err != nil {
		return nil, err
	}
	if !exists {
		n, err := taskViewModel.Count(me.Person, scope)
		if err != nil {
			return nil, err
		}
		if n >= MaxViewsPerScope {
			return nil, ErrTooMany
		}
	}
	v, err := taskViewModel.Save(me.Person, scope, name, state, visibility)
	if err != nil {
		return nil, err
	}
	return &View{TaskView: served(*v), Rights: workAccess.RightsOnView(me, ownerOf(*v), project)}, nil
}

// decided is one live or deleted view, who as its reader, their standing on
// its project and what they may do with it; ErrNotFound when it isn't there
// or who may not read it (its name is never said to them).
func decided(ctx context.Context, who accessBusiness.Subject, id uuid.UUID) (taskViewModel.Owner, workAccess.ViewReader, *workAccess.Standing, workAccess.ViewRights, error) {
	var none workAccess.ViewRights
	owners, err := ownersOf(ctx, []uuid.UUID{id})
	if err != nil {
		return taskViewModel.Owner{}, workAccess.ViewReader{}, nil, none, err
	}
	v, ok := owners[id]
	if !ok || v.Deleted {
		return v, workAccess.ViewReader{}, nil, none, ErrNotFound
	}
	// Whether who is outside the workspace decides what they may do with a
	// workspace view, and whether they may share one of their own in a list
	// whose views are shared with the workspace (Update): a guest or a bot
	// never shares a saved search.
	me, project, err := standing(ctx, who, v.Scope, v.Visibility == taskViewModel.Workspace || sharedOutside(v.Scope))
	if err != nil {
		return v, me, nil, none, err
	}
	r := workAccess.RightsOnView(me, v, project)
	if !r.Read {
		return v, me, project, r, ErrNotFound
	}
	return v, me, project, r, nil
}

// Change is what Update changes of a view; nil keeps it.
type Change struct {
	Name       *string         `json:"name"`
	State      json.RawMessage `json:"state"`
	Visibility *string         `json:"visibility"`
}

// Update changes a view who may change: its name, state or who sees it (a
// new visibility only as who may save one in its list).
func Update(ctx context.Context, who accessBusiness.Subject, id uuid.UUID, c Change) (*View, error) {
	v, me, project, r, err := decided(ctx, who, id)
	if err != nil {
		return nil, err
	}
	if !r.Change {
		return nil, ErrForbidden
	}
	if c.Name != nil {
		name, err := tidyName(*c.Name)
		if err != nil {
			return nil, err
		}
		c.Name = &name
	}
	if c.State != nil {
		if c.State, err = keptState(ctx, who, v.Scope, c.State); err != nil {
			return nil, err
		}
	}
	if c.Visibility != nil && *c.Visibility != v.Visibility {
		// Who sees a view is its owner's to choose (or, for the workspace's,
		// an admin's), and only as they may save one so here.
		if (v.Person != me.Person && v.Visibility != taskViewModel.Workspace) || !workAccess.RightsInList(me, v.Scope, project).Save[*c.Visibility] {
			return nil, ErrVisibility
		}
	}
	got, ok, err := taskViewModel.Update(ctx, id, taskViewModel.Change{Name: c.Name, State: c.State, Visibility: c.Visibility})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotFound
	}
	return &View{TaskView: served(*got), Rights: workAccess.RightsOnView(me, ownerOf(*got), project)}, nil
}

// SearchSpec is the search a saved search keeps, for who to run as
// themselves: ErrNotFound when it isn't one, isn't there, or who may not
// read it (the same answer, so nobody learns another's search exists). One
// read of the view, and of who's standing outside the workspace only for a
// shared one.
func SearchSpec(ctx context.Context, who accessBusiness.Subject, id uuid.UUID) (querySpec.Spec, error) {
	views, err := liveViews(ctx, []uuid.UUID{id})
	if err != nil {
		return querySpec.Spec{}, err
	}
	v, ok := views[id]
	if !ok || v.Scope != workAccess.ViewScopeSearch {
		return querySpec.Spec{}, ErrNotFound
	}
	me, err := readerOf(ctx, who, v.Visibility == taskViewModel.Workspace)
	if err != nil {
		return querySpec.Spec{}, err
	}
	if !workAccess.RightsOnView(me, ownerOf(v), nil).Read {
		return querySpec.Spec{}, ErrNotFound
	}
	spec, ok := searchQuery.SavedSpec(v.State)
	if !ok {
		return querySpec.Spec{}, ErrNotFound
	}
	return spec, nil
}

// Delete takes away a view who may delete; it is kept, marked by them.
func Delete(ctx context.Context, who accessBusiness.Subject, id uuid.UUID) error {
	_, me, _, r, err := decided(ctx, who, id)
	if err != nil {
		return err
	}
	if !r.Delete {
		return ErrForbidden
	}
	ok, err := taskViewModel.Delete(ctx, id, me.Person)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return err
}

// SetDefault makes a project view its project's default (uuid.Nil: none),
// for the project's admins alone.
func SetDefault(ctx context.Context, who accessBusiness.Subject, scope string, id uuid.UUID) error {
	if workAccess.ProjectOfViewScope(scope) == "" || CheckScope(scope) != nil {
		return ErrNotAList
	}
	me, project, err := standing(ctx, who, scope, false)
	if err != nil {
		return err
	}
	rights := workAccess.RightsInList(me, scope, project)
	if !rights.Read {
		return ErrNotFound
	}
	if !rights.MakeDefault {
		return ErrForbidden
	}
	ok, err := taskViewModel.SetDefault(ctx, scope, id)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return err
}

// DefaultPlanned plans the read of the id of the project's default view,
// laid in into once it has run, or left "" when it has none: sent with the
// project's task list (its first page), so the list opens on its default
// without reading its views first, and a list with none never reads them as
// it opens (linear-30). It is read in the list's own batch, beside its other
// Postgres reads (pgexec.Together), so it takes no round trip of its own. The
// caller has already decided that its reader may read the list; whoever may
// read a project's list may read its project views (workAccess.RightsInList:
// NeedView). A failed read is logged and leaves it out; the list still goes.
func DefaultPlanned(ctx context.Context, projectUUID string, into *string) pgexec.Planned {
	read, of := taskViewModel.DefaultOfRead(workAccess.ViewScopeProject + projectUUID)
	return pgexec.Planned{Reads: []*pgexec.Read{read}, Then: func() {
		id, err := of()
		if err != nil {
			helpers.LogErrorWithContext(ctx, "business/TaskView DefaultPlanned failed to read the default view err: %+v", err)
			return
		}
		if id != uuid.Nil {
			*into = id.String()
		}
	}}
}
