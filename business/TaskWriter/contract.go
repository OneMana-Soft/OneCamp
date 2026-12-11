// Package business (TaskWriter) is the Task Writer
// (design/projects-vs-asana-jira/PROGRAM.md §4.2 #87 and PJ1; A3 builds it):
// the one way a task changes, from any source — the app, the public API,
// MCP, agents, GitHub, imports, forms, rules, Slack and email. Each change is
// validated, versioned per field, authorised once through Work Access, and
// written with its numbered entry in the Work Change Log (#88).
//
// DAY 0. Apply makes today's changes the way today's handlers make them: the
// person must be able to change the task, or for a deletion delete it
// (business/Task TaskFor, Work Access's one check), and each op is the
// business function its handler calls. Only the ops whose whole rule already lives in those functions are
// here: status, estimate, rank, delete and restore, and the three rules make
// (package 9, R1): priority (one of the priorities, or none), assignee (a project
// member, or nobody) and due (a time, or none), whose handlers' checks moved
// here; and parent (jira-01 J-H), the work hierarchy's one change: the task
// goes under an epic or a task at the top, or out to the top
// (business/Task Reparent); and relation, a typed link to another task
// (relates, duplicates, clones; business/Task ChangeLink), never "blocks",
// which is a dependency. The others answer
// ErrUnavailable, because their rules still live in the handlers
// (controllers/Task), and a copy here would be a second rule: A3 moves them
// behind this interface and makes the handlers thin adapters over it.
// Versions are ignored and nothing is logged yet. Nothing calls Apply, so
// nothing changes by its existing.
package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	principalBusiness "github.com/akashc777/OneCamp/business/Principal"
	projectBusiness "github.com/akashc777/OneCamp/business/Project"
	taskBusiness "github.com/akashc777/OneCamp/business/Task"
	taskPriority "github.com/akashc777/OneCamp/business/TaskPriority"
	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/models/taskread"
	"github.com/google/uuid"
)

// OpKind is what one op changes. Append-only after A3 merges (ops.go).
type OpKind string

const (
	OpName        OpKind = "name"
	OpDescription OpKind = "description"
	OpStatus      OpKind = "status"
	OpAssignee    OpKind = "assignee"
	OpPriority    OpKind = "priority"
	OpTags        OpKind = "tags"
	OpStart       OpKind = "start"
	OpDue         OpKind = "due"
	OpEstimate    OpKind = "estimate"
	OpField       OpKind = "field"
	OpParent      OpKind = "parent"
	OpRelation    OpKind = "relation"
	OpRank        OpKind = "rank"
	OpCycle       OpKind = "cycle"
	OpProject     OpKind = "project"
	OpDelete      OpKind = "delete"
	OpRestore     OpKind = "restore"
)

// Op is one change to a task: its kind and its new value, as JSON (a status's
// key or name, an estimate's minutes).
type Op struct {
	Kind  OpKind          `json:"op"`
	Value json.RawMessage `json:"value,omitempty"`
}

// Change is what one op did, for the change log A3 writes (sequence, actor,
// source and the field's versions come with it). Day 0 names the op only.
type Change struct {
	Op OpKind `json:"op"`
}

// Writer changes tasks.
type Writer interface {
	// Apply makes ops to the task, in order, as who. baseVersion is the
	// version the person saw (A3 refuses a stale one with the current value).
	Apply(ctx context.Context, who *userModels.UserInfo, taskID uuid.UUID, ops []Op, baseVersion int64) (*dgraphStruct.DgraphTask, []Change, error)
}

// ErrUnavailable is an op the default doesn't make yet: A3 brings it.
var ErrUnavailable = errors.New("tasks: that change isn't available here yet")

// ErrBadValue is an op whose value isn't one its kind takes.
var ErrBadValue = errors.New("tasks: that value doesn't fit")

// ErrNotInProject is an assignee who isn't in the task's project.
var ErrNotInProject = errors.New("tasks: that person isn't in the task's project")

// Tasks is the writer every source calls.
var Tasks Writer = todaysWrites{}

// Seams for tests: today's check and business functions.
var (
	taskFor      = taskBusiness.TaskForAll
	setStatus    = taskBusiness.UpdateTaskStatusByTaskUUID
	setEstimate  = taskBusiness.UpdateTaskEstimate
	deleteTask   = taskBusiness.ArchiveTaskByTaskUUID
	restoreTask  = taskBusiness.UnArchiveTaskByTaskUUID
	setPriority  = taskBusiness.UpdateTaskPriorityByTaskUUID
	setAssignee  = taskBusiness.UpdateTaskAssigneeByTaskUUID
	unseeing     = taskBusiness.Unseeing
	setDates     = taskBusiness.UpdateTaskDates
	isMember     = projectBusiness.HasMember
	personByUUID = userDomain.GetDgraphUserInfoByUUID
	reorder      = taskBusiness.Reorder
	setParent    = taskBusiness.Reparent
	setRelation  = taskBusiness.ChangeLink
)

// todaysWrites makes the ops today's handlers make, with their check.
type todaysWrites struct{}

// made is the ops the default makes.
var made = map[OpKind]bool{OpStatus: true, OpEstimate: true, OpDelete: true, OpRestore: true,
	OpRank: true, OpPriority: true, OpAssignee: true, OpDue: true, OpParent: true, OpRelation: true}

// prepared is an op's value read and checked before anything is changed.
type prepared struct {
	priority string
	assignee *dgraphStruct.DgraphUser // nil: nobody
	due      time.Time                // zero: none
	parent   string                   // a task's uuid; "": the top
	link     taskBusiness.LinkAsk
}

// prepare reads the values of the ops whose checks don't need the task.
func prepare(op Op) (prepared, error) {
	var p prepared
	switch op.Kind {
	case OpPriority:
		// "" is No priority: it takes the priority off.
		if json.Unmarshal(op.Value, &p.priority) != nil || !taskPriority.IsOrNone(p.priority) {
			return p, fmt.Errorf("%w: a priority is urgent, high, medium, low or none", ErrBadValue)
		}
	case OpDue:
		var s *string
		if json.Unmarshal(op.Value, &s) != nil {
			return p, fmt.Errorf("%w: a due date is a time or null", ErrBadValue)
		}
		if s != nil && *s != "" {
			t, err := time.Parse(time.RFC3339, *s)
			if err != nil {
				return p, fmt.Errorf("%w: a due date is a time or null", ErrBadValue)
			}
			p.due = t
		}
	case OpAssignee:
		var s string
		if json.Unmarshal(op.Value, &s) != nil {
			return p, fmt.Errorf("%w: an assignee is a person's id or empty", ErrBadValue)
		}
		if s != "" {
			if _, err := uuid.Parse(s); err != nil {
				return p, fmt.Errorf("%w: an assignee is a person's id or empty", ErrBadValue)
			}
			p.assignee = &dgraphStruct.DgraphUser{Uuid: s}
		}
	case OpParent:
		var s string
		if json.Unmarshal(op.Value, &s) != nil {
			return p, fmt.Errorf("%w: a parent is a task's id or empty", ErrBadValue)
		}
		if s != "" {
			id, err := uuid.Parse(s)
			if err != nil {
				return p, fmt.Errorf("%w: a parent is a task's id or empty", ErrBadValue)
			}
			p.parent = id.String()
		}
	case OpRelation:
		var v struct {
			Kind      string `json:"kind"`
			Task      string `json:"task"`
			Direction string `json:"direction"`
			Remove    bool   `json:"remove"`
		}
		if json.Unmarshal(op.Value, &v) != nil {
			return p, fmt.Errorf("%w: a link is {kind, task, direction, remove}", ErrBadValue)
		}
		if err := taskBusiness.LinkKind(v.Kind); err != nil {
			return p, err
		}
		id, err := uuid.Parse(v.Task)
		if err != nil {
			return p, fmt.Errorf("%w: a link names a task by its id", ErrBadValue)
		}
		if v.Direction != "in" {
			v.Direction = "out"
		}
		p.link = taskBusiness.LinkAsk{Kind: v.Kind, Other: id.String(), Direction: v.Direction, Remove: v.Remove}
	}
	return p, nil
}

// needsOf is what ops ask of Work Access, each need once, in their order: a
// status, the dates, the assignee and a field's value their own needs (a
// task's assignee who comments may make them), a deletion or a restore a
// deletion (only the tasks a member made), its planning and its content
// theirs (a project's field rules may keep each, asana-14), anything else a
// change. Pure.
func needsOf(ops []Op) []workAccess.Need {
	if len(ops) == 0 {
		return []workAccess.Need{workAccess.NeedEditTask}
	}
	var out []workAccess.Need
	seen := map[workAccess.Need]bool{}
	for _, op := range ops {
		n := workAccess.NeedEditTask
		switch op.Kind {
		case OpStatus:
			n = workAccess.NeedSetStatus
		case OpStart, OpDue:
			n = workAccess.NeedSetDates
		case OpAssignee:
			n = workAccess.NeedSetAssignee
		case OpField:
			n = workAccess.NeedSetFields
		case OpPriority, OpTags, OpEstimate, OpCycle:
			n = workAccess.NeedSetPlan
		case OpName, OpDescription:
			n = workAccess.NeedSetContent
		case OpDelete, OpRestore:
			n = workAccess.NeedDeleteTask
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func (todaysWrites) Apply(ctx context.Context, who *userModels.UserInfo, taskID uuid.UUID, ops []Op, _ int64) (*dgraphStruct.DgraphTask, []Change, error) {
	if who == nil {
		return nil, nil, taskBusiness.ErrTaskNotVisible
	}
	// Every op is one the default makes, with a value it takes, or none is
	// made.
	values := make([]prepared, len(ops))
	for i, op := range ops {
		if !made[op.Kind] {
			return nil, nil, fmt.Errorf("%w: %s", ErrUnavailable, op.Kind)
		}
		p, err := prepare(op)
		if err != nil {
			return nil, nil, err
		}
		values[i] = p
	}
	// One check for the batch, on one read: each op's own need.
	task, _, err := taskFor(ctx, taskID, who, needsOf(ops)...)
	if err != nil {
		return nil, nil, err
	}
	// An assignee is someone in the task's project who can be given work
	// (their account isn't deactivated: the refusal says so by name) and who
	// may see the task (its restriction may keep one of its people out),
	// checked for them all before anything changes.
	projectID := ""
	if task != nil && task.Project != nil {
		projectID = task.Project.Uuid
	}
	for i := range values {
		a := values[i].assignee
		if a == nil {
			continue
		}
		ok, err := isMember(ctx, a.Uuid, projectID)
		if err != nil {
			return task, nil, err
		}
		if !ok {
			return task, nil, ErrNotInProject
		}
		person, err := personByUUID(ctx, a.Uuid)
		if err != nil || person == nil {
			return task, nil, ErrNotInProject
		}
		if err = principalBusiness.Unassignable(person, principalBusiness.Assigned); err != nil {
			return task, nil, err
		}
		// One of its people may still be one its restriction keeps out.
		if err = unseeing(ctx, taskID.String(), task, person); err != nil {
			return task, nil, err
		}
		values[i].assignee = person
	}
	me := &who.UserDgraphInfo
	// A parent or a link's other task is read as who: one they can't see is
	// not there.
	asWho := taskread.ActingAs(ctx, *who)
	changes := make([]Change, 0, len(ops))
	for i, op := range ops {
		var err error
		switch op.Kind {
		case OpStatus:
			var status string
			if json.Unmarshal(op.Value, &status) != nil || status == "" {
				return task, changes, fmt.Errorf("%w: a status is its key or name", ErrBadValue)
			}
			err = setStatus(ctx, taskID, status, task, me)
		case OpEstimate:
			var minutes int
			if json.Unmarshal(op.Value, &minutes) != nil {
				return task, changes, fmt.Errorf("%w: an estimate is whole minutes", ErrBadValue)
			}
			err = setEstimate(ctx, taskID, minutes, task, me)
		case OpRank:
			// Its place in the project's one order (business/Task Reorder),
			// between the tasks named; either may be "" at an end.
			var place struct {
				Before string `json:"before"`
				After  string `json:"after"`
			}
			if json.Unmarshal(op.Value, &place) != nil {
				return task, changes, fmt.Errorf("%w: a place is {before, after}", ErrBadValue)
			}
			project := ""
			if task != nil && task.Project != nil {
				project = task.Project.Uuid
			}
			err = reorder(ctx, project, []*dgraphStruct.DgraphTask{{Uuid: taskID.String()}}, place.Before, place.After)
		case OpDelete:
			err = deleteTask(ctx, taskID, task, me)
		case OpRestore:
			err = restoreTask(ctx, taskID, task, me)
		case OpPriority:
			err = setPriority(ctx, taskID, values[i].priority, task, me)
		case OpAssignee:
			old := ""
			if task.Assignee != nil {
				old = task.Assignee.Uid
			}
			err = setAssignee(ctx, taskID, values[i].assignee, old, task.Uid, task, me)
		case OpDue:
			due := values[i].due
			err = setDates(ctx, taskID, taskBusiness.TaskDates{Due: &due}, task, me)
		case OpParent:
			err = setParent(asWho, taskID, values[i].parent, me)
		case OpRelation:
			err = setRelation(asWho, taskID, values[i].link, me)
		}
		if err != nil {
			return task, changes, err
		}
		changes = append(changes, Change{Op: op.Kind})
	}
	return task, changes, nil
}
