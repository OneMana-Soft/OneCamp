package business

// A table's rows on the one engine (#83, rules83): a table's rule starts when
// one of its rows is made (row_created; trigger_config source narrows how:
// "person", "form", "api" or "agent") or changed (row_changed; trigger_config
// fields narrows which fields count), reads the row's cells in its conditions
// ("cell:<field id>"), and acts on the row (set_cells), in a channel (reply)
// or in a project (create_task).
//
// Every row write ends in ONE table.rows.changed (business/DataTable
// ledger.go announce), naming each row made and changed and its fields; a
// rule's own writes carry helpers.WithWorkflowGenerated, which the dispatcher
// never hands to listeners, so a rule's set_cells can't start a rule.
//
// As its owner, every run (readRowRun): the owner re-read, the table opened
// and the row read as them (business/DataTable RowAs); an owner who can't open
// the table any more stops the rule and is told (runs.go stop). set_cells
// writes through business/DataTable PatchRow as the owner, kind automation, so
// the table's edit rules, locked columns and field checks hold for it as for
// the owner by hand: a rule never writes as the person whose change it heard.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
)

// rowsChangedEvent is the event a table's row writes end in.
const rowsChangedEvent = "table.rows.changed"

// ActionSetCells writes cells of the row a table's rule is about.
const ActionSetCells = "set_cells"

// cellPrefix names a row's cell in a condition: "cell:<field id>".
const cellPrefix = "cell:"

// cellOps are what a cell condition may test.
var cellOps = []string{"is", "is_not", "contains", "not_contains", "is_empty", "is_set"}

// The bounds a row event and a set_cells step keep.
var (
	// maxRowsPerChange is how many rows of one change set a rule runs on;
	// the rest are one skipped run that says how many (a paste of a
	// thousand rows is not a thousand runs a rule).
	maxRowsPerChange = 25
	// maxCellsPerStep bounds the cells one set_cells writes.
	maxCellsPerStep = 20
)

// rowSources are how a row_created rule may ask its row to have been made.
var rowSources = []string{string(rowLedger.ActorPerson), string(rowLedger.ActorForm), string(rowLedger.ActorAPI), string(rowLedger.ActorAgent)}

func isRowAction(t string) bool { return t == ActionSetCells }

func isRowTrigger(t string) bool {
	return t == workflowModel.TriggerRowCreated || t == workflowModel.TriggerRowChanged
}

// isCellField is whether a condition's field names a cell: the prefix and a
// field's id as the server writes one.
func isCellField(f string) bool {
	id, ok := strings.CutPrefix(f, cellPrefix)
	if !ok {
		return false
	}
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

// tableIDOf is a rule's table, "" for every other rule.
func tableIDOf(w *workflowModel.Workflow) string {
	if w.TableId == nil {
		return ""
	}
	return w.TableId.String()
}

// forMode checks that a rule's conditions read what its steps act on: a
// row's cells for a table's rule, a task's fields for every other.
func (c Conditions) forMode(row bool) error {
	for _, it := range c.Items {
		if isCellField(it.Field) != row {
			if row {
				return fmt.Errorf("a table's rule tests the row's cells")
			}
			return fmt.Errorf("a cell is a table rule's to test")
		}
	}
	return nil
}

// holdForRow says whether the conditions hold for a row's cells (by field
// id, as text). Pure.
func (c Conditions) holdForRow(cells map[string]string) bool {
	if len(c.Items) == 0 {
		return true
	}
	any := c.Match == "any"
	for _, it := range c.Items {
		ok := it.holdsForCell(cells)
		if any && ok {
			return true
		}
		if !any && !ok {
			return false
		}
	}
	return !any
}

// holdsForCell says whether one cell condition holds, case aside. Pure.
func (c Condition) holdsForCell(cells map[string]string) bool {
	v := strings.TrimSpace(cells[strings.TrimPrefix(c.Field, cellPrefix)])
	want := strings.ToLower(c.Value)
	switch c.Op {
	case "is_empty":
		return v == ""
	case "is_set":
		return v != ""
	case "contains":
		return strings.Contains(strings.ToLower(v), want)
	case "not_contains":
		return !strings.Contains(strings.ToLower(v), want)
	}
	if v == "" && c.tick {
		v = "false" // a box nobody ticked is not ticked, as the grid shows it
	}
	return is(c.Op, strings.EqualFold(v, c.Value))
}

// markTicks marks each cell condition of rules on a checkbox field (ticks,
// by field id) as one, so a box nobody ticked reads as not ticked; a text
// field's blank cell stays blank. Pure.
func markTicks(rules []*compiledWorkflow, ticks map[string]bool) {
	for _, cw := range rules {
		for i, c := range cw.conditions.Items {
			cw.conditions.Items[i].tick = cw.tableID != "" && ticks[strings.TrimPrefix(c.Field, cellPrefix)]
		}
	}
}

// tablesRead is the tables whose cells rules test, each once. Pure.
func tablesRead(rules []*compiledWorkflow) []uuid.UUID {
	var out []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, cw := range rules {
		id, err := uuid.Parse(cw.tableID)
		if err != nil || len(cw.conditions.Items) == 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// cellText is a cell's value as a condition reads it: text as it is,
// numbers and ticks as written, a list's items joined. Pure.
func cellText(v interface{}) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case []interface{}:
		parts := make([]string, 0, len(t))
		for _, x := range t {
			parts = append(parts, cellText(x))
		}
		return strings.Join(parts, ", ")
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// validateRowAction checks a row action as it is saved; the cells' fields
// are checked against the table by the table's routes (tableRules.go).
func validateRowAction(act *WorkflowAction) error {
	if len(act.Cells) == 0 {
		return fmt.Errorf("pick the cells the rule sets")
	}
	if len(act.Cells) > maxCellsPerStep {
		return fmt.Errorf("a step sets at most %d cells", maxCellsPerStep)
	}
	for id := range act.Cells {
		if !isCellField(cellPrefix + id) {
			return fmt.Errorf("a cell is named by its field's id")
		}
	}
	return nil
}

// rowRun is the row a table's rule runs on, read as its owner.
type rowRun struct {
	actor      dataTableBusiness.Actor
	table, row uuid.UUID
	title      string
	cells      map[string]string
}

// What a run's reads as the owner say, beside a read that failed just now:
// the owner is gone from the workspace, can't open the table, or the row is.
var (
	errOwnerGone      = errors.New("the rule's owner can't act any more")
	errOwnerLostTable = errors.New("the rule's owner can't open the table any more")
	errRowGone        = errors.New("the row is gone")
)

// Seams for tests: the owner as a tables actor, the row read and the write.
var (
	tableActor = func(ctx context.Context, owner uuid.UUID, kind rowLedger.ActorKind) (dataTableBusiness.Actor, error) {
		a, err := dataTableBusiness.ActorFor(ctx, owner, kind)
		if dataTableBusiness.IsNotActive(err) {
			return a, errOwnerGone
		}
		return a, err
	}
	rowAs = func(ctx context.Context, table, row uuid.UUID, actor dataTableBusiness.Actor) (*dataTableModel.Row, string, error) {
		got, title, err := dataTableBusiness.RowAs(ctx, table, row, actor)
		switch {
		case dataTableBusiness.IsForbidden(err) || dataTableBusiness.IsNotFound(err):
			return nil, "", errOwnerLostTable
		case dataTableBusiness.IsRowNotFound(err):
			return nil, "", errRowGone
		}
		return got, title, err
	}
	patchRow = dataTableBusiness.PatchRow
)

// readRowRun reads the row ev is about as the rule's owner: the row, or why
// not, and whether the owner lost the table (the rule then stops). A read
// that failed just now skips the run and leaves the rule on.
func (cw *compiledWorkflow) readRowRun(ctx context.Context, ev triggerEvent) (*rowRun, string, bool) {
	table, terr := uuid.Parse(ev.tableID)
	row, rerr := uuid.Parse(ev.rowID)
	owner, oerr := uuid.Parse(cw.createdBy)
	if terr != nil || rerr != nil || ev.tableID != cw.tableID {
		return nil, "Skipped: not this table's row", false
	}
	if oerr != nil {
		return nil, "Paused: " + errOwnerGone.Error(), true
	}
	actor, err := tableActor(ctx, owner, rowLedger.ActorAutomation)
	if err == nil {
		var got *dataTableModel.Row
		var title string
		got, title, err = rowAs(ctx, table, row, actor)
		if err == nil && got != nil {
			var values map[string]interface{}
			_ = json.Unmarshal([]byte(got.Values), &values)
			cells := make(map[string]string, len(values))
			for k, v := range values {
				cells[k] = cellText(v)
			}
			return &rowRun{actor: actor, table: table, row: row, title: title, cells: cells}, "", false
		}
	}
	switch {
	case errors.Is(err, errOwnerGone), errors.Is(err, errOwnerLostTable):
		return nil, "Paused: " + err.Error(), true
	case errors.Is(err, errRowGone):
		return nil, "Skipped: " + err.Error(), false
	}
	return nil, "Skipped: the row couldn't be read just now", false
}

// runRowAction runs one row action as the rule's owner.
func (cw *compiledWorkflow) runRowAction(ctx context.Context, act WorkflowAction, rr *rowRun) workflowModel.Step {
	step := workflowModel.Step{Type: act.Type, Status: "ok"}
	switch act.Type {
	case ActionSetCells:
		if _, err := patchRow(ctx, rr.table, rr.row, act.Cells, rr.actor); err != nil {
			step.Status, step.Detail = "failed", plainError(err)
			return step
		}
		step.Made = rr.row.String()
	}
	return step
}

// handleRowEvent runs a table's rules for the rows one change set made or
// changed: each rule once a row, at most maxRowsPerChange rows.
func handleRowEvent(ctx context.Context, data map[string]interface{}) {
	tableID, _ := data["table_id"].(string)
	if tableID == "" {
		return
	}
	set, _ := data["change_set_id"].(string)
	source, _ := data["source"].(string)
	created := idList(data["created_row_ids"])
	updated := idList(data["updated_row_ids"])
	fields := rowFields(data["row_field_ids"])
	for _, trig := range []string{workflowModel.TriggerRowCreated, workflowModel.TriggerRowChanged} {
		for _, cw := range candidatesFor(trig) {
			if cw.tableID != tableID {
				continue
			}
			rows := created
			if trig == workflowModel.TriggerRowCreated {
				if cw.source != "" && cw.source != source {
					continue
				}
			} else {
				rows = changedRows(updated, fields, cw.fields)
			}
			for i, row := range rows {
				ev := triggerEvent{channelID: cw.channelID, tableID: tableID, rowID: row,
					vars: map[string]string{"row": row}, eventKey: trig + ":" + set + ":" + row}
				if i == maxRowsPerChange {
					ev.rowID = ""
					cw.recordSkip(ctx, ev, clock(), fmt.Sprintf("Skipped: %d more rows changed at once", len(rows)-i))
					break
				}
				runWorkflow(ctx, cw, ev)
			}
		}
	}
}

// changedRows are the changed rows a row_changed rule hears: every one when
// it watches no field, else those whose changed fields include one it
// watches. Pure.
func changedRows(rows []string, fields map[string][]string, watch []string) []string {
	if len(watch) == 0 {
		return rows
	}
	var out []string
	for _, r := range rows {
		if slices.ContainsFunc(fields[r], func(f string) bool { return slices.Contains(watch, f) }) {
			out = append(out, r)
		}
	}
	return out
}

// idList reads a list of ids as an event carries it: []string in
// process, []interface{} once through JSON. Pure.
func idList(v interface{}) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []interface{}:
		out := make([]string, 0, len(t))
		for _, x := range t {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// rowFields reads row_field_ids (row id to its changed fields' ids). Pure.
func rowFields(v interface{}) map[string][]string {
	switch t := v.(type) {
	case map[string][]string:
		return t
	case map[string]interface{}:
		out := make(map[string][]string, len(t))
		for k, x := range t {
			out[k] = idList(x)
		}
		return out
	}
	return nil
}
