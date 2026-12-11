//go:build integration
// +build integration

// Shared task views (linear-30): a view kept for its owner, shared with its
// project or, by a workspace admin, with every member's My Tasks; the view a
// project opens on, chosen by its admins; and a view starred into the
// sidebar. Each against the one rule (business/WorkAccess viewRights.go),
// through the handlers the app calls, the Access Resolver and Places:
//
//   - a project view is read by the project's people and nobody else: an
//     outsider's list of the project's views is refused, never named, and
//     the resolver and Starred answer none for them;
//   - its members who edit tasks change it; only its owner or the project's
//     admins delete it; only its owner chooses who sees it;
//   - only the project's admins choose its default, and only of its project
//     views;
//   - the workspace's views are made by its admins and read by its members.
//
// Run: go test -tags=integration ./tests/integration/ -run 'TestSharedTaskViewsKeepTheirRule|TestTaskViewsSharedMigrationUpDownUp' -v
package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	placesBusiness "github.com/akashc777/OneCamp/business/Places"
	taskViewBusiness "github.com/akashc777/OneCamp/business/TaskView"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	taskController "github.com/akashc777/OneCamp/controllers/Task"
	taskViewModel "github.com/akashc777/OneCamp/models/postgres/TaskView"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestSharedTaskViewsKeepTheirRule(t *testing.T) {
	w := seedWorkWorld(t)
	ctx := context.Background()
	website := "project:" + w.project
	type view struct {
		ID         string `json:"id"`
		Owner      string `json:"owner_id"`
		Name       string `json:"name"`
		Visibility string `json:"visibility"`
		IsDefault  bool   `json:"is_default"`
		Rights     struct {
			Read, Change, Delete bool
			MakeDefault          bool `json:"make_default"`
		} `json:"rights"`
	}
	call := func(h http.HandlerFunc, who, method, path string, body any) (int, string) {
		t.Helper()
		var rd *strings.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = strings.NewReader(string(raw))
		} else {
			rd = strings.NewReader("")
		}
		signed, _ := w.signedIn(who)
		req := httptest.NewRequest(method, path, rd).WithContext(signed)
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec.Code, rec.Body.String()
	}
	save := func(who, scope, name, visibility string, want int) view {
		t.Helper()
		code, body := call(taskController.SaveTaskView, who, http.MethodPost, "/task/views",
			map[string]any{"scope": scope, "name": name, "visibility": visibility, "state": map[string]any{"filters": []any{}, "sort": []any{}, "display": map[string]any{"grouping": "assignee"}}})
		if code != want {
			t.Fatalf("%s saving %q (%s) in %s answered %d %s, want %d", who, name, visibility, scope, code, body, want)
		}
		var got struct {
			Data view `json:"data"`
		}
		_ = json.Unmarshal([]byte(body), &got)
		return got.Data
	}
	list := func(who, scope string) (int, []view, string) {
		t.Helper()
		code, body := call(taskController.GetTaskViews, who, http.MethodGet, "/task/views?scope="+url.QueryEscape(scope), nil)
		var got struct {
			Data []view `json:"data"`
		}
		_ = json.Unmarshal([]byte(body), &got)
		return code, got.Data, body
	}
	find := func(views []view, id string) *view {
		for i := range views {
			if views[i].ID == id {
				return &views[i]
			}
		}
		return nil
	}
	level := func(who, id string) accessBusiness.Level {
		t.Helper()
		d, err := accessBusiness.Rules.Resolve(ctx, w.subject(who), accessBusiness.Resource{Kind: workAccess.KindView, UUID: id})
		if err != nil {
			t.Fatal(err)
		}
		return d.Level
	}
	person := func(who string) placesBusiness.Person {
		a := w.account(who)
		return placesBusiness.Person{UUID: a.UserPostgresInfo.Id.String(), UID: a.UserDgraphInfo.Uid}
	}

	board := save("ana", website, "Launch board", "project", http.StatusOK)
	bens := save("ben", website, "Ben's own", "personal", http.StatusOK)

	t.Run("a project view is read by the project's people, and an outsider is told nothing", func(t *testing.T) {
		code, views, _ := list("ben", website)
		got := find(views, board.ID)
		if code != http.StatusOK || got == nil || got.Owner != w.people["ana"].String() || got.Visibility != "project" {
			t.Fatalf("ben's list of Website's views: %d %+v; want Ana's project view, hers", code, views)
		}
		if !got.Rights.Read || !got.Rights.Change || got.Rights.Delete || got.Rights.MakeDefault {
			t.Fatalf("ben's rights on Ana's view: %+v; want read and change only (a member who edits tasks)", got.Rights)
		}
		if _, views, _ := list("ana", website); find(views, bens.ID) != nil {
			t.Fatalf("Ana's list names Ben's personal view: %+v", views)
		}
		code, _, body := list("eve", website)
		if code != http.StatusNotFound || strings.Contains(body, "Launch board") {
			t.Fatalf("eve, outside Website, listing its views: %d %s; want 404 and never the view's name", code, body)
		}
		if l := level("ben", board.ID); l != accessBusiness.LevelEdit {
			t.Fatalf("the resolver gives ben %s on Ana's project view, want edit", l)
		}
		if l := level("eve", board.ID); l != accessBusiness.LevelNone {
			t.Fatalf("the resolver gives eve %s on Website's view, want none", l)
		}
	})

	t.Run("members who edit change it; only its owner or an admin deletes it; only its owner shares it otherwise", func(t *testing.T) {
		code, body := call(taskController.UpdateTaskView, "ben", http.MethodPost, "/task/views/update",
			map[string]any{"id": board.ID, "state": map[string]any{"filters": []any{}, "display": map[string]any{"grouping": "field:x"}}})
		if code != http.StatusOK {
			t.Fatalf("ben changing Ana's project view: %d %s", code, body)
		}
		if code, body := call(taskController.UpdateTaskView, "ben", http.MethodPost, "/task/views/update", map[string]any{"id": board.ID, "visibility": "personal"}); code != http.StatusForbidden {
			t.Fatalf("ben making Ana's view personal: %d %s; want 403", code, body)
		}
		if code, body := call(taskController.DeleteTaskView, "ben", http.MethodPost, "/task/views/delete", map[string]any{"id": board.ID}); code != http.StatusForbidden {
			t.Fatalf("ben deleting Ana's project view: %d %s; want 403", code, body)
		}
		if code, body := call(taskController.UpdateTaskView, "eve", http.MethodPost, "/task/views/update", map[string]any{"id": board.ID, "name": "Mine now"}); code != http.StatusNotFound || strings.Contains(body, "Launch") {
			t.Fatalf("eve changing Website's view: %d %s; want 404, unnamed", code, body)
		}
		if code, body := call(taskController.UpdateTaskView, "ana", http.MethodPost, "/task/views/update", map[string]any{"id": bens.ID, "name": "Ana's now"}); code != http.StatusNotFound {
			t.Fatalf("Ana changing Ben's personal view: %d %s; want 404", code, body)
		}
		save("eve", website, "Sneaky", "project", http.StatusNotFound)
		save("eve", website, "Sneaky", "personal", http.StatusNotFound)
	})

	t.Run("only the project's admins choose its default, and only of its project views", func(t *testing.T) {
		setDefault := func(who, id string) int {
			code, _ := call(taskController.SetDefaultTaskView, who, http.MethodPost, "/task/views/default", map[string]any{"scope": website, "id": id})
			return code
		}
		// The project's task list carries its default's id with its first
		// page, so the list opens on it without reading its views first.
		listDefault := func(who string) string {
			t.Helper()
			// Both ways a first page is read: in the graph's order (one query with
			// the project) and in a side order, read after the project. The app's
			// own first page is the second: unsorted, it asks for task_rank.
			var names []string
			for _, q := range []string{"/?pageSize=50&pageIndex=0", "/?pageSize=50&pageIndex=0&sorting=" + url.QueryEscape(`[{"id":"task_rank","desc":false}]`)} {
				code, body := w.jfCall(who, projectController.GetProjectTaskList, http.MethodGet, q, map[string]string{"project_uuid": w.project}, nil)
				var got struct {
					DefaultView string `json:"default_view"`
				}
				if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil {
					t.Fatalf("%s reading Website's list %s: %d %.200s", who, q, code, body)
				}
				names = append(names, got.DefaultView)
			}
			if names[0] != names[1] {
				t.Fatalf("Website's list names default %q in its own order, %q sorted by hand", names[0], names[1])
			}
			return names[0]
		}
		if got := listDefault("ben"); got != "" {
			t.Fatalf("Website's list names a default before it has one: %q", got)
		}
		if code := setDefault("ben", board.ID); code != http.StatusForbidden {
			t.Fatalf("ben, a member, setting Website's default: %d, want 403", code)
		}
		if code := setDefault("ana", bens.ID); code != http.StatusNotFound {
			t.Fatalf("Ana making Ben's personal view the default: %d, want 404", code)
		}
		if code := setDefault("ana", board.ID); code != http.StatusOK {
			t.Fatalf("Ana setting Website's default: %d", code)
		}
		second := save("ana", website, "Triage", "project", http.StatusOK)
		if code := setDefault("ana", second.ID); code != http.StatusOK {
			t.Fatalf("Ana moving the default: %d", code)
		}
		_, views, _ := list("ben", website)
		if v := find(views, second.ID); v == nil || !v.IsDefault {
			t.Fatalf("ben's list: %+v; want Triage the default", views)
		}
		if v := find(views, board.ID); v == nil || v.IsDefault {
			t.Fatalf("ben's list: %+v; want one default", views)
		}
		if got := listDefault("ben"); got != second.ID {
			t.Fatalf("Website's list names %q as its default to ben, want Triage %s", got, second.ID)
		}
		// A refused default clears nothing: once a default has moved, Ben's
		// personal view, another project's view and a deleted project view
		// (a stale list's "Make default") are each refused (404), and Triage
		// stays Website's default.
		elsewhere, err := taskViewModel.Save(w.people["ana"], workAccess.ViewScopeProject+uuid.NewString(), "Elsewhere", json.RawMessage(`{}`), "project")
		if err != nil {
			t.Fatalf("another project's view: %v", err)
		}
		gone := save("ana", website, "Gone", "project", http.StatusOK)
		if code, body := call(taskController.DeleteTaskView, "ana", http.MethodPost, "/task/views/delete", map[string]any{"id": gone.ID}); code != http.StatusOK {
			t.Fatalf("Ana deleting Gone: %d %s", code, body)
		}
		for _, refused := range []struct{ name, id string }{{"Ben's personal view", bens.ID}, {"another project's view", elsewhere.Id.String()}, {"a deleted project view", gone.ID}} {
			if code := setDefault("ana", refused.id); code != http.StatusNotFound {
				t.Fatalf("Ana making %s Website's default: %d, want 404", refused.name, code)
			}
			if got := listDefault("ben"); got != second.ID {
				t.Fatalf("Website's list names %q as its default after Ana's refused %s, want Triage %s still", got, refused.name, second.ID)
			}
		}
		if code := setDefault("ana", ""); code != http.StatusOK {
			t.Fatalf("Ana clearing the default: %d", code)
		}
		if got := listDefault("ben"); got != "" {
			t.Fatalf("Website's list still names a default once cleared: %q", got)
		}
	})

	t.Run("the workspace's views are made by its admins and read by its members", func(t *testing.T) {
		company := save("wes", "mine", "Due this week", "workspace", http.StatusOK)
		save("ben", "mine", "Everyone's", "workspace", http.StatusForbidden)
		save("ben", website, "Wide", "workspace", http.StatusForbidden)
		_, views, _ := list("ben", "mine")
		if v := find(views, company.ID); v == nil || v.Rights.Change || v.Rights.Delete {
			t.Fatalf("ben's My Tasks views: %+v; want the workspace's to read only", views)
		}
		if code, _ := call(taskController.DeleteTaskView, "ben", http.MethodPost, "/task/views/delete", map[string]any{"id": company.ID}); code != http.StatusForbidden {
			t.Fatalf("ben deleting the workspace's view: %d, want 403", code)
		}
	})

	t.Run("a view is starred only by someone who may read it, and drops out of Starred when they can't", func(t *testing.T) {
		if _, err := placesBusiness.Add(ctx, person("ben"), placesBusiness.Star, taskViewBusiness.KindTaskView, board.ID, ""); err != nil {
			t.Fatalf("ben starring Website's view: %v", err)
		}
		if _, err := placesBusiness.Add(ctx, person("eve"), placesBusiness.Star, taskViewBusiness.KindTaskView, board.ID, ""); !errors.Is(err, placesBusiness.ErrCantOpen) {
			t.Fatalf("eve starring Website's view: %v; want ErrCantOpen", err)
		}
		items, err := placesBusiness.List(ctx, person("ben"), placesBusiness.Star, "")
		if err != nil || len(items) != 1 || items[0].Title != "Launch board" || items[0].Href != "/app/project/"+strings.ToLower(w.project)+"?view="+board.ID {
			t.Fatalf("ben's Starred: %+v %v; want Launch board opening Website through it", items, err)
		}
		if code, _ := call(taskController.DeleteTaskView, "ana", http.MethodPost, "/task/views/delete", map[string]any{"id": board.ID}); code != http.StatusOK {
			t.Fatalf("Ana deleting her project view: %d", code)
		}
		if items, err := placesBusiness.List(ctx, person("ben"), placesBusiness.Star, ""); err != nil || len(items) != 0 {
			t.Fatalf("ben's Starred after the view went: %+v %v; want it gone", items, err)
		}
	})
}

// Migration 637 goes down and up again over views that were shared: down
// keeps every view (as its owner's), up makes them personal, none default.
func TestTaskViewsSharedMigrationUpDownUp(t *testing.T) {
	read := func(dir string) string {
		t.Helper()
		files, err := filepath.Glob("../../migrations/637_task_views_shared." + dir + ".sql")
		if err != nil || len(files) != 1 {
			t.Fatalf("637's %s file: %v %v", dir, files, err)
		}
		b, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	env := integration.SetupEnv(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := env.PG.Exec(q, args...); err != nil {
			t.Fatalf("%.80s: %v", q, err)
		}
	}
	sam := uuid.New()
	exec(`INSERT INTO users (id, email_id, username, display_name, created_at, updated_at) VALUES ($1, 'sam637@example.test', 'sam637', 'Sam', NOW(), NOW())`, sam)
	scope := "project:" + uuid.NewString()
	exec(`INSERT INTO task_views (user_id, scope, name, state, visibility, is_default) VALUES ($1, $2, 'Board', '{}', 'project', true), ($1, 'mine', 'Week', '{}', 'personal', false)`, sam, scope)
	// The rule holds in the table: no second default, no project view off a project.
	if _, err := env.PG.Exec(`INSERT INTO task_views (user_id, scope, name, state, visibility, is_default) VALUES ($1, $2, 'Other', '{}', 'project', true)`, sam, scope); err == nil {
		t.Fatal("a second default view in one project was kept")
	}
	if _, err := env.PG.Exec(`INSERT INTO task_views (user_id, scope, name, state, visibility) VALUES ($1, 'mine', 'Odd', '{}', 'project')`, sam); err == nil {
		t.Fatal("a project view on My Tasks was kept")
	}
	columns := func() int {
		t.Helper()
		var n int
		if err := env.PG.QueryRow(`SELECT count(*) FROM information_schema.columns WHERE table_name = 'task_views' AND column_name IN ('visibility', 'is_default')`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	views := func() int {
		t.Helper()
		var n int
		if err := env.PG.QueryRow(`SELECT count(*) FROM task_views WHERE user_id = $1`, sam).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	exec(read("down"))
	if columns() != 0 || views() != 2 {
		t.Fatalf("down: %d of the columns left, %d views; want none and both views", columns(), views())
	}
	exec(read("up"))
	var shared int
	if err := env.PG.QueryRow(`SELECT count(*) FROM task_views WHERE user_id = $1 AND (visibility <> 'personal' OR is_default)`, sam).Scan(&shared); err != nil {
		t.Fatal(err)
	}
	if columns() != 2 || views() != 2 || shared != 0 {
		t.Fatal(fmt.Sprintf("up again: %d columns, %d views, %d shared; want both columns, both views, none shared", columns(), views(), shared))
	}
}
