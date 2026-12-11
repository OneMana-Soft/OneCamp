package business

// A saved view is a place (business/Places, linear-30): a person stars a view
// they may read, and it shows in their sidebar's Starred; it opens its list
// through the view (?view=<id>). The resolver names only the live views the
// person may read now, by the one rule, so a star on a view that was deleted,
// made personal again, or of a project they left drops out of every list.

import (
	"context"
	"strings"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	placesBusiness "github.com/akashc777/OneCamp/business/Places"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/google/uuid"
)

// KindTaskView is a saved task view's kind of place.
const KindTaskView = "task_view"

// liveViews is the seam for the read of live views by id.
var liveViews = taskViewModel.LiveByID

type viewPlaces struct{}

// Resolve answers, of the named views, those the person may read: one read
// of the views, one of the person's standing on their projects, and whether
// they are outside the workspace only when a workspace view is named.
func (viewPlaces) Resolve(ctx context.Context, who placesBusiness.Person, ids []string) (map[string]placesBusiness.Seen, error) {
	parsed := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if u, err := uuid.Parse(id); err == nil {
			parsed = append(parsed, u)
		}
	}
	views, err := liveViews(ctx, parsed)
	if err != nil {
		return nil, err
	}
	subject := accessBusiness.Subject{UserUUID: who.UUID, UserUID: who.UID}
	scopes := make([]string, 0, len(views))
	workspace := false
	for _, v := range views {
		scopes = append(scopes, v.Scope)
		workspace = workspace || v.Visibility == taskViewModel.Workspace
	}
	standings, err := standingsOf(ctx, subject, scopes)
	if err != nil {
		return nil, err
	}
	me, err := readerOf(ctx, subject, workspace)
	if err != nil {
		return nil, err
	}
	out := make(map[string]placesBusiness.Seen, len(views))
	for _, id := range ids {
		u, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		v, ok := views[u]
		if !ok {
			continue
		}
		var project *workAccess.Standing
		if s, ok := standings[workAccess.ProjectOfViewScope(v.Scope)]; ok {
			project = &s
		}
		if workAccess.RightsOnView(me, ownerOf(v), project).Read {
			out[id] = placesBusiness.Seen{Title: v.Name, Href: HrefOf(v)}
		}
	}
	return out, nil
}

// HrefOf is the page that opens a view: its list, through it; a saved
// search opens the search page, which runs it.
func HrefOf(v taskViewModel.TaskView) string {
	if v.Scope == workAccess.ViewScopeSearch {
		return "/app/search?view=" + strings.ToLower(v.Id.String())
	}
	if p := workAccess.ProjectOfViewScope(v.Scope); p != "" {
		return "/app/project/" + p + "?view=" + v.Id.String()
	}
	return "/app/myTask?view=" + strings.ToLower(v.Id.String())
}

func init() {
	placesBusiness.Register(KindTaskView, viewPlaces{})
}
