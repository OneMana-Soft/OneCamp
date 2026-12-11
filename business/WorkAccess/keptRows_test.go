package business

import (
	"context"
	roleModel "github.com/akashc777/OneCamp/models/postgres/ProjectRole"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	restrictionModel "github.com/akashc777/OneCamp/models/postgres/TaskRestriction"
	"github.com/akashc777/OneCamp/models/taskread"
	taskReadGeneration "github.com/akashc777/OneCamp/models/taskread/generation"
	"github.com/google/uuid"
)

// keptRowsWorld is a reading request (a GET: Install, then Cacheable) in which
// me is a member of project p and task x is open until restrict is called,
// which restricts it (nobody named) and commits the change (Bump), as a write
// made earlier in the same request would. The filter's rows are kept for the
// request as restrictionCandidates keeps them; the tasks' own rows are read
// fresh. ownReads counts the fresh reads.
type keptRowsWorld struct {
	ctx      context.Context
	me       uuid.UUID
	x        *dgraphStruct.DgraphTask
	ownReads int
	restrict func()
}

func newKeptRowsWorld(t *testing.T) *keptRowsWorld {
	t.Helper()
	w := &keptRowsWorld{me: uuid.New()}
	x, p := uuid.New(), uuid.New()
	restricted := false
	oldRoles, oldWho, oldRes, oldTok, oldPrime, oldCand := rolesIn, editWho, restrictionsOf, viaToken, primeEditWho, restrictionCandidates
	t.Cleanup(func() {
		rolesIn, editWho, restrictionsOf, viaToken, primeEditWho, restrictionCandidates = oldRoles, oldWho, oldRes, oldTok, oldPrime, oldCand
	})
	rolesIn = func(context.Context, uuid.UUID, []uuid.UUID) (map[uuid.UUID]roleModel.Held, bool, error) {
		return rolesOnly(map[uuid.UUID]string{}), false, nil
	}
	editWho = func(context.Context, string) string { return EditMembers }
	primeEditWho = func(context.Context, []string) {}
	viaToken = func(context.Context) bool { return false }
	restrictionsOf = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]restrictionModel.Restriction, error) {
		w.ownReads++
		out := map[uuid.UUID]restrictionModel.Restriction{}
		if restricted {
			out[x] = restrictionModel.Restriction{Restricted: true, ProjectID: p}
		}
		return out, nil
	}
	restrictionCandidates = func(ctx context.Context, reader uuid.UUID) ([]restrictionModel.Candidate, error) {
		return taskread.Keep(ctx, "restriction-candidates:"+reader.String(), func() ([]restrictionModel.Candidate, error) {
			if !restricted {
				return nil, nil
			}
			return []restrictionModel.Candidate{{TaskID: x, ProjectID: p}}, nil
		})
	}
	w.restrict = func() {
		restricted = true
		taskReadGeneration.Bump(context.Background(), "keptRows_test")
	}
	w.x = &dgraphStruct.DgraphTask{Uuid: x.String(), Project: &dgraphStruct.DgraphProject{Uuid: p.String(), IsProjectMember: 1}}
	w.ctx = taskReadGeneration.Cacheable(taskread.Install(context.Background()))
	return w
}

// A check made on a reading request (a task's history, its dependency ends)
// reads the task's restriction as it stands: once x is restricted earlier in
// the request, a member not named on it no longer sees it there, as a fresh
// read says.
func TestAChecksVerdictOnAReadFollowsAChangeEarlierInTheRequest(t *testing.T) {
	w := newKeptRowsWorld(t)
	before, err := JudgeTasks(w.ctx, w.me.String(), "0x9", w.x)
	if err != nil {
		t.Fatal(err)
	}
	if !before[w.x.Uuid].See {
		t.Fatalf("an open task in their project: %+v", before[w.x.Uuid])
	}
	w.restrict()
	after, err := JudgeTasks(w.ctx, w.me.String(), "0x9", w.x)
	if err != nil {
		t.Fatal(err)
	}
	if v := after[w.x.Uuid]; v.See || !v.Facts.Restricted {
		t.Errorf("x restricted earlier in the request, nobody named: the verdict still sees it %+v", v)
	}
	facts, err := FactsForMany(w.ctx, w.me.String(), "0x9", w.x)
	if err != nil {
		t.Fatal(err)
	}
	if f := facts[w.x.Uuid]; !f.Restricted || f.Granted {
		t.Errorf("x's facts after it was restricted: %+v, want restricted, not granted", f)
	}
}

// A page's hints take the rows its read filter kept for the request, and those
// are read again once a change is committed beside it: after x is restricted
// the hints say so, from no read of the task's own rows.
func TestAPagesHintsFollowAChangeEarlierInTheRequest(t *testing.T) {
	w := newKeptRowsWorld(t)
	before, err := pageFacts(w.ctx, w.me.String(), "0x9", w.x)
	if err != nil || before[w.x.Uuid].Restricted {
		t.Fatalf("an open task's hints: %+v %v", before[w.x.Uuid], err)
	}
	w.restrict()
	after, err := pageFacts(w.ctx, w.me.String(), "0x9", w.x)
	if err != nil {
		t.Fatal(err)
	}
	if f := after[w.x.Uuid]; !f.Restricted || f.Granted {
		t.Errorf("x's hints after it was restricted: %+v, want restricted, not granted", f)
	}
	if w.ownReads != 0 {
		t.Errorf("a page's hints read the tasks' own rows %d times, want none", w.ownReads)
	}
}
