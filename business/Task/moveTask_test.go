package business

import (
	"context"
	"testing"

	taskStatusBusiness "github.com/akashc777/OneCamp/business/TaskStatus"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// A card's place in the project's order is a change of the task: one who may
// set only its status (QA) drops it into another column and its status
// changes, its rank doesn't (no Reorder), so two drops never reorder a column
// a direct reorder refuses them. One who may change the task lands it where
// it was dropped, between the cards it names.
func TestABoardDropKeepsItsPlaceForAStatusOnlyHolder(t *testing.T) {
	old := moveSeams
	t.Cleanup(func() { moveSeams = old })
	var statuses []string
	var places [][2]string
	moveSeams.setStatus = func(_ context.Context, _ uuid.UUID, next taskStatusBusiness.Resolved, _ *dgraphStruct.DgraphTask, _ *dgraphStruct.DgraphUser) error {
		statuses = append(statuses, next.Category)
		return nil
	}
	moveSeams.reorder = func(_ context.Context, _ string, _ []*dgraphStruct.DgraphTask, before, after string) error {
		places = append(places, [2]string{before, after})
		return nil
	}
	id, before, after := uuid.New(), uuid.NewString(), uuid.NewString()
	task := &dgraphStruct.DgraphTask{Uuid: id.String(), Status: "todo", Project: &dgraphStruct.DgraphProject{Uuid: uuid.NewString()}}
	who := &dgraphStruct.DgraphUser{Uuid: uuid.NewString()}

	if err := MoveTask(context.Background(), id, "inReview", before, after, false, task, who); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || statuses[0] != "inReview" || len(places) != 0 {
		t.Fatalf("status-only holder: statuses %v, places %v; want the status set to inReview and no Reorder", statuses, places)
	}

	statuses = nil
	if err := MoveTask(context.Background(), id, "inReview", before, after, true, task, who); err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 || len(places) != 1 || places[0] != [2]string{before, after} {
		t.Errorf("holder who may change the task: statuses %v, places %v; want the status, then its place between the cards it names", statuses, places)
	}
}
