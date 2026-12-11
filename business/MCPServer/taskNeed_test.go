package business

import (
	"testing"

	workAccess "github.com/akashc777/OneCamp/business/WorkAccess"
	"github.com/google/uuid"
)

// A task tool asks Work Access its own need (P1-A), derived from the tool as
// its access is, never from its arguments: a status, a due date and an
// assignee the assignee's own-task rights; any other write a change.
func TestATaskToolAsksItsOwnNeed(t *testing.T) {
	id := uuid.NewString()
	for tool, want := range map[string]workAccess.Need{
		"update_task_status": workAccess.NeedSetStatus,
		"set_task_due_date":  workAccess.NeedSetDates,
		"assign_task":        workAccess.NeedSetAssignee,
	} {
		ref, known, err := ResourceForToolCall(tool, map[string]string{"task_uuid": id})
		if err != nil || !known || ref.Kind != ResourceTask || ref.Access != AccessWrite {
			t.Fatalf("%s: %+v %v %v", tool, ref, known, err)
		}
		if ref.Need != want {
			t.Errorf("%s: need %d, want %d", tool, ref.Need, want)
		}
	}
	if got := TaskNeedOf("any_other_tool"); got != workAccess.NeedEditTask {
		t.Errorf("another task write: need %d", got)
	}
}
