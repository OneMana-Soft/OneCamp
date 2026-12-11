//go:build integration

package business

// Every door that links a task to another (its dependencies, its typed links,
// its parent) asks Work Access for the right to change the task, for every
// kind of person, against a real Postgres and Dgraph with the production
// schema.
// Run: go test -tags=integration ./business/Task/ -run TestEveryTaskLinkDoorAsksForTheChangeRight -v

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	taskDomain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// TestEveryTaskLinkDoorAsksForTheChangeRight is the matrix of every link door
// (a dependency made and taken off, a typed link and a duplicate made and
// taken off, a parent given and taken off) by every kind of person: the
// project's admin and a member change the task, so they link it; a commenter
// and a viewer may not, with a role row and a person row or with the role row
// alone; a guest of the workspace follows the role their grant gives them, and
// one with no grant finds nothing; someone outside the project finds nothing;
// an API token acts as its owner at most a member. A refusal changes nothing.
// A task on a link's other end that the person can't see (of a project they
// aren't in) is not there for them, whoever they are.
func TestEveryTaskLinkDoorAsksForTheChangeRight(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	dg := integration.SetupDgraph(t)
	live := "0001-01-01T00:00:00Z"
	project := uuid.NewString()
	if _, err := env.PG.Exec(`INSERT INTO projects (id, project_name) VALUES ($1, 'Launch')`, project); err != nil {
		t.Fatal(err)
	}

	// Each person: their edge in the project's graph ("admin", "member" or
	// none), their role row ("" for none), and their person row (none, one, or
	// a guest's).
	type person struct {
		edge, role string
		row        string // "", "person", "guest"
	}
	people := map[string]person{
		"admin":               {"admin", "", "person"},
		"member":              {"member", "member", "person"},
		"commenter":           {"member", "commenter", "person"},
		"viewer":              {"member", "viewer", "person"},
		"commenter, row only": {"member", "commenter", ""},
		"viewer, row only":    {"member", "viewer", ""},
		"guest granted edit":  {"member", "member", "guest"},
		"guest granted talk":  {"member", "commenter", "guest"},
		"guest, no grant":     {"", "", "guest"},
		"outsider":            {"", "", "person"},
		"keeper":              {"admin", "", "person"}, // an admin of the second project too
	}
	uuids := map[string]string{}
	var admins, members []map[string]any
	for name, p := range people {
		id := uuid.NewString()
		uuids[name] = id
		node := map[string]any{"uid": "_:" + id, "dgraph.type": "User", "user_uuid": id}
		switch p.edge {
		case "admin":
			admins = append(admins, node)
		case "member":
			members = append(members, node)
		}
		if p.role != "" {
			if _, err := env.PG.Exec(`INSERT INTO project_roles (project_id, user_id, role) VALUES ($1, $2, $3)`, project, id, p.role); err != nil {
				t.Fatal(err)
			}
		}
		if p.row != "" {
			if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, is_external, created_at, updated_at) VALUES ($1, $2, $3, NOW(), NOW())`,
				id, id+"@acme.test", p.row == "guest"); err != nil {
				t.Fatal(err)
			}
		}
	}
	uids := dg.Mutate(t, map[string]any{"uid": "_:p", "dgraph.type": "Project", "project_uuid": project,
		"project_admins": admins, "project_members": members})
	for name, id := range uuids {
		if people[name].edge == "" {
			uids = mergeUIDs(uids, dg.Mutate(t, map[string]any{"uid": "_:" + id, "dgraph.type": "User", "user_uuid": id}))
		}
	}
	user := func(name string) *dgraphStruct.DgraphUser {
		id := uuids[name]
		return &dgraphStruct.DgraphUser{Uid: uids[id], Uuid: id}
	}
	// A second project, which only keeper is in: no one else sees its tasks.
	second := uuid.NewString()
	if _, err := env.PG.Exec(`INSERT INTO projects (id, project_name) VALUES ($1, 'Hiring')`, second); err != nil {
		t.Fatal(err)
	}
	uids = mergeUIDs(uids, dg.Mutate(t, map[string]any{"uid": "_:q", "dgraph.type": "Project", "project_uuid": second,
		"project_admins": []map[string]any{{"uid": user("keeper").Uid}}}))

	// Two fresh tasks for each try: w, the one the door changes, of the
	// project, and o, the other end, of the project too (in "p") or of the
	// second one ("q"); before says how they stand first.
	pair := func(before, in string) (w, o string) {
		t.Helper()
		w, o = uuid.NewString(), uuid.NewString()
		wNode := map[string]any{"uid": "_:w", "dgraph.type": "Task", "task_uuid": w, "task_name": "Build",
			"task_status": "todo", "task_deleted_at": live, "task_project": map[string]any{"uid": uids["p"]}}
		oNode := map[string]any{"uid": "_:o", "dgraph.type": "Task", "task_uuid": o, "task_name": "Design",
			"task_status": "todo", "task_deleted_at": live, "task_project": map[string]any{"uid": uids[in]}}
		tasks := []map[string]any{oNode, wNode}
		switch before {
		case "waits":
			wNode["task_blocked_by"] = []map[string]any{{"uid": "_:o"}}
		case "under":
			wNode["task_parent_task"] = map[string]any{"uid": "_:o"}
		case "holds":
			oNode["task_parent_task"] = map[string]any{"uid": "_:w"}
		case "beneath":
			// o a sub-task, under a task of its own project.
			oNode["task_parent_task"] = map[string]any{"dgraph.type": "Task", "task_uuid": uuid.NewString(), "task_name": "Plan",
				"task_status": "todo", "task_deleted_at": live, "task_project": map[string]any{"uid": uids[in]}}
		case "loose":
			// w in no project, which only its creator (the member) sees.
			delete(wNode, "task_project")
			wNode["task_created_by"] = map[string]any{"uid": user("member").Uid}
			dg.Mutate(t, wNode)
			tasks = tasks[:1]
		}
		// o into its project, w into the project.
		roots := []map[string]any{{"uid": uids[in], "project_tasks": tasks[:1]}}
		if len(tasks) > 1 {
			roots = append(roots, map[string]any{"uid": uids["p"], "project_tasks": tasks[1:]})
		}
		dg.Mutate(t, roots)
		switch before {
		case "relates", "duplicates":
			if err := ChangeLink(ctx, uuid.MustParse(w), LinkAsk{Kind: before, Other: o}, user("keeper")); err != nil {
				t.Fatalf("keeper links %s first: %v", before, err)
			}
		}
		return w, o
	}
	// How w stands to o now: waiting on it, linked to it, under it (as
	// keeper reads it, who sees both projects).
	state := func(w string) string {
		t.Helper()
		resp, err := dgraphInit.DgraphClient.NewReadOnlyTxn().QueryWithVars(ctx,
			`query q($id: string) { t(func: eq(task_uuid, $id)) { uid task_blocked_by { task_uuid } task_parent_task { task_uuid } } }`,
			map[string]string{"$id": w})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			T []struct {
				BlockedBy []struct{} `json:"task_blocked_by"`
				Parent    any        `json:"task_parent_task"`
			} `json:"t"`
		}
		if err := json.Unmarshal(resp.Json, &got); err != nil || len(got.T) != 1 {
			t.Fatalf("read %s: %v %s", w, err, resp.Json)
		}
		links, err := taskDomain.ReadLinks(ctx, w, user("keeper").Uid)
		if err != nil {
			t.Fatal(err)
		}
		return jsonOf(map[string]any{"waits": len(got.T[0].BlockedBy), "under": got.T[0].Parent != nil, "links": len(links)})
	}

	doors := []struct {
		name, before string
		open         func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error
	}{
		{"a dependency made", "", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return AddTaskDependency(ctx, w, o, "", 0, u)
		}},
		{"a dependency taken off", "waits", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return RemoveTaskDependency(ctx, w, o, u)
		}},
		{"a typed link made", "", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return ChangeLink(ctx, uuid.MustParse(w), LinkAsk{Kind: "relates", Other: o}, u)
		}},
		{"a typed link taken off", "relates", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return ChangeLink(ctx, uuid.MustParse(w), LinkAsk{Kind: "relates", Other: o, Remove: true}, u)
		}},
		{"a duplicate marked", "", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return ChangeLink(ctx, uuid.MustParse(w), LinkAsk{Kind: "duplicates", Other: o}, u)
		}},
		{"a duplicate unmarked", "duplicates", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return ChangeLink(ctx, uuid.MustParse(w), LinkAsk{Kind: "duplicates", Other: o, Remove: true}, u)
		}},
		{"a parent given", "", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return Reparent(ctx, uuid.MustParse(w), o, u)
		}},
		{"a parent taken off", "under", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return Reparent(ctx, uuid.MustParse(w), "", u)
		}},
	}
	// Who: a person, through an API token or not; may they change the task;
	// do they see it (a refusal of one they see is ErrNotAllowed; one who
	// doesn't finds nothing, as for a task that isn't there). says is the
	// refusal's words for one who sees it but may not change it.
	const reader = "You can see this task but not change it."
	who := []struct {
		name        string
		token       bool
		allowed, in bool
		says        string
	}{
		{"admin", false, true, true, ""},
		{"admin", true, true, true, ""}, // a token acts as a member at most
		{"member", false, true, true, ""},
		{"commenter", false, false, true, reader},
		{"commenter", true, false, true, reader},
		{"viewer", false, false, true, reader},
		{"commenter, row only", false, false, true, reader},
		{"viewer, row only", false, false, true, reader},
		{"guest granted edit", false, true, true, ""},
		{"guest granted talk", false, false, true, reader},
		{"guest, no grant", false, false, false, ""},
		{"outsider", false, false, false, ""},
	}
	for _, d := range doors {
		for _, p := range who {
			label := d.name + " by " + p.name
			if p.token {
				label += " through a token"
			}
			t.Run(label, func(t *testing.T) {
				w, o := pair(d.before, "p")
				before := state(w)
				c := ctx
				if p.token {
					c = helpers.WithActsThroughToken(ctx)
				}
				err := d.open(c, w, o, user(p.name))
				after := state(w)
				switch {
				case p.allowed && err != nil:
					t.Fatalf("may change the task, so the door opens: %v", err)
				case p.allowed && after == before:
					t.Fatalf("an opened door changes the link: still %s", after)
				case !p.allowed && err == nil:
					t.Fatalf("may not change the task, so the door is refused; it opened (%s -> %s)", before, after)
				case !p.allowed && after != before:
					t.Fatalf("a refusal changes nothing: %s -> %s", before, after)
				case !p.allowed && p.in:
					refusedInWords(t, err, p.says)
				case !p.allowed && !p.in:
					findsNothing(t, err, func() error { return d.open(c, uuid.NewString(), o, user(p.name)) })
				}
			})
		}
	}

	// The dependency door's own checks of its tasks (a sub-task, on either
	// end; a task in no project) come after the see-check: one who sees the
	// tasks gets the check's answer, whether they may change them or not; one
	// who doesn't finds nothing, as for a task that isn't there, so no answer
	// says what a task they can't see is. seenBy is the one person who sees w
	// ("": everyone in the project).
	checks := []struct {
		name, before, seenBy string
		says                 error
	}{
		{"a dependency made for a sub-task", "under", "", ErrDependencySubtask},
		{"a dependency made on a sub-task", "holds", "", ErrDependencySubtask},
		{"a dependency made for a task in no project", "loose", "member", ErrDependencyProject},
	}
	for _, d := range checks {
		for _, p := range who {
			label := d.name + " by " + p.name
			if p.token {
				label += " through a token"
			}
			sees := p.in && (d.seenBy == "" || d.seenBy == p.name && !p.token)
			t.Run(label, func(t *testing.T) {
				w, o := pair(d.before, "p")
				before := state(w)
				c := ctx
				if p.token {
					c = helpers.WithActsThroughToken(ctx)
				}
				add := func(w string) error { return AddTaskDependency(c, w, o, "", 0, user(p.name)) }
				err := add(w)
				switch after := state(w); {
				case err == nil || after != before:
					t.Fatalf("the door's own check refuses, and a refusal changes nothing: %v (%s -> %s)", err, before, after)
				case sees && !errors.Is(err, d.says):
					t.Fatalf("one who sees the tasks is told %q; got %v", d.says, err)
				case !sees:
					findsNothing(t, err, func() error { return add(uuid.NewString()) })
				}
			})
		}
	}

	// The other end in the second project, which no one here sees: every
	// door that reads the other end answers as for one that isn't there (a
	// fresh uuid in its place), whether or not the person may change the
	// task, and whatever the other end is (a task, a sub-task) or the task
	// is (in no project), so no answer says it is there. A dependency taken
	// off and a parent taken off read no other end.
	elsewhere := []struct {
		name, before string
		open         func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error
	}{
		{"a dependency made on a sub-task", "beneath", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return AddTaskDependency(ctx, w, o, "", 0, u)
		}},
		{"a dependency made for a task in no project", "loose", func(ctx context.Context, w, o string, u *dgraphStruct.DgraphUser) error {
			return AddTaskDependency(ctx, w, o, "", 0, u)
		}},
	}
	for _, d := range doors {
		if d.name != "a dependency taken off" && d.name != "a parent taken off" {
			elsewhere = append(elsewhere, d)
		}
	}
	for _, d := range elsewhere {
		for _, p := range who {
			label := d.name + ", the other end in another project, by " + p.name
			if p.token {
				label += " through a token"
			}
			t.Run(label, func(t *testing.T) {
				w, o := pair(d.before, "q")
				before := state(w)
				c := ctx
				if p.token {
					c = helpers.WithActsThroughToken(ctx)
				}
				err := d.open(c, w, o, user(p.name))
				if after := state(w); err == nil || after != before {
					t.Fatalf("one who can't see the other end is refused, and a refusal changes nothing: %v (%s -> %s)", err, before, after)
				}
				findsNothing(t, err, func() error { return d.open(c, w, uuid.NewString(), user(p.name)) })
			})
		}
	}
}

// TestTheTaskEditRightFollowsTheRoleRow is the rule every task edit asks (the
// task's change right and its field groups), as Work Access reads it for a
// project the graph says the person is a member of: their role row decides,
// whether or not they have a person row. A commenter or viewer changes no
// task; a member does.
func TestTheTaskEditRightFollowsTheRoleRow(t *testing.T) {
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatal(err)
	}
	project := uuid.NewString()
	if _, err := env.PG.Exec(`INSERT INTO projects (id, project_name) VALUES ($1, 'Launch')`, project); err != nil {
		t.Fatal(err)
	}
	needs := []workAccess.Need{workAccess.NeedEditTask, workAccess.NeedSetStatus, workAccess.NeedSetDates, workAccess.NeedSetContent}
	for _, c := range []struct {
		name, role string
		personRow  bool
		edits      bool
	}{
		{"commenter, row only", "commenter", false, false},
		{"viewer, row only", "viewer", false, false},
		{"commenter", "commenter", true, false},
		{"viewer", "viewer", true, false},
		{"member, row only", "member", false, true},
		{"member", "member", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			id := uuid.NewString()
			if _, err := env.PG.Exec(`INSERT INTO project_roles (project_id, user_id, role) VALUES ($1, $2, $3)`, project, id, c.role); err != nil {
				t.Fatal(err)
			}
			if c.personRow {
				if _, err := env.PG.Exec(`INSERT INTO users (id, email_id, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`, id, id+"@acme.test"); err != nil {
					t.Fatal(err)
				}
			}
			p := &dgraphStruct.DgraphProject{Uuid: project, IsProjectMember: 1}
			got, err := workAccess.OfMany(ctx, id, []*dgraphStruct.DgraphProject{p})
			if err != nil {
				t.Fatal(err)
			}
			s := got[project]
			for _, n := range needs {
				if can := s.CanOnTask(n, workAccess.TaskFacts{}); can != c.edits {
					t.Errorf("need %v: want %v, got %v (role %q)", n, c.edits, can, s.Role)
				}
			}
		})
	}
}

// refusedInWords fails t unless err, what a door answered a person who sees
// its task but may not change it, is the change rule's refusal
// (ErrNotAllowed) saying words: seeing the task, they are told why not.
func refusedInWords(t *testing.T, err error, words string) {
	t.Helper()
	switch {
	case !errors.Is(err, ErrNotAllowed):
		t.Fatalf("one who sees the task is refused in words (ErrNotAllowed): %v", err)
	case err.Error() != words:
		t.Fatalf("one who sees the task is told %q; got %q", words, err)
	}
}

// findsNothing fails t unless err, what a door answered a person who doesn't
// see its task, is exactly what the same door answers them for a task that
// doesn't exist (absent: the door asked, as the same person, about a fresh
// uuid that names no task): the same error and the same words, and not
// ErrNotAllowed, so the answer never tells them the task is there.
func findsNothing(t *testing.T, err error, absent func() error) {
	t.Helper()
	none := absent()
	switch {
	case none == nil:
		t.Fatalf("a task that doesn't exist is not found; the door opened")
	case errors.Is(err, ErrNotAllowed):
		t.Fatalf("one who doesn't see the task finds nothing; the door refused in words: %v", err)
	case !errors.Is(err, none) || err.Error() != none.Error():
		t.Fatalf("one who doesn't see the task gets what a missing task gets (%q); got %q", none, err)
	}
}

// mergeUIDs is a with b's blank-node uids added.
func mergeUIDs(a, b map[string]string) map[string]string {
	for k, v := range b {
		a[k] = v
	}
	return a
}

// jsonOf is v as JSON, for comparing states.
func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
