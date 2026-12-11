package business

// A table's rules (#83 on the one engine, rules83), as projectRules.go keeps a
// project's: the same validate, the same engine, the same runs. Who may do
// what is decided here, as the owner of the table decides it (business/
// DataTable): anyone who can open the table sees its rules and their runs;
// whoever may change the table (its creator or an admin, CanManage) makes,
// changes, turns on or off and deletes them; never through a token; and a
// rule acts as whoever saved it or turned it on last.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/helpers"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
)

// errNotThisTable is a rule from another table (or none).
var errNotThisTable = errors.New("that rule isn't in this table")

// errNoTable is a table the caller can't open: not there, to them, whatever
// they asked of its rules (an outsider learns nothing of it).
var errNoTable = errors.New("that table isn't there")

// ErrTooManyTableRules is a table at its cap.
var ErrTooManyTableRules = fmt.Errorf("a table has at most %d rules", workflowModel.MaxRulesPerTable)

// Seams for tests: the table's say, its fields, and its rules and runs.
var (
	// tableSay is nil when who may see (or, manage, keep) the table's
	// rules: errNoTable when they can't open the table, and DataTable's
	// forbidden only for one who opens it but may not change it. A keeper
	// is decided in one read; a refusal reads again to say which.
	tableSay = func(ctx context.Context, table uuid.UUID, who *userModels.UserInfo, manage bool) error {
		a := dataTableBusiness.Actor{UserID: who.UserPostgresInfo.Id, IsAdmin: who.UserPostgresInfo.IsAdmin}
		check := dataTableBusiness.CanView
		if manage {
			check = dataTableBusiness.CanManage
		}
		err := check(ctx, table, a)
		if manage && dataTableBusiness.IsForbidden(err) && dataTableBusiness.CanView(ctx, table, a) == nil {
			return err
		}
		if dataTableBusiness.IsForbidden(err) || dataTableBusiness.IsNotFound(err) {
			return errNoTable
		}
		return err
	}
	tableFields     = dataTableModel.ListFields
	countTableRules = workflowModel.CountByTable
	listTableRules  = workflowModel.ListByTable
	listTableRuns   = workflowModel.ListTableRuns
)

// IsNotThisTable says whether err is a rule that isn't the table's.
func IsNotThisTable(err error) bool { return errors.Is(err, errNotThisTable) }

// IsNoTable says whether err is a table the caller can't open.
func IsNoTable(err error) bool { return errors.Is(err, errNoTable) }

// prepareTableRule fills a table rule's input and checks it against the
// table: its fields, the cells its steps set, the channel it posts to.
func prepareTableRule(ctx context.Context, table uuid.UUID, who *userModels.UserInfo, in *WorkflowInput) (*validatedWorkflow, error) {
	if helpers.ActsThroughToken(ctx) {
		return nil, ErrThroughToken
	}
	if err := tableSay(ctx, table, who, true); err != nil {
		return nil, err
	}
	in.TableID, in.ProjectID = table.String(), ""
	in.ChannelID = strings.TrimSpace(in.ChannelID)
	cfg := map[string]interface{}{}
	switch in.TriggerType {
	case workflowModel.TriggerRowCreated:
		if s, _ := in.TriggerConfig["source"].(string); s != "" && s != "any" {
			if !slices.Contains(rowSources, s) {
				return nil, fmt.Errorf("a row is made by a person, a form, the API or an agent")
			}
			cfg["source"] = s
		}
	case workflowModel.TriggerRowChanged:
		// The fields it watches, each by its id (checked against the
		// table's below): anything else would be saved and never compile.
		if v := in.TriggerConfig["fields"]; v != nil {
			raw, list := v.([]interface{})
			ids := idList(raw)
			if !list || len(ids) != len(raw) {
				return nil, fmt.Errorf("a watched field is named by its id")
			}
			if len(ids) > 0 {
				cfg["fields"] = ids
			}
		}
	}
	in.TriggerConfig = cfg
	v, err := validate(in)
	if err != nil {
		return nil, err
	}
	fields, err := tableFields(ctx, table)
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(fields))
	for _, f := range fields {
		known[f.Id.String()] = true
	}
	unknown := func(id string) bool { return !known[id] }
	for _, f := range idList(cfg["fields"]) {
		if unknown(f) {
			return nil, fmt.Errorf("a rule watches this table's fields")
		}
	}
	for _, c := range in.Conditions.Items {
		if unknown(strings.TrimPrefix(c.Field, cellPrefix)) {
			return nil, fmt.Errorf("a rule tests this table's fields")
		}
	}
	for _, branch := range [][]WorkflowAction{in.Actions, in.ElseActions} {
		for _, act := range branch {
			for id := range act.Cells {
				if unknown(id) {
					return nil, fmt.Errorf("a rule sets this table's fields")
				}
			}
			if act.Type == ActionReply && in.ChannelID == "" {
				return nil, fmt.Errorf("pick the channel the rule posts to")
			}
		}
	}
	// A channel it posts to is one its owner reads (access.go checkScope).
	if err := access.checkScope(ctx, who.UserPostgresInfo.Id.String(), v.channelID, v.triggerType, nil); err != nil {
		return nil, err
	}
	return v, nil
}

// ruleInTable reads a rule and checks it is the table's.
func ruleInTable(ctx context.Context, table, id uuid.UUID) (*workflowModel.Workflow, error) {
	wf, err := getRule(ctx, id)
	if err != nil {
		return nil, err
	}
	if wf == nil || wf.TableId == nil || *wf.TableId != table {
		return nil, errNotThisTable
	}
	return wf, nil
}

// CreateTableRule saves a new rule in a table, acting as who.
func CreateTableRule(ctx context.Context, who *userModels.UserInfo, table uuid.UUID, in WorkflowInput) (*workflowModel.Workflow, error) {
	v, err := prepareTableRule(ctx, table, who, &in)
	if err != nil {
		return nil, err
	}
	n, err := countTableRules(ctx, table)
	if err != nil {
		return nil, err
	}
	if n >= workflowModel.MaxRulesPerTable {
		return nil, ErrTooManyTableRules
	}
	id, err := createRule(ctx, who.UserPostgresInfo.Id, v.fields(&in))
	if err != nil {
		return nil, err
	}
	_ = reloadRules(ctx)
	return getRule(ctx, id)
}

// UpdateTableRule saves a table's rule; whoever saves it becomes the one it
// acts as.
func UpdateTableRule(ctx context.Context, who *userModels.UserInfo, table, id uuid.UUID, in WorkflowInput) (*workflowModel.Workflow, error) {
	v, err := prepareTableRule(ctx, table, who, &in)
	if err != nil {
		return nil, err
	}
	if _, err := ruleInTable(ctx, table, id); err != nil {
		return nil, err
	}
	if err := updateRule(ctx, id, v.fields(&in)); err != nil {
		return nil, err
	}
	if err := setOwner(ctx, id, who.UserPostgresInfo.Id); err != nil {
		return nil, err
	}
	_ = reloadRules(ctx)
	return getRule(ctx, id)
}

// SetTableRuleActive turns a table's rule on or off; turning it on makes
// who the one it acts as, and clears why it stopped.
func SetTableRuleActive(ctx context.Context, who *userModels.UserInfo, table, id uuid.UUID, on bool) error {
	if helpers.ActsThroughToken(ctx) {
		return ErrThroughToken
	}
	if err := tableSay(ctx, table, who, true); err != nil {
		return err
	}
	if _, err := ruleInTable(ctx, table, id); err != nil {
		return err
	}
	if err := setRuleOn(ctx, id, on); err != nil {
		return err
	}
	if on {
		if err := setOwner(ctx, id, who.UserPostgresInfo.Id); err != nil {
			return err
		}
	}
	return reloadRules(ctx)
}

// DeleteTableRule deletes a table's rule (soft, as every rule).
func DeleteTableRule(ctx context.Context, who *userModels.UserInfo, table, id uuid.UUID) error {
	if helpers.ActsThroughToken(ctx) {
		return ErrThroughToken
	}
	if err := tableSay(ctx, table, who, true); err != nil {
		return err
	}
	if _, err := ruleInTable(ctx, table, id); err != nil {
		return err
	}
	if err := deleteRule(ctx, id); err != nil {
		return err
	}
	return reloadRules(ctx)
}

// ListTableRules is a table's rules, for anyone who can open the table.
func ListTableRules(ctx context.Context, who *userModels.UserInfo, table uuid.UUID) ([]*workflowModel.Workflow, error) {
	if err := tableSay(ctx, table, who, false); err != nil {
		return nil, err
	}
	rules, err := listTableRules(ctx, table)
	if rules == nil {
		rules = []*workflowModel.Workflow{}
	}
	return rules, err
}

// ListTableRuns is a table's runs (one rule's when ruleID is set), newest
// first, for anyone who can open the table: each names a row of it, which
// they can open too.
func ListTableRuns(ctx context.Context, who *userModels.UserInfo, table uuid.UUID, ruleID *uuid.UUID, before *time.Time, limit int) ([]*workflowModel.Run, error) {
	if err := tableSay(ctx, table, who, false); err != nil {
		return nil, err
	}
	return listTableRuns(ctx, table, ruleID, before, limit)
}
