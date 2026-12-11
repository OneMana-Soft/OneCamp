package business

// A table's rules (#83, rules83; tableRules.go): who may read and keep them,
// what a saved rule may name, and whom it acts as.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
)

// errViewerOnly stands in for DataTable's answer to one who opens the table
// but may not change it.
var errViewerOnly = errors.New("not authorized for this table")

// tableRulesWorld stands in for a table, its fields and its rules.
type tableRulesWorld struct {
	table    uuid.UUID
	fields   []uuid.UUID
	viewers  map[uuid.UUID]bool // who opens the table
	keepers  map[uuid.UUID]bool // who may change it
	rules    map[uuid.UUID]*workflowModel.Workflow
	count    int
	saved    []workflowModel.Fields
	owners   []string // "rule owner" as setOwner was asked
	runsRead int
}

func person() *userModels.UserInfo {
	return &userModels.UserInfo{UserPostgresInfo: userModels.User{Id: uuid.New()}}
}

func newTableRulesWorld(t *testing.T) *tableRulesWorld {
	t.Helper()
	w := &tableRulesWorld{table: uuid.New(), fields: []uuid.UUID{uuid.New(), uuid.New()},
		viewers: map[uuid.UUID]bool{}, keepers: map[uuid.UUID]bool{}, rules: map[uuid.UUID]*workflowModel.Workflow{}}
	oldSay, oldFields, oldCount, oldList, oldRuns := tableSay, tableFields, countTableRules, listTableRules, listTableRuns
	oldCreate, oldGet, oldUpdate, oldOwner, oldOn, oldDelete, oldReload, oldAccess := createRule, getRule, updateRule, setOwner, setRuleOn, deleteRule, reloadRules, access
	t.Cleanup(func() {
		tableSay, tableFields, countTableRules, listTableRules, listTableRuns = oldSay, oldFields, oldCount, oldList, oldRuns
		createRule, getRule, updateRule, setOwner, setRuleOn, deleteRule, reloadRules, access = oldCreate, oldGet, oldUpdate, oldOwner, oldOn, oldDelete, oldReload, oldAccess
	})
	tableSay = func(_ context.Context, table uuid.UUID, who *userModels.UserInfo, manage bool) error {
		id := who.UserPostgresInfo.Id
		switch {
		case table != w.table || !w.viewers[id]:
			return errNoTable
		case manage && !w.keepers[id]:
			return errViewerOnly
		}
		return nil
	}
	tableFields = func(context.Context, uuid.UUID) ([]*dataTableModel.Field, error) {
		out := make([]*dataTableModel.Field, 0, len(w.fields))
		for _, id := range w.fields {
			out = append(out, &dataTableModel.Field{Id: id, TableId: w.table})
		}
		return out, nil
	}
	countTableRules = func(context.Context, uuid.UUID) (int, error) { return w.count, nil }
	listTableRules = func(context.Context, uuid.UUID) ([]*workflowModel.Workflow, error) { return nil, nil }
	listTableRuns = func(context.Context, uuid.UUID, *uuid.UUID, *time.Time, int) ([]*workflowModel.Run, error) {
		w.runsRead++
		return []*workflowModel.Run{}, nil
	}
	createRule = func(_ context.Context, owner uuid.UUID, f workflowModel.Fields) (uuid.UUID, error) {
		id := uuid.New()
		w.saved = append(w.saved, f)
		w.rules[id] = &workflowModel.Workflow{Id: id, CreatedBy: owner, TableId: f.TableId, Name: f.Name}
		return id, nil
	}
	getRule = func(_ context.Context, id uuid.UUID) (*workflowModel.Workflow, error) { return w.rules[id], nil }
	updateRule = func(_ context.Context, _ uuid.UUID, f workflowModel.Fields) error {
		w.saved = append(w.saved, f)
		return nil
	}
	setOwner = func(_ context.Context, id, owner uuid.UUID) error {
		w.owners = append(w.owners, id.String()+" "+owner.String())
		return nil
	}
	setRuleOn = func(context.Context, uuid.UUID, bool) error { return nil }
	deleteRule = func(context.Context, uuid.UUID) error { return nil }
	reloadRules = func(context.Context) error { return nil }
	access = ownerAccess{
		readsChannel: func(context.Context, string, string) (bool, error) { return true, nil },
		inProject:    func(context.Context, string, string) (bool, error) { return true, nil },
	}
	return w
}

// keeper is one who may change the table; viewer one who only opens it.
func (w *tableRulesWorld) keeper() *userModels.UserInfo {
	p := w.viewer()
	w.keepers[p.UserPostgresInfo.Id] = true
	return p
}

func (w *tableRulesWorld) viewer() *userModels.UserInfo {
	p := person()
	w.viewers[p.UserPostgresInfo.Id] = true
	return p
}

// input is a valid rule of the table: when a row's first field changes and
// its second is set, set the first.
func (w *tableRulesWorld) input() WorkflowInput {
	first, second := w.fields[0].String(), w.fields[1].String()
	return WorkflowInput{Name: "Close won deals", TriggerType: workflowModel.TriggerRowChanged,
		TriggerConfig: map[string]interface{}{"fields": []interface{}{first}},
		Conditions:    Conditions{Items: []Condition{{Field: cellPrefix + second, Op: "is_set"}}},
		Actions:       []WorkflowAction{{Type: ActionSetCells, Cells: map[string]interface{}{first: "Won"}}}}
}

// A keeper saves a rule of the table that names its fields; the rule is the
// table's and acts as them.
func TestAKeeperSavesATableRule(t *testing.T) {
	w := newTableRulesWorld(t)
	keeper := w.keeper()

	got, err := CreateTableRule(context.Background(), keeper, w.table, w.input())

	if err != nil || got == nil || got.CreatedBy != keeper.UserPostgresInfo.Id {
		t.Fatalf("%v %+v", err, got)
	}
	f := w.saved[0]
	if f.TableId == nil || *f.TableId != w.table || f.ProjectId != nil || f.TriggerConfigJSON != `{"fields":["`+w.fields[0].String()+`"]}` {
		t.Fatalf("saved %+v", f)
	}
}

// prepareTableRule refuses a rule that names another table's fields
// (watched, tested or set), watches anything but a list of field ids (a rule
// that would be saved and never compile), one asked for through a token, and
// one asked for by whoever may not change the table; nothing is saved.
func TestATableRuleNamesOnlyItsTablesFieldsAndKeepers(t *testing.T) {
	w := newTableRulesWorld(t)
	keeper, viewer, outsider := w.keeper(), w.viewer(), person()
	elsewhere := uuid.NewString()
	watched, tested, set, source := w.input(), w.input(), w.input(), w.input()
	watched.TriggerConfig = map[string]interface{}{"fields": []interface{}{elsewhere}}
	notAnID, notAList := w.input(), w.input()
	notAnID.TriggerConfig = map[string]interface{}{"fields": []interface{}{w.fields[0].String(), 5.0}}
	notAList.TriggerConfig = map[string]interface{}{"fields": w.fields[0].String()}
	tested.Conditions.Items[0].Field = cellPrefix + elsewhere
	set.Actions[0].Cells = map[string]interface{}{elsewhere: "Won"}
	source.TriggerType, source.TriggerConfig = workflowModel.TriggerRowCreated, map[string]interface{}{"source": "a rumour"}
	token := helpers.WithActsThroughToken(context.Background())
	for _, c := range []struct {
		name string
		ctx  context.Context
		who  *userModels.UserInfo
		in   WorkflowInput
		want func(error) bool
	}{
		{"another table's watched field", context.Background(), keeper, watched, says("a rule watches this table's fields")},
		{"a watched field that isn't an id", context.Background(), keeper, notAnID, says("a watched field is named by its id")},
		{"watched fields that aren't a list", context.Background(), keeper, notAList, says("a watched field is named by its id")},
		{"another table's tested field", context.Background(), keeper, tested, says("a rule tests this table's fields")},
		{"another table's set field", context.Background(), keeper, set, says("a rule sets this table's fields")},
		{"a source rows aren't made by", context.Background(), keeper, source, says("a row is made by a person, a form, the API or an agent")},
		{"through a token", token, keeper, w.input(), func(err error) bool { return errors.Is(err, ErrThroughToken) }},
		{"a viewer", context.Background(), viewer, w.input(), func(err error) bool { return errors.Is(err, errViewerOnly) }},
		{"an outsider", context.Background(), outsider, w.input(), IsNoTable},
	} {
		in := c.in
		if _, err := prepareTableRule(c.ctx, w.table, c.who, &in); !c.want(err) {
			t.Errorf("%s: %v", c.name, err)
		}
		in = c.in
		if _, err := CreateTableRule(c.ctx, c.who, w.table, in); !c.want(err) {
			t.Errorf("%s, saved: %v", c.name, err)
		}
	}
	if len(w.saved) != 0 {
		t.Fatalf("saved %d", len(w.saved))
	}
}

// Whoever saves a rule or turns it on becomes the one it acts as; a rule of
// another table isn't there to change.
func TestWhoeverSavesOrTurnsOnARuleBecomesItsOwner(t *testing.T) {
	w := newTableRulesWorld(t)
	maker, admin := w.keeper(), w.keeper()
	ctx := context.Background()
	rule, err := CreateTableRule(ctx, maker, w.table, w.input())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := UpdateTableRule(ctx, admin, w.table, rule.Id, w.input()); err != nil {
		t.Fatal(err)
	}
	if err := SetTableRuleActive(ctx, maker, w.table, rule.Id, false); err != nil {
		t.Fatal(err)
	}
	if err := SetTableRuleActive(ctx, maker, w.table, rule.Id, true); err != nil {
		t.Fatal(err)
	}

	want := []string{rule.Id.String() + " " + admin.UserPostgresInfo.Id.String(), rule.Id.String() + " " + maker.UserPostgresInfo.Id.String()}
	if len(w.owners) != 2 || w.owners[0] != want[0] || w.owners[1] != want[1] {
		t.Fatalf("owners %v, want %v", w.owners, want)
	}
	theirs := uuid.New()
	w.rules[theirs] = &workflowModel.Workflow{Id: theirs, TableId: &[]uuid.UUID{uuid.New()}[0]}
	if _, err := UpdateTableRule(ctx, maker, w.table, theirs, w.input()); !IsNotThisTable(err) {
		t.Errorf("another table's rule, saved: %v", err)
	}
	if err := DeleteTableRule(ctx, maker, w.table, theirs); !IsNotThisTable(err) {
		t.Errorf("another table's rule, deleted: %v", err)
	}
	if err := DeleteTableRule(ctx, w.viewer(), w.table, rule.Id); !errors.Is(err, errViewerOnly) {
		t.Errorf("a viewer deleted: %v", err)
	}
}

// A table holds at most MaxRulesPerTable rules.
func TestATableHoldsAtMostItsRules(t *testing.T) {
	w := newTableRulesWorld(t)
	w.count = workflowModel.MaxRulesPerTable
	if _, err := CreateTableRule(context.Background(), w.keeper(), w.table, w.input()); !errors.Is(err, ErrTooManyTableRules) || len(w.saved) != 0 {
		t.Fatalf("%v, saved %d", err, len(w.saved))
	}
}

// Whoever opens the table reads its rules and runs; an outsider reads
// nothing, not even whether the table is there.
func TestOnlyTheTablesViewersReadItsRulesAndRuns(t *testing.T) {
	w := newTableRulesWorld(t)
	ctx := context.Background()
	rules, err := ListTableRules(ctx, w.viewer(), w.table)
	if err != nil || rules == nil || len(rules) != 0 {
		t.Fatalf("a viewer's rules: %v %v", rules, err)
	}
	if _, err := ListTableRuns(ctx, w.viewer(), w.table, nil, nil, 50); err != nil || w.runsRead != 1 {
		t.Fatalf("a viewer's runs: %v (%d reads)", err, w.runsRead)
	}
	outsider := person()
	if _, err := ListTableRules(ctx, outsider, w.table); !IsNoTable(err) {
		t.Errorf("an outsider's rules: %v", err)
	}
	if _, err := ListTableRuns(ctx, outsider, w.table, nil, nil, 50); !IsNoTable(err) || w.runsRead != 1 {
		t.Errorf("an outsider's runs: %v (%d reads)", err, w.runsRead)
	}
}

func says(msg string) func(error) bool {
	return func(err error) bool { return err != nil && err.Error() == msg }
}
