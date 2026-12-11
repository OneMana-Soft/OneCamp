package business

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	domain "github.com/akashc777/OneCamp/domain/Task"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// The doors that change only a task's status, a to-do ticked in a doc
// (SetTodoDone) and a tied thread closed (markTaskDone), ask for a status
// change (P1-A): the commenter who is the task's assignee changes hers there
// as she does in its panel; on another's task, and as a viewer, nothing
// changes.
func TestTheStatusDoorsLetTheAssigneeWorkHerOwnTask(t *testing.T) {
	doors := map[string]func() error{
		"a to-do ticked in a doc": func() error {
			return SetTodoDone(context.Background(), syncUser, syncDoc.String(), syncTask.String(), true)
		},
		"a tied thread closed": func() error {
			return markTaskDone(context.Background(), syncUser, syncTask.String(), true)
		},
	}
	cases := []struct {
		name, role, assignee string
		allowed              bool
	}{
		{"her own task, as its commenter assignee", "commenter", syncUser.UserDgraphInfo.Uid, true},
		{"another's task, as its project's commenter", "commenter", "0x2", false},
		{"her own task, as a viewer", "viewer", syncUser.UserDgraphInfo.Uid, false},
	}
	for door, act := range doors {
		for _, c := range cases {
			t.Run(door+": "+c.name, func(t *testing.T) {
				w := newWorld(t)
				readTask = func(context.Context, string, string) (*dgraphStruct.DgraphTask, error) {
					return &dgraphStruct.DgraphTask{Uuid: syncTask.String(), Assignee: &dgraphStruct.DgraphUser{Uid: c.assignee},
						Project: &dgraphStruct.DgraphProject{Uuid: syncProj.String(), IsProjectMember: 1}}, nil
				}
				standsAs(t, syncProj, c.role)
				err := act()
				if c.allowed && (err != nil || !reflect.DeepEqual(w.written, []string{dgraphStruct.TASK_STATUS_DONE})) {
					t.Fatalf("her task's status: %v, wrote %v", err, w.written)
				}
				if !c.allowed && (!errors.Is(err, ErrNotAllowed) || len(w.written) != 0) {
					t.Fatalf("refused, nothing written: %v, wrote %v", err, w.written)
				}
			})
		}
	}
}

// A commenter who is a task's assignee moves it on the timeline and the
// workload (P1-A: its dates are hers to set), where the web always asks to
// push what waits on it. What waits on it she can't change by hand, so it
// stays put: the answer a member gets when what waits isn't theirs to change
// (pinned). On another's task, and as a viewer, nothing moves.
func TestTheAssigneeMovesHerOwnTaskAndPushesNothingSheCantChange(t *testing.T) {
	loc := time.UTC
	const mine = "7a5c0000-0000-4000-8000-00000000000a" // a, which b (then c) and d wait on
	cora := &dgraphStruct.DgraphUser{Uid: "0x7", Uuid: uuid.NewString()}
	commenter := workAccess.Standing{ProjectUUID: "p", Role: workAccess.RoleCommenter, EditWho: workAccess.EditMembers}
	viewer := workAccess.Standing{ProjectUUID: "p", Role: workAccess.RoleViewer, EditWho: workAccess.EditMembers}
	member := workAccess.Standing{ProjectUUID: "p", Role: workAccess.RoleMember, EditWho: workAccess.EditMembers}
	move := func(t *testing.T, judge func(*dgraphStruct.DgraphTask) workAccess.Verdict) (wrote []string, shifted []ShiftedTask, err error) {
		a, b, c, d := chainOf(loc)
		stubShift(t, []*dgraphStruct.DgraphTask{a, b, c, d}, nil)
		shiftSeams.judge = func(_ context.Context, _, _ string, ts ...*dgraphStruct.DgraphTask) (map[string]workAccess.Verdict, error) {
			out := map[string]workAccess.Verdict{}
			for _, x := range ts {
				out[strings.ToLower(x.Uuid)] = judge(x)
			}
			return out, nil
		}
		shiftSeams.commit = func(_ context.Context, _ []uuid.UUID, _ time.Time, ws []*dgraphStruct.DgraphTask, _ []domain.MoveGuard) error {
			for _, w := range ws {
				wrote = append(wrote, w.Uid)
			}
			return nil
		}
		shiftSeams.after = func(context.Context, []movedTask, *dgraphStruct.DgraphUser) {}
		shifted, err = MoveTaskDates(context.Background(), a, TaskDates{Due: at(loc, 2026, 10, 12, 9)}, loc, cora)
		return wrote, shifted, err
	}
	hers := func(s workAccess.Standing) func(*dgraphStruct.DgraphTask) workAccess.Verdict {
		return func(x *dgraphStruct.DgraphTask) workAccess.Verdict {
			return workAccess.VerdictOf(s, workAccess.TaskFacts{Assignee: x.Uuid == mine})
		}
	}

	wrote, shifted, err := move(t, hers(commenter))
	if err != nil || !reflect.DeepEqual(wrote, []string{"0x1"}) || len(shifted) != 0 {
		t.Fatalf("her task moves alone: wrote %v, shifted %d, %v", wrote, len(shifted), err)
	}
	asMember, shiftedForMember, err := move(t, func(x *dgraphStruct.DgraphTask) workAccess.Verdict {
		if x.Uuid == mine {
			return workAccess.VerdictOf(member, workAccess.TaskFacts{})
		}
		return workAccess.VerdictOf(viewer, workAccess.TaskFacts{})
	})
	if err != nil || !reflect.DeepEqual(asMember, wrote) || len(shiftedForMember) != 0 {
		t.Fatalf("a member's answer differs: wrote %v, shifted %d, %v", asMember, len(shiftedForMember), err)
	}
	for name, judge := range map[string]func(*dgraphStruct.DgraphTask) workAccess.Verdict{
		"another's task, as its project's commenter": func(*dgraphStruct.DgraphTask) workAccess.Verdict {
			return workAccess.VerdictOf(commenter, workAccess.TaskFacts{})
		},
		"her own task, as a viewer": hers(viewer),
	} {
		if wrote, _, err := move(t, judge); !errors.Is(err, ErrNotAllowed) || len(wrote) != 0 {
			t.Errorf("%s: refused, nothing written: wrote %v, %v", name, wrote, err)
		}
	}
}

// standsAs gives the person a role row in project as Postgres holds it: Work
// Access lowers their place in the graph (a member) to what their row says (a
// commenter, a viewer) in one read of project_roles. This database answers
// that read, and every other with no rows.
func standsAs(t *testing.T, project uuid.UUID, role string) {
	t.Helper()
	old := postgresInit.DBConn
	t.Cleanup(func() { postgresInit.DBConn = old })
	postgresInit.DBConn = &postgresInit.DB{SqlDB: sql.OpenDB(roleRow{project.String(), role}), DBTimeout: time.Second}
}

type roleRow struct{ project, role string }

func (r roleRow) Connect(context.Context) (driver.Conn, error) { return r, nil }
func (r roleRow) Driver() driver.Driver                        { return r }
func (r roleRow) Open(string) (driver.Conn, error)             { return r, nil }
func (r roleRow) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("no statements") }
func (r roleRow) Close() error                                 { return nil }
func (r roleRow) Begin() (driver.Tx, error)                    { return nil, errors.New("no transactions") }
func (r roleRow) CheckNamedValue(*driver.NamedValue) error     { return nil }
func (r roleRow) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (r roleRow) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "project_roles") && strings.Contains(q, "work_roles") {
		// The standing's read: the role and its live custom role (none
		// here) in the same statement.
		return &rowsOf{cols: []string{"project_id", "role", "id", "name", "adds", "guest"}, rows: [][]driver.Value{{r.project, r.role, nil, nil, nil, false}}}, nil
	}
	if strings.Contains(q, "project_roles") {
		return &rowsOf{cols: []string{"project_id", "role", "guest"}, rows: [][]driver.Value{{r.project, r.role, false}}}, nil
	}
	return &rowsOf{}, nil
}

type rowsOf struct {
	cols []string
	rows [][]driver.Value
}

func (r *rowsOf) Columns() []string { return r.cols }
func (r *rowsOf) Close() error      { return nil }
func (r *rowsOf) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}
