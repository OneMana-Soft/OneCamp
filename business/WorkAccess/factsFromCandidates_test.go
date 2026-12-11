package business

import (
	"context"
	"testing"

	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	restrictionModel "github.com/akashc777/OneCamp/models/postgres/TaskRestriction"
	taskReadGeneration "github.com/akashc777/OneCamp/models/taskread/generation"
	"github.com/google/uuid"
)

// A page's hints (pageFacts) come from the restriction rows the read filter
// decides by, as restrictionsOf's did: restricted for a task with a row,
// granted only when let in by name (not as its maker, which the graph says),
// never for nobody, and nothing for a task with no row. A write's facts, and a
// check's on a reading request too (FactsForMany), read the tasks' own rows
// fresh, never the filter's.
func TestFactsForManyReadTheFiltersRowsAsTheRestrictionsSaid(t *testing.T) {
	me, named, made, open := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	old, oldOf := restrictionCandidates, restrictionsOf
	t.Cleanup(func() { restrictionCandidates, restrictionsOf = old, oldOf })
	ownRows := 0
	restrictionsOf = func(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]restrictionModel.Restriction, error) {
		ownRows++
		return map[uuid.UUID]restrictionModel.Restriction{named: {Restricted: true, Grants: []uuid.UUID{me}}, made: {Restricted: true}}, nil
	}
	reading := taskReadGeneration.Cacheable(context.Background())
	asked := []uuid.UUID{}
	restrictionCandidates = func(_ context.Context, reader uuid.UUID) ([]restrictionModel.Candidate, error) {
		asked = append(asked, reader)
		return []restrictionModel.Candidate{
			{TaskID: named, LetIn: true, Granted: reader != uuid.Nil},
			{TaskID: made, LetIn: reader != uuid.Nil},
		}, nil
	}
	ts := []*dgraphStruct.DgraphTask{{Uuid: named.String()}, {Uuid: made.String()}, {Uuid: open.String()}}
	got, err := pageFacts(reading, me.String(), "", ts...)
	if err != nil {
		t.Fatal(err)
	}
	if f := got[named.String()]; !f.Restricted || !f.Granted {
		t.Errorf("a task they're named on: %+v", f)
	}
	if f := got[made.String()]; !f.Restricted || f.Granted {
		t.Errorf("a task they made, not named on: %+v", f)
	}
	if f := got[open.String()]; f.Restricted || f.Granted {
		t.Errorf("a task with no restriction: %+v", f)
	}
	nobody, err := pageFacts(reading, "", "", ts...)
	if err != nil {
		t.Fatal(err)
	}
	if f := nobody[named.String()]; !f.Restricted || f.Granted {
		t.Errorf("nobody on a restricted task: %+v", f)
	}
	if len(asked) != 2 || asked[0] != me || asked[1] != uuid.Nil || ownRows != 0 {
		t.Errorf("the rows asked for %v and the tasks' own %d times, want the filter's once for them and once for nobody", asked, ownRows)
	}

	asked = nil
	asks := 0
	for _, ctx := range []context.Context{context.Background(), taskReadGeneration.Uncacheable(reading)} {
		for _, facts := range []func(context.Context, string, string, ...*dgraphStruct.DgraphTask) (map[string]TaskFacts, error){FactsForMany, pageFacts} {
			wrote, err := facts(ctx, me.String(), "", ts...)
			if err != nil {
				t.Fatal(err)
			}
			asks++
			if wrote[named.String()] != got[named.String()] || wrote[made.String()] != got[made.String()] || wrote[open.String()] != got[open.String()] {
				t.Errorf("a write's facts %+v, want the page's %+v", wrote, got)
			}
		}
	}
	if checked, err := FactsForMany(reading, me.String(), "", ts...); err != nil || checked[named.String()] != got[named.String()] || checked[made.String()] != got[made.String()] {
		t.Errorf("a check on a reading request: %+v %v, want the page's %+v", checked, err, got)
	}
	asks++
	if len(asked) != 0 || ownRows != asks {
		t.Errorf("writes and checks asked the filter's rows %v and their tasks' own %d times, want only their own, each of %d times", asked, ownRows, asks)
	}
}
