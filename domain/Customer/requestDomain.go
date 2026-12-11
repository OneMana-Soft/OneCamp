package customerDomain

// Customer requests (linear-25): a customer asked for a task, in their own
// words, somewhere a member read it (a channel message, a chat message, a
// comment). Each request is one CustomerRequest node (custreq_*): the task it
// asks for (custreq_task, read back through ~custreq_task), the customer who
// asked (custreq_customer: the uuid of a row of the workspace's Customers
// table, which the tables keep in Postgres), the quote, the source it was
// quoted from, who added it and when. A request is a relation between graph
// entities, so it lives in the graph (the owner's store rule of 2 Dec 2026);
// the customer it names stays a table row, the tables' own store.
//
// One node per customer, task and source (custreq_key), so adding the same
// quote again changes nothing. Removing one stamps custreq_deleted_at and _by;
// adding it again revives the same node. Nothing is ever deleted.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers/dgraphquery"
	"github.com/akashc777/OneCamp/models/dgexec"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// MaxPerTask is how many live requests a task holds: the next one is
// refused, and every read of a task's requests stops there.
const MaxPerTask = 500

// requestLive keeps the live CustomerRequest nodes: a live request's
// custreq_deleted_at is the zero time.
var requestLive = "type(CustomerRequest) AND " + dgraphquery.Live("custreq_deleted_at")

// ErrFull is a task that holds MaxPerTask live requests already.
var ErrFull = errors.New("customers: the task holds as many requests as it can")

// ErrNoTask is a task that isn't a live task of a live project.
var ErrNoTask = errors.New("customers: that task isn't there")

// requestKey names a request's node: one per customer, task and source. Pure.
func requestKey(customer, task, sourceKind, sourceID string) string {
	return strings.ToLower(customer) + ":" + strings.ToLower(task) + ":" + sourceKind + ":" + strings.ToLower(sourceID)
}

// Add is one request to add: Key's parts, the quote and the source's link.
type Add struct {
	Customer, Task, SourceKind, SourceID, SourceLink, Quote string
}

// addQuery reads, in the add's transaction, the request's node by its key
// and the task it asks for (a live Task node of a live project), with how
// many live requests the task holds.
var addQuery = fmt.Sprintf(`query q($k: string, $t: string) {
	r(func: eq(custreq_key, $k), first: 1) @filter(type(CustomerRequest)) {
		uid custreq_uuid custreq_deleted_at custreq_task { task_uuid }
	}
	t(func: eq(task_uuid, $t), first: 1) @filter(type(Task) AND %s) {
		uid
		task_project @filter(type(Project) AND %s) { uid }
		held: count(~custreq_task @filter(%s))
	}
}`, dgraphStruct.TASK_LIVE_FILTER, dgraphquery.Live("project_deleted_at"), requestLive)

type addRead struct {
	R []struct {
		Uid       string     `json:"uid"`
		UUID      string     `json:"custreq_uuid"`
		DeletedAt *time.Time `json:"custreq_deleted_at"`
		Task      *struct {
			Uuid string `json:"task_uuid"`
		} `json:"custreq_task"`
	} `json:"r"`
	T []struct {
		Uid     string `json:"uid"`
		Project *struct {
			Uid string `json:"uid"`
		} `json:"task_project"`
		Held int `json:"held"`
	} `json:"t"`
}

// AddRequest adds a, as the person whose graph uid is by, in one
// transaction, and answers the request's uuid and whether anything changed:
// a live request with a's key is answered as it is; a removed one is revived
// with a's quote. The task must be a live task of a live project (ErrNoTask)
// holding fewer than MaxPerTask live requests (ErrFull). The caller has
// already decided the person may add it (business/Customer).
func AddRequest(ctx context.Context, a Add, by string) (string, bool, error) {
	key := requestKey(a.Customer, a.Task, a.SourceKind, a.SourceID)
	var id string
	changed := false
	err := dgexec.InTxn(ctx, func(tx *dgexec.Txn) error {
		id, changed = "", false
		got, err := dgexec.ReadIn[addRead](tx, addQuery, map[string]string{"$k": key, "$t": a.Task})
		if err != nil {
			return err
		}
		if len(got.T) == 0 || got.T[0].Project == nil {
			return ErrNoTask
		}
		task := got.T[0]
		now := time.Now().UTC()
		me := map[string]any{"uid": by}
		var set map[string]any
		var muts []dgexec.Mutation
		if len(got.R) > 0 {
			n := got.R[0]
			// A node is only ever taken to be this request when it asks for
			// this task (MayChange: its type, by the read's filter, and its
			// end).
			if n.Task == nil || !strings.EqualFold(n.Task.Uuid, a.Task) {
				return ErrNoTask
			}
			id = n.UUID
			if n.DeletedAt == nil || n.DeletedAt.Year() <= 1970 {
				return nil
			}
			if task.Held >= MaxPerTask {
				return ErrFull
			}
			// The same node, live again, with the quote as now given:
			// custreq_deleted_at decides whether it is live, and
			// custreq_deleted_by stays as who last took it off.
			set = map[string]any{"uid": n.Uid, "custreq_deleted_at": time.Time{}, "custreq_quote": a.Quote,
				"custreq_source_link": a.SourceLink, "custreq_created_by": me, "custreq_created_at": now}
		} else {
			if task.Held >= MaxPerTask {
				return ErrFull
			}
			id = uuid.NewString()
			set = map[string]any{"uid": "_:req", "dgraph.type": "CustomerRequest", "custreq_uuid": id, "custreq_key": key,
				"custreq_customer": strings.ToLower(a.Customer), "custreq_quote": a.Quote, "custreq_source_kind": a.SourceKind,
				"custreq_source_id": strings.ToLower(a.SourceID), "custreq_source_link": a.SourceLink,
				"custreq_task": map[string]any{"uid": task.Uid}, "custreq_created_by": me, "custreq_created_at": now,
				"custreq_deleted_at": time.Time{}}
		}
		// The task is stamped, so two adds on one task conflict and the cap
		// holds.
		muts = append(muts, dgexec.Mutation{Set: []map[string]any{set, {"uid": task.Uid, "task_updated_at": now}}})
		if _, err := tx.Mutate("", nil, muts...); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return id, changed, err
}

// Request is one live request as read: its customer (a row's uuid), quote,
// source, who added it and when; and, read by id, the task it asks for.
type Request struct {
	UUID       string                   `json:"custreq_uuid"`
	Customer   string                   `json:"custreq_customer"`
	Quote      string                   `json:"custreq_quote"`
	SourceKind string                   `json:"custreq_source_kind"`
	SourceID   string                   `json:"custreq_source_id"`
	SourceLink string                   `json:"custreq_source_link"`
	CreatedAt  time.Time                `json:"custreq_created_at"`
	CreatedBy  *dgraphStruct.DgraphUser `json:"custreq_created_by"`
	Task       *dgraphStruct.DgraphTask `json:"custreq_task"`
}

// requestFields is what a read takes of a request and its adder. A task's
// requests are read from the task, so none carries it again.
var requestFields = `custreq_uuid custreq_customer custreq_quote custreq_source_kind custreq_source_id custreq_source_link custreq_created_at
		custreq_created_by { uid user_uuid user_name user_full_name user_profile_object_key }`

// taskFields is what the task rule (business/WorkAccess JudgeTasks) decides
// a task by, for reader $u.
var taskFields = `uid task_uuid task_deleted_at
		task_project { uid project_uuid project_name project_deleted_at
			project_is_member: count(project_members @filter(uid($u)))
			project_is_admin: count(project_admins @filter(uid($u))) }
		task_assignee @filter(` + dgraphquery.Live("user_deleted_at") + `) { uid user_uuid }
		task_created_by { uid user_uuid }`

// taskRequestsQuery reads task $t's live requests, newest first, at most
// MaxPerTask.
var taskRequestsQuery = fmt.Sprintf(`query q($t: string) {
	q(func: eq(task_uuid, $t), first: 1) @filter(type(Task) AND %s) {
		reqs: ~custreq_task @filter(%s) (orderdesc: custreq_created_at, first: %d) { %s }
	}
}`, dgraphStruct.TASK_LIVE_FILTER, requestLive, MaxPerTask, requestFields)

// TaskRequests is the task's live requests, newest first, at most
// MaxPerTask. The caller decides who may read them.
func TaskRequests(ctx context.Context, task string) ([]Request, error) {
	got, err := dgexec.Read[struct {
		Q []struct {
			Reqs []Request `json:"reqs"`
		} `json:"q"`
	}](ctx, taskRequestsQuery, map[string]string{"$t": task})
	if err != nil || len(got.Q) == 0 {
		return nil, err
	}
	return got.Q[0].Reqs, nil
}

// requestByIDQuery reads request $r, live, with its task's uuid.
var requestByIDQuery = fmt.Sprintf(`query q($r: string) {
	q(func: eq(custreq_uuid, $r), first: 1) @filter(%s) { uid %s custreq_task { task_uuid } }
}`, requestLive, requestFields)

// RequestByID is the live request id, or nil, with its task's uuid.
func RequestByID(ctx context.Context, id string) (*Request, string, error) {
	got, err := dgexec.Read[struct {
		Q []struct {
			Uid string `json:"uid"`
			Request
		} `json:"q"`
	}](ctx, requestByIDQuery, map[string]string{"$r": id})
	if err != nil || len(got.Q) == 0 {
		return nil, "", err
	}
	return &got.Q[0].Request, got.Q[0].Uid, nil
}

// removeQuery reads request $r's node in the removal's transaction.
var removeQuery = fmt.Sprintf(`query q($r: string) {
	q(func: eq(custreq_uuid, $r), first: 1) @filter(%s) { uid custreq_task { uid task_uuid } }
}`, requestLive)

// RemoveRequest stamps the live request id removed by the person whose graph
// uid is by, when it still asks for task, and reports whether it did. The
// caller has decided they may.
func RemoveRequest(ctx context.Context, id, task, by string) (bool, error) {
	changed := false
	err := dgexec.InTxn(ctx, func(tx *dgexec.Txn) error {
		changed = false
		got, err := dgexec.ReadIn[struct {
			Q []struct {
				Uid  string `json:"uid"`
				Task *struct {
					Uid  string `json:"uid"`
					Uuid string `json:"task_uuid"`
				} `json:"custreq_task"`
			} `json:"q"`
		}](tx, removeQuery, map[string]string{"$r": id})
		if err != nil || len(got.Q) == 0 {
			return err
		}
		n := got.Q[0]
		if n.Task == nil || !strings.EqualFold(n.Task.Uuid, task) {
			return nil
		}
		now := time.Now().UTC()
		set := []map[string]any{{"uid": n.Uid, "custreq_deleted_at": now, "custreq_deleted_by": map[string]any{"uid": by}},
			{"uid": n.Task.Uid, "task_updated_at": now}}
		if _, err := tx.Mutate("", nil, dgexec.Mutation{Set: set}); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// Asked is one task as a demand read takes it: the task, read for the
// reader, and the customers (row uuids) of its live requests, at most
// MaxPerTask, as often as each asked.
type Asked struct {
	Task      *dgraphStruct.DgraphTask
	Customers []string
}

// demandQuery reads tasks %s's live requests' customers, each task with what
// the task rule decides by, for reader $u. Only the task list goes in through
// Sprintf: the live filters are written into the text, where the soft-delete
// guard reads them.
var demandQuery = `query q($u: string) {
	q(func: eq(task_uuid, [%s])) @filter(type(Task) AND ` + dgraphStruct.TASK_LIVE_FILTER + `) {
		` + taskFields + `
		reqs: ~custreq_task @filter(` + requestLive + `) (first: ` + strconv.Itoa(MaxPerTask) + `) { custreq_customer }
	}
}`

// Demand is, for each of tasks (by lower-case uuid), the task and its live
// requests' customers, in one query; a task that isn't there is left out.
// The caller decides who may see each task, and what of it.
func Demand(ctx context.Context, tasks []string, reader string) (map[string]Asked, error) {
	list := dgraphquery.UUIDList(tasks)
	if list == "" {
		return map[string]Asked{}, nil
	}
	got, err := dgexec.Read[struct {
		Q []struct {
			dgraphStruct.DgraphTask
			Reqs []struct {
				Customer string `json:"custreq_customer"`
			} `json:"reqs"`
		} `json:"q"`
	}](ctx, fmt.Sprintf(demandQuery, list), map[string]string{"$u": reader})
	if err != nil {
		return nil, err
	}
	out := make(map[string]Asked, len(got.Q))
	for i := range got.Q {
		t := got.Q[i].DgraphTask
		a := Asked{Task: &t}
		for _, r := range got.Q[i].Reqs {
			a.Customers = append(a.Customers, r.Customer)
		}
		out[strings.ToLower(t.Uuid)] = a
	}
	return out, nil
}
