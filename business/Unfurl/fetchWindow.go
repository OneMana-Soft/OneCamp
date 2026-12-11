package business

import (
	"context"

	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
)

// FetchesPerMinute is how many fetches one person may make the server do a
// minute for each kind of action: previews, stored pictures, and new links'
// titles (docs F1), each counted on its own. A cached preview costs nothing.
const FetchesPerMinute = 30

// WorkspaceFetchesPerMinute is how many fetches the whole workspace's people
// may make the server do a minute for each kind of action, together: links in
// messages are anyone's to paste (chat P4), so many people, or many accounts,
// still can't turn this server into a crawler.
const WorkspaceFetchesPerMinute = 300

// workspaceWindow is the window everyone's fetches share.
const workspaceWindow = "workspace"

// Seam for tests: one window's count.
var allowWindow = func(ctx context.Context, action, who string, limit int) (bool, int) {
	res := redisStore.AllowFixedWindowOrLocal(ctx, registry.UnfurlRate, []string{action, who}, limit)
	return res.Allowed, res.RetryAfterSeconds()
}

// AllowFetch counts one fetch of action for the person in their minute's
// window, then in the workspace's, in Redis or, while Redis can't be asked, in
// this process (the limits still hold), and says whether it may go ahead and,
// if not, in how many seconds it may. Unfurl and StoreRemote ask it through
// their budget on a cache miss.
func AllowFetch(ctx context.Context, action, userUUID string) (bool, int) {
	if ok, retry := allowWindow(ctx, action, userUUID, FetchesPerMinute); !ok {
		return false, retry
	}
	return allowWindow(ctx, action, workspaceWindow, WorkspaceFetchesPerMinute)
}
