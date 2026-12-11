package business

// A table's rules (#83, rules83; rowTrigger.go): which rows a rule hears, how
// it reads their cells, what it writes and as whom, and what happens when its
// owner can't open the table any more.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	"github.com/akashc777/OneCamp/helpers"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
)

// The rule's owner and the person whose change it hears.
var (
	tableOwner = uuid.MustParse("11111111-1111-4111-8111-111111111111")
	statusCell = uuid.NewString()
	ownerCell  = uuid.NewString()
)

// rowWorld stands in for a table: its rows' cells, its owner's say, and the
// writes a rule makes.
type rowWorld struct {
	f       *fakeStore
	table   string
	cells   map[string]map[string]interface{} // row id: field id to value
	readErr error                             // what reading a row answers instead
	actErr  error                             // what making the owner an actor answers
	actors  []string                          // "owner kind" per run
	writes  []string                          // "row owner kind generated cells"
	paths   []string                          // where each notice points
}

func newRowWorld(t *testing.T) *rowWorld {
	t.Helper()
	w := &rowWorld{f: newStore(t), table: uuid.NewString(), cells: map[string]map[string]interface{}{}}
	oldActor, oldRead, oldPatch, oldTell := tableActor, rowAs, patchRow, tell
	regMu.Lock()
	oldReg := byTrigger
	byTrigger = map[string][]*compiledWorkflow{}
	regMu.Unlock()
	t.Cleanup(func() {
		tableActor, rowAs, patchRow, tell = oldActor, oldRead, oldPatch, oldTell
		regMu.Lock()
		byTrigger = oldReg
		regMu.Unlock()
	})
	tableActor = func(_ context.Context, owner uuid.UUID, kind rowLedger.ActorKind) (dataTableBusiness.Actor, error) {
		w.actors = append(w.actors, owner.String()+" "+string(kind))
		return dataTableBusiness.Actor{UserID: owner, Kind: kind}, w.actErr
	}
	rowAs = func(_ context.Context, table, row uuid.UUID, _ dataTableBusiness.Actor) (*dataTableModel.Row, string, error) {
		if w.readErr != nil {
			return nil, "", w.readErr
		}
		v, ok := w.cells[row.String()]
		if !ok || table.String() != w.table {
			return nil, "", errRowGone
		}
		b, _ := json.Marshal(v)
		return &dataTableModel.Row{Id: row, TableId: table, Values: string(b)}, "Row " + row.String()[:4], nil
	}
	patchRow = func(ctx context.Context, _, row uuid.UUID, values map[string]interface{}, a dataTableBusiness.Actor) (*dataTableBusiness.Written, error) {
		b, _ := json.Marshal(values)
		w.writes = append(w.writes, fmt.Sprintf("%s %s %s %v %s", row, a.UserID, a.Kind, helpers.IsWorkflowGenerated(ctx), b))
		return nil, nil
	}
	told := tell
	tell = func(ctx context.Context, n notificationBusiness.Notice, rs []notificationBusiness.NoticeRecipient) []string {
		w.paths = append(w.paths, n.Path)
		return told(ctx, n, rs)
	}
	return w
}

// rule is a rule of the world's table, owned by tableOwner, listening.
func (w *rowWorld) rule(trigger string, conds Conditions, then, otherwise []WorkflowAction) *compiledWorkflow {
	cw := &compiledWorkflow{id: uuid.New(), name: "Triage rows", createdBy: tableOwner.String(), triggerType: trigger,
		tableID: w.table, conditions: conds, actions: then, elseActions: otherwise}
	regMu.Lock()
	byTrigger[trigger] = append(byTrigger[trigger], cw)
	regMu.Unlock()
	return cw
}

// row is a new row of the world's table with these cells.
func (w *rowWorld) row(cells map[string]interface{}) string {
	id := uuid.NewString()
	w.cells[id] = cells
	return id
}

// change hands the engine one table.rows.changed, as the bus does: once
// through JSON, as a hand-off delivers it.
func (w *rowWorld) change(set, source string, created, updated []string, fields map[string][]string) {
	data := map[string]interface{}{"table_id": w.table, "change_set_id": set, "source": source,
		"created_row_ids": created, "updated_row_ids": updated, "row_field_ids": fields}
	b, _ := json.Marshal(data)
	var wire map[string]interface{}
	_ = json.Unmarshal(b, &wire)
	handleRowEvent(context.Background(), wire)
}

func setStatus(v string) []WorkflowAction {
	return []WorkflowAction{{Type: ActionSetCells, Cells: map[string]interface{}{statusCell: v}}}
}

// A row made runs the rules on rows made, a row changed those on rows
// changed; never the other's, nor another table's.
func TestATableRuleHearsRowsMadeOrChanged(t *testing.T) {
	w := newRowWorld(t)
	w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("New"), nil)
	w.rule(workflowModel.TriggerRowChanged, Conditions{}, setStatus("Seen"), nil)
	other := w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("Other"), nil)
	other.tableID = uuid.NewString()
	made, changed := w.row(nil), w.row(nil)

	w.change("cs1", "person", []string{made}, []string{changed}, map[string][]string{changed: {statusCell}})

	if len(w.f.runs) != 2 || w.f.runs["row_created:cs1:"+made] == nil || w.f.runs["row_changed:cs1:"+changed] == nil {
		t.Fatalf("runs %v", runKeys(w.f.runs))
	}
	want := []string{
		fmt.Sprintf(`%s %s automation true {"%s":"New"}`, made, tableOwner, statusCell),
		fmt.Sprintf(`%s %s automation true {"%s":"Seen"}`, changed, tableOwner, statusCell),
	}
	if strings.Join(w.writes, "\n") != strings.Join(want, "\n") {
		t.Fatalf("writes\n%s\nwant\n%s", strings.Join(w.writes, "\n"), strings.Join(want, "\n"))
	}
}

// A rule on rows made may ask how they were made; one on rows changed, which
// fields: it hears nothing else.
func TestSourceAndWatchedFieldsNarrowWhatARuleHears(t *testing.T) {
	w := newRowWorld(t)
	byForm := w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("From the form"), nil)
	byForm.source = string(rowLedger.ActorForm)
	watch := w.rule(workflowModel.TriggerRowChanged, Conditions{}, setStatus("Owner moved"), nil)
	watch.fields = []string{ownerCell}
	typed, filed := w.row(nil), w.row(nil)
	statusOnly, ownerToo := w.row(nil), w.row(nil)

	w.change("cs1", "person", []string{typed}, nil, nil)
	w.change("cs2", "form", []string{filed}, nil, nil)
	w.change("cs3", "person", nil, []string{statusOnly, ownerToo},
		map[string][]string{statusOnly: {statusCell}, ownerToo: {statusCell, ownerCell}})

	if got := runKeys(w.f.runs); strings.Join(got, " ") != "row_changed:cs3:"+ownerToo+" row_created:cs2:"+filed {
		t.Fatalf("runs %v", got)
	}
}

// A change of many rows runs a rule on the first 25; the rest are one
// skipped run that says how many.
func TestAChangeOfManyRowsRunsARuleOnAtMost25(t *testing.T) {
	w := newRowWorld(t)
	w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("New"), nil)
	var rows []string
	for range 30 {
		rows = append(rows, w.row(nil))
	}

	w.change("paste", "person", rows, nil, nil)

	if len(w.writes) != maxRowsPerChange {
		t.Fatalf("%d writes, want %d", len(w.writes), maxRowsPerChange)
	}
	var skipped []*workflowModel.Run
	for _, r := range w.f.runs {
		if r.Status == workflowModel.RunSkipped {
			skipped = append(skipped, r)
		}
	}
	if len(w.f.runs) != maxRowsPerChange+1 || len(skipped) != 1 || skipped[0].Error != "Skipped: 5 more rows changed at once" {
		t.Fatalf("%d runs, skipped %+v", len(w.f.runs), skipped)
	}
	if skipped[0].TableID == nil || skipped[0].TableID.String() != w.table {
		t.Errorf("the skip must be in the table's history: %+v", skipped[0])
	}
}

// A cell condition reads the cell as text, case aside; all needs every one,
// any needs one.
func TestCellConditionsTestTheRowsCells(t *testing.T) {
	cell := func(op, v string) Condition { return Condition{Field: cellPrefix + statusCell, Op: op, Value: v} }
	owner := func(op string) Condition { return Condition{Field: cellPrefix + ownerCell, Op: op} }
	open := map[string]string{statusCell: "In review"}
	for _, c := range []struct {
		name  string
		conds Conditions
		cells map[string]string
		want  bool
	}{
		{"no conditions", Conditions{}, open, true},
		{"is, case aside", Conditions{Items: []Condition{cell("is", "in REVIEW")}}, open, true},
		{"is, another", Conditions{Items: []Condition{cell("is", "Done")}}, open, false},
		{"is_not", Conditions{Items: []Condition{cell("is_not", "Done")}}, open, true},
		{"is_not, the same", Conditions{Items: []Condition{cell("is_not", "in review")}}, open, false},
		{"contains", Conditions{Items: []Condition{cell("contains", "REV")}}, open, true},
		{"contains, not", Conditions{Items: []Condition{cell("contains", "done")}}, open, false},
		{"not_contains", Conditions{Items: []Condition{cell("not_contains", "done")}}, open, true},
		{"not_contains, does", Conditions{Items: []Condition{cell("not_contains", "view")}}, open, false},
		{"is_empty, a missing cell", Conditions{Items: []Condition{owner("is_empty")}}, open, true},
		{"is_empty, blanks", Conditions{Items: []Condition{owner("is_empty")}}, map[string]string{ownerCell: "  "}, true},
		{"is_set, missing", Conditions{Items: []Condition{owner("is_set")}}, open, false},
		{"is_set", Conditions{Items: []Condition{owner("is_set")}}, map[string]string{ownerCell: "Asha"}, true},
		{"all, one fails", Conditions{Match: "all", Items: []Condition{cell("is", "In review"), owner("is_set")}}, open, false},
		{"all, every one", Conditions{Match: "all", Items: []Condition{cell("is", "In review"), owner("is_empty")}}, open, true},
		{"any, one holds", Conditions{Match: "any", Items: []Condition{cell("is", "Done"), owner("is_empty")}}, open, true},
		{"any, none", Conditions{Match: "any", Items: []Condition{cell("is", "Done"), owner("is_set")}}, open, false},
	} {
		if got := c.conds.holdForRow(c.cells); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	for v, want := range map[interface{}]string{nil: "", "Asha": "Asha", 3.5: "3.5", true: "true"} {
		if got := cellText(v); got != want {
			t.Errorf("cellText(%v) = %q, want %q", v, got, want)
		}
	}
	if got := cellText([]interface{}{"red", "blue"}); got != "red, blue" {
		t.Errorf("a list's cell reads %q", got)
	}
}

// A box nobody ticked has no cell; the builder's "Paid is not ticked" is
// "is false". The engine reads the table's fields when it loads its rules
// (markTicks), so on a checkbox a missing cell is not ticked, while a text
// field's blank cell is still not the word "false".
func TestABoxNobodyTickedIsNotTicked(t *testing.T) {
	paid := uuid.NewString()
	table := uuid.NewString()
	box := func(op, v string) Condition { return Condition{Field: cellPrefix + paid, Op: op, Value: v} }
	text := func(op, v string) Condition { return Condition{Field: cellPrefix + statusCell, Op: op, Value: v} }
	rule := &compiledWorkflow{tableID: table, conditions: Conditions{Items: []Condition{box("is", "false"), text("is", "false")}}}
	task := &compiledWorkflow{conditions: Conditions{Items: []Condition{{Field: "priority", Op: "is", Value: "high"}}}}
	other := &compiledWorkflow{tableID: table, conditions: Conditions{Items: []Condition{box("is", "true")}}}
	if got := tablesRead([]*compiledWorkflow{rule, task, other, {tableID: uuid.NewString()}}); len(got) != 1 || got[0].String() != table {
		t.Fatalf("the tables read: %v", got)
	}
	markTicks([]*compiledWorkflow{rule, task}, map[string]bool{paid: true})
	if !rule.conditions.Items[0].tick || rule.conditions.Items[1].tick || task.conditions.Items[0].tick {
		t.Fatalf("marked %+v %+v", rule.conditions.Items, task.conditions.Items)
	}
	tick := rule.conditions.Items[0]
	blank := rule.conditions.Items[1]
	for _, c := range []struct {
		name  string
		c     Condition
		cells map[string]string
		want  bool
	}{
		{"an untouched box is not ticked", tick, map[string]string{}, true},
		{"an untouched box isn't ticked", Condition{Field: tick.Field, Op: "is", Value: "true", tick: true}, map[string]string{}, false},
		{"an untouched box is_not ticked", Condition{Field: tick.Field, Op: "is_not", Value: "true", tick: true}, map[string]string{}, true},
		{"a ticked box", tick, map[string]string{paid: "true"}, false},
		{"a box ticked and unticked", tick, map[string]string{paid: "false"}, true},
		{"a blank text cell is not the word false", blank, map[string]string{}, false},
		{"a text cell that says false", blank, map[string]string{statusCell: "False"}, true},
		{"a box not read as one", box("is", "false"), map[string]string{}, false},
	} {
		if got := (Conditions{Items: []Condition{c.c}}).holdForRow(c.cells); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The conditions choose the branch over the row's cells as its owner reads
// them; set_cells writes as the owner, kind automation, under the mark that
// keeps a rule's writes from starting rules, never as the person whose
// change it heard.
func TestSetCellsWritesAsTheOwnerKindAutomation(t *testing.T) {
	w := newRowWorld(t)
	done := Conditions{Items: []Condition{{Field: cellPrefix + statusCell, Op: "is", Value: "done"}}}
	w.rule(workflowModel.TriggerRowChanged, done, setStatus("Shipped"), setStatus("Waiting"))
	finished, open := w.row(map[string]interface{}{statusCell: "Done"}), w.row(map[string]interface{}{statusCell: "Open"})

	w.change("cs1", "person", nil, []string{finished, open}, nil)

	if len(w.actors) != 2 || w.actors[0] != tableOwner.String()+" automation" {
		t.Fatalf("acted as %v", w.actors)
	}
	for i, want := range []string{"Shipped", "Waiting"} {
		if !strings.Contains(w.writes[i], fmt.Sprintf(`%s automation true {"%s":"%s"}`, tableOwner, statusCell, want)) {
			t.Errorf("write %d: %s", i, w.writes[i])
		}
	}
	r := w.f.runs["row_changed:cs1:"+finished]
	if r.Status != workflowModel.RunOK || r.Branch != "then" || r.Subject != "Row "+finished[:4] || r.Steps[0].Made != finished {
		t.Fatalf("run %+v", r)
	}
	if r := w.f.runs["row_changed:cs1:"+open]; r.Branch != "else" {
		t.Errorf("the other row's run %+v", r)
	}
}

// A write the table refuses (an edit rule, a locked column) fails the step
// and the run says why; the rule stays on.
func TestARefusedWriteFailsTheRun(t *testing.T) {
	w := newRowWorld(t)
	w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("New"), nil)
	patchRow = func(context.Context, uuid.UUID, uuid.UUID, map[string]interface{}, dataTableBusiness.Actor) (*dataTableBusiness.Written, error) {
		return nil, errors.New("that column is locked")
	}
	row := w.row(nil)

	w.change("cs1", "person", []string{row}, nil, nil)

	r := w.f.runs["row_created:cs1:"+row]
	if r.Status != workflowModel.RunFailed || r.Steps[0].Status != "failed" || len(w.f.paused) != 0 {
		t.Fatalf("run %+v paused %v", r, w.f.paused)
	}
}

// An owner who can't open the table any more (or is gone) stops the rule
// and is told; a row gone, or a read that failed just now, skips the run
// and leaves the rule on.
func TestAnOwnerWhoCantOpenTheTableStopsTheRule(t *testing.T) {
	for _, c := range []struct {
		name            string
		readErr, actErr error
		want            string
		paused          bool
	}{
		{"lost the table", errOwnerLostTable, nil, "Paused: the rule's owner can't open the table any more", true},
		{"left the workspace", nil, errOwnerGone, "Paused: the rule's owner can't act any more", true},
		{"the row is gone", errRowGone, nil, "Skipped: the row is gone", false},
		{"a read failed", errors.New("connection reset"), nil, "Skipped: the row couldn't be read just now", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newRowWorld(t)
			w.rule(workflowModel.TriggerRowCreated, Conditions{}, setStatus("New"), nil)
			w.readErr, w.actErr = c.readErr, c.actErr
			row := w.row(nil)

			w.change("cs1", "person", []string{row}, nil, nil)

			r := w.f.runs["row_created:cs1:"+row]
			if r == nil || r.Status != workflowModel.RunSkipped || r.Error != c.want || len(w.writes) != 0 {
				t.Fatalf("run %+v writes %v", r, w.writes)
			}
			if !c.paused {
				if len(w.f.paused)+len(w.f.told) != 0 {
					t.Fatalf("paused %v told %v", w.f.paused, w.f.told)
				}
				return
			}
			if len(w.f.paused) != 1 || w.f.paused[0] != c.want {
				t.Fatalf("paused %v", w.f.paused)
			}
			if len(w.f.told) != 1 || !strings.HasPrefix(w.f.told[0], tableOwner.String()+": Your rule") {
				t.Fatalf("told %v", w.f.told)
			}
			if w.paths[0] != "/app/tables/"+w.table+"?rules=1" {
				t.Errorf("the notice points at %q", w.paths[0])
			}
		})
	}
}

// Rows are a table's to start rules from, cells a table's rule's to test and
// set; a table's rule starts from rows only and acts on the row, a channel
// or a new task.
func TestValidateKeepsRowsToTables(t *testing.T) {
	table, project := uuid.NewString(), uuid.NewString()
	cellIs := Conditions{Items: []Condition{{Field: cellPrefix + statusCell, Op: "is", Value: "Done"}}}
	for _, c := range []struct {
		name string
		in   WorkflowInput
		want string
	}{
		{"a row trigger outside a table", WorkflowInput{TriggerType: workflowModel.TriggerRowCreated, Actions: setStatus("x")},
			"rules on rows are a table's rules"},
		{"a row trigger in a project", WorkflowInput{TriggerType: workflowModel.TriggerRowChanged, ProjectID: project, Actions: setStatus("x")},
			"rules on rows are a table's rules"},
		{"a task trigger in a table", WorkflowInput{TriggerType: workflowModel.TriggerTaskCreated, TableID: table,
			Actions: []WorkflowAction{{Type: ActionSetPriority, Priority: "high"}}},
			"a table's rules start from a row being made or changed"},
		{"set_cells outside a table", WorkflowInput{TriggerType: workflowModel.TriggerTaskCreated, ProjectID: project, Actions: setStatus("x")},
			"set_cells works on the row a table's rule is about"},
		{"a cell condition in a project rule", WorkflowInput{TriggerType: workflowModel.TriggerTaskCreated, ProjectID: project,
			Conditions: cellIs, Actions: []WorkflowAction{{Type: ActionSetPriority, Priority: "high"}}},
			"a cell is a table rule's to test"},
		{"a task's field in a table's rule", WorkflowInput{TriggerType: workflowModel.TriggerRowCreated, TableID: table,
			Conditions: Conditions{Items: []Condition{{Field: "priority", Op: "is", Value: "high"}}}, Actions: setStatus("x")},
			"a table's rule tests the row's cells"},
		{"a task's step in a table's rule", WorkflowInput{TriggerType: workflowModel.TriggerRowCreated, TableID: table,
			Actions: []WorkflowAction{{Type: ActionSetPriority, Priority: "high"}}},
			"a table's rule changes the row, posts to a channel or makes a task"},
		{"a cell named by something else", WorkflowInput{TriggerType: workflowModel.TriggerRowCreated, TableID: table,
			Actions: []WorkflowAction{{Type: ActionSetCells, Cells: map[string]interface{}{"Status": "x"}}}},
			"a cell is named by its field's id"},
		{"a step that sets nothing", WorkflowInput{TriggerType: workflowModel.TriggerRowCreated, TableID: table,
			Actions: []WorkflowAction{{Type: ActionSetCells}}},
			"pick the cells the rule sets"},
	} {
		c.in.Name = "Rows"
		if _, err := validate(&c.in); err == nil || err.Error() != c.want {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	ok := WorkflowInput{Name: "Rows", TriggerType: workflowModel.TriggerRowChanged, TableID: table, Conditions: cellIs,
		Actions: setStatus("Shipped"), ElseActions: setStatus("Waiting")}
	v, err := validate(&ok)
	if err != nil || v.tableID == nil || v.tableID.String() != table || v.projectID != nil {
		t.Fatalf("a table's rule: %v %+v", err, v)
	}
}

func runKeys(runs map[string]*workflowModel.Run) []string {
	out := make([]string, 0, len(runs))
	for k := range runs {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
