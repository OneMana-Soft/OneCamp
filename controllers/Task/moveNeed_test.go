package controller

import (
	"testing"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
)

// A board drop asks for what it changes: into another column the task's
// status (a role of parts, QA's comment and status, moves cards along), within
// its own column only its place, which is changing the task (CR-871 F1).
func TestABoardDropAsksForWhatItChanges(t *testing.T) {
	custom := "7f1c2a9e-0d4b-4c51-9a4e-2b8f3d6c1e70"
	todo := &dgraphStruct.DgraphTask{Status: "todo"}
	review := &dgraphStruct.DgraphTask{Status: "inReview", CustomStatus: &custom}
	for _, c := range []struct {
		task   *dgraphStruct.DgraphTask
		status string
		want   workAccess.Need
	}{
		{todo, "inProgress", workAccess.NeedSetStatus},
		{todo, "todo", workAccess.NeedEditTask},
		{todo, " TODO ", workAccess.NeedEditTask},
		{review, "7F1C2A9E-0D4B-4C51-9A4E-2B8F3D6C1E70", workAccess.NeedEditTask},
		{review, "inReview", workAccess.NeedSetStatus},
		{review, "0b5e9f6a-3c2d-4e1f-8a7b-6c5d4e3f2a10", workAccess.NeedSetStatus},
	} {
		if got := moveNeed(c.task, c.status); got != c.want {
			t.Errorf("a %s task dropped into %q asks %v, want %v", c.task.Status, c.status, got, c.want)
		}
	}
}
