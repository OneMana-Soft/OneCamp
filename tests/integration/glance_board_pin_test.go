//go:build integration

package integration_test

// V-1242 C: the project page's glance line reads GET /project/{id}/glance, a
// few bytes, instead of the whole board list. These pin what that rests on:
// the glance's four counts are the ones the board list shows its reader (the
// project's own statuses, done and cancelled, deleted tasks, restricted tasks,
// what waits in triage), counted in the day of the zone the page sends
// (?tz=), and whoever the list refuses, the glance refuses too, with no
// numbers.
// Run: integ_rel.sh <wt> <log> 'TestTheGlanceCountsWhatTheBoardShows'

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dgraph-io/dgo/v230/protos/api"
	"github.com/google/uuid"

	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	triageBusiness "github.com/akashc777/OneCamp/business/Triage"
	projectController "github.com/akashc777/OneCamp/controllers/Project"
	"github.com/akashc777/OneCamp/initializers/dgraphInit"
	"github.com/akashc777/OneCamp/tests/integration"
)

// pinCard is a board card as the glance line counts it.
type pinCard struct {
	UUID string     `json:"task_uuid"`
	Due  *time.Time `json:"task_due_date"`
}

// pinBoard is the board list's answer, as much of it as the glance line read.
type pinBoard struct {
	Data struct {
		Counts     map[string]int `json:"project_column_counts"`
		Done       int            `json:"project_tasks_done_count"`
		Todo       []pinCard      `json:"project_tasks_todo"`
		InProgress []pinCard      `json:"project_tasks_in_progress"`
		Backlog    []pinCard      `json:"project_tasks_backlog"`
		InReview   []pinCard      `json:"project_tasks_in_review"`
	} `json:"data"`
}

// pinGlance is a project's four counts.
type pinGlance struct {
	Open    int `json:"open"`
	Done    int `json:"done"`
	Overdue int `json:"overdue"`
	Week    int `json:"due_this_week"`
}

// counted is what the glance line made of the board in loc's day, as it did
// before it read the glance: open from the columns' counts by their status's
// category (lib/board/columnTotals openTotal), done from the done count, and
// overdue and due this week from the open columns' cards (lib/utils
// projectGlance: a card's day before today, or within seven days of it).
func (b pinBoard) counted(t *testing.T, category map[string]string, now time.Time, loc *time.Location) pinGlance {
	t.Helper()
	g := pinGlance{Done: b.Data.Done}
	for key, n := range b.Data.Counts {
		cat, ok := category[key]
		if !ok {
			cat = key
		}
		if cat != "done" && cat != "canceled" {
			g.Open += n
		}
	}
	day := func(at time.Time) time.Time {
		y, m, d := at.In(loc).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, loc)
	}
	today := day(now)
	week := today.AddDate(0, 0, 7)
	for _, column := range [][]pinCard{b.Data.Todo, b.Data.InProgress, b.Data.Backlog, b.Data.InReview} {
		for _, c := range column {
			if c.Due == nil || c.Due.Year() < 1971 {
				continue
			}
			switch due := day(*c.Due); {
			case due.Before(today):
				g.Overdue++
			case due.Before(week):
				g.Week++
			}
		}
	}
	return g
}

// has is whether the board shows the task, in any open column.
func (b pinBoard) has(task string) bool {
	for _, column := range [][]pinCard{b.Data.Todo, b.Data.InProgress, b.Data.Backlog, b.Data.InReview} {
		for _, c := range column {
			if c.UUID == task {
				return true
			}
		}
	}
	return false
}

func TestTheGlanceCountsWhatTheBoardShows(t *testing.T) {
	env := integration.SetupEnv(t)
	integration.CountPostgres(t, env) // points the server's pool at this database
	integration.StubMqttClient(t)
	dg := integration.SetupDgraph(t)
	s := newWA2Scale(t, env, dg)
	s.addTasks(60)
	ctx := context.Background()
	live := "0001-01-01T00:00:00Z"

	// The project's own statuses: one open (QA, a kind of review), one done.
	qa, shipped := uuid.NewString(), uuid.NewString()
	s.exec(`INSERT INTO task_statuses (id, project_id, name, category, position) VALUES ($1, $3, 'QA', 'inReview', 0), ($2, $3, 'Shipped', 'done', 1)`, qa, shipped, s.project)
	category := map[string]string{qa: "inReview", shipped: "done"}

	// Tasks on the edges of Kolkata's day and week (no daylight saving there):
	// its first minute today and the last minute of its seventh day. Kolkata's
	// day starts 5:30 before UTC's, or 18:30 after it, so one of the two falls
	// on another side of a day or week edge in UTC's day.
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	y, m, d := now.In(kolkata).Date()
	todayK := time.Date(y, m, d, 0, 0, 0, 0, kolkata)
	extra := []struct {
		status, custom string
		due            time.Time
		deleted        bool
	}{
		{"inReview", qa, time.Time{}, false},
		{"inReview", qa, todayK.Add(-time.Minute), false},
		{"done", shipped, time.Time{}, false},
		{"canceled", "", time.Time{}, false},
		{"todo", "", todayK, false},
		{"backlog", "", todayK.AddDate(0, 0, 7).Add(-time.Minute), false},
		{"todo", "", todayK.Add(time.Hour), true},
		{"inReview", qa, todayK.Add(time.Hour), true},
		{"done", "", time.Time{}, true},
	}
	var nodes, onProject []map[string]any
	var ids, deleted []string
	for i, e := range extra {
		id, key := uuid.NewString(), fmt.Sprintf("_:x%d", i)
		node := map[string]any{"uid": key, "dgraph.type": "Task", "task_uuid": id, "task_name": fmt.Sprintf("Edge %d", i),
			"task_status": e.status, "task_priority": "medium", "task_deleted_at": live,
			"task_created_at": now.UTC().Add(-time.Duration(i) * time.Second).Format(time.RFC3339),
			"task_project":    map[string]any{"uid": s.uids["p"]}, "task_created_by": map[string]any{"uid": s.uids["ana"]}}
		if e.custom != "" {
			node["task_custom_status"] = e.custom
		}
		if !e.due.IsZero() {
			node["task_due_date"] = e.due.UTC().Format(time.RFC3339)
		}
		if e.deleted {
			node["task_deleted_at"] = now.UTC().Format(time.RFC3339)
			deleted = append(deleted, id)
		}
		nodes = append(nodes, node)
		onProject = append(onProject, map[string]any{"uid": key})
		ids = append(ids, id)
	}
	s.dg.Mutate(t, append(nodes, map[string]any{"uid": s.uids["p"], "project_tasks": onProject}))
	s.exec(`INSERT INTO tasks (id, project_id, created_by) SELECT unnest($1::uuid[]), $2, $3`, "{"+strings.Join(ids, ",")+"}", s.project, s.people["ana"])

	// Three open tasks kept to the project's admins (Ben may not see them),
	// and one waiting in triage (in no one's lists until it's decided).
	if !s.restrict(3) {
		t.Fatal("no task_restrictions table: this build can't restrict a task")
	}
	v, _ := json.Marshal(true)
	scope := policyBusiness.Scope{Kind: policyBusiness.ScopeProject, ID: s.project}
	if _, err := policyBusiness.Admin.SetIn(ctx, policyBusiness.ProjectsTriage.Key, scope, v, policyBusiness.Changer{UserID: s.people["ana"], Email: "ana@scale.test"}); err != nil {
		t.Fatalf("turning triage on: %v", err)
	}
	waiting := s.tasks[0]
	if held, err := triageBusiness.Hold(ctx, uuid.MustParse(s.project), uuid.MustParse(waiting), triageBusiness.FromAPI, triageBusiness.Requester{}); !held || err != nil {
		t.Fatalf("triage didn't hold the task: %v %v", held, err)
	}

	board := func(who string) pinBoard {
		t.Helper()
		code, out := s.read(who, projectController.GetProjectTaskListForKanban, "")
		if code != http.StatusOK {
			t.Fatalf("%s's board: %d %.300s", who, code, out)
		}
		var b pinBoard
		if err := json.Unmarshal([]byte(out), &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	glance := func(who, tz string) pinGlance {
		t.Helper()
		code, out := s.read(who, projectController.ProjectGlance, "?tz="+tz)
		if code != http.StatusOK {
			t.Fatalf("%s's glance in %s: %d %.300s", who, tz, code, out)
		}
		var g struct {
			Data pinGlance `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &g); err != nil {
			t.Fatal(err)
		}
		return g.Data
	}

	opens := map[string]int{}
	for _, who := range []string{"ana", "ben"} {
		b := board(who)
		if b.has(waiting) {
			t.Fatalf("%s's board shows the task waiting in triage", who)
		}
		for _, id := range deleted {
			if b.has(id) {
				t.Fatalf("%s's board shows a deleted task", who)
			}
		}
		for _, zone := range []struct {
			name string
			loc  *time.Location
		}{{"Asia/Kolkata", kolkata}, {"UTC", time.UTC}} {
			want := b.counted(t, category, now, zone.loc)
			if got := glance(who, zone.name); got != want {
				t.Fatalf("%s's glance in %s is %+v; the board shows %+v", who, zone.name, got, want)
			}
		}
		k, u := glance(who, "Asia/Kolkata"), glance(who, "UTC")
		if k.Overdue == u.Overdue && k.Week == u.Week {
			t.Fatalf("%s's dates counted the same in Kolkata's day and UTC's (%+v): the zone isn't used", who, k)
		}
		opens[who] = b.counted(t, category, now, time.UTC).Open
	}
	if opens["ana"]-opens["ben"] != 3 {
		t.Fatalf("open: ana %d, ben %d; the three restricted tasks should be Ana's alone", opens["ana"], opens["ben"])
	}

	// Ben taken off the project: the board refuses him and so does the glance
	// (Work Access answers a project he can't view as not there), neither
	// with a number.
	if _, err := dgraphInit.DgraphClient.NewTxn().Mutate(ctx, &api.Mutation{CommitNow: true, DelNquads: []byte(fmt.Sprintf(
		"<%s> <project_members> <%s> .\n<%s> <user_projects> <%s> .", s.uids["p"], s.uids["ben"], s.uids["ben"], s.uids["p"]))}); err != nil {
		t.Fatal(err)
	}
	if code, out := s.read("ben", projectController.GetProjectTaskListForKanban, ""); code != http.StatusForbidden || strings.Contains(out, "project_column_counts") {
		t.Fatalf("the board, Ben taken off: %d %.300s", code, out)
	}
	if code, out := s.read("ben", projectController.ProjectGlance, "?tz=Asia/Kolkata"); code != http.StatusNotFound || strings.Contains(out, `"open"`) {
		t.Fatalf("the glance, Ben taken off: %d %.300s", code, out)
	}
	// Ana, still in it, still reads both.
	if got, want := glance("ana", "UTC"), board("ana").counted(t, category, now, time.UTC); got != want {
		t.Fatalf("ana's glance after Ben left: %+v, the board %+v", got, want)
	}
}
