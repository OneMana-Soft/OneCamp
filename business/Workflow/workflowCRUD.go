package business

// CRUD + validation for workflows. Admin-managed (workspace automation is an
// admin concern, like webhooks and slash commands). Every write reloads the
// in-memory engine so changes take effect immediately without a restart.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	taskPriority "github.com/akashc777/OneCamp/business/TaskPriority"
	"github.com/akashc777/OneCamp/helpers"
	workflowModel "github.com/akashc777/OneCamp/models/postgres/Workflow"
	"github.com/google/uuid"
)

// Limits keep a single rule sane and bound the engine's per-event work.
const (
	maxNameLen    = 120
	maxKeywords   = 25
	maxKeywordLen = 80
	maxReplyLen   = 4000
	maxBotNameLen = 80
)

// WorkflowInput is the create/update payload from the admin controller.
type WorkflowInput struct {
	Name          string
	IsActive      bool
	TriggerType   string                 // defaults to message_posted when empty
	TriggerConfig map[string]interface{} // per-trigger params
	BotName       string                 // optional per-workflow bot label
	ChannelID     string                 // optional; "" = any channel
	Keywords      []string
	MatchType     string // any | all
	Actions       []WorkflowAction
	// A project rule's project ("" for a workspace workflow); set by the
	// project's routes, never by the body.
	ProjectID string
	// A table rule's table ("" for every other rule); set by the table's
	// routes, never by the body.
	TableID string
	// Conditions are read against the task when a task rule runs; ElseActions
	// run when they don't hold (task rules only).
	Conditions  Conditions
	ElseActions []WorkflowAction
}

// validate normalizes and checks an input, returning the channel UUID (or nil)
// validatedWorkflow holds the normalized, persist-ready form of an input.
type validatedWorkflow struct {
	channelID         *uuid.UUID
	triggerType       string
	triggerConfigJSON string
	botName           *string
	keywordsJSON      string
	actionsJSON       string
	elseActionsJSON   string
	conditionsJSON    string
	projectID         *uuid.UUID
	tableID           *uuid.UUID
}

// fields is the row a validated input saves.
func (v *validatedWorkflow) fields(in *WorkflowInput) workflowModel.Fields {
	return workflowModel.Fields{
		Name: in.Name, IsActive: in.IsActive, TriggerType: v.triggerType, TriggerConfigJSON: v.triggerConfigJSON,
		BotName: v.botName, ChannelId: v.channelID, KeywordsJSON: v.keywordsJSON, MatchType: in.MatchType,
		ActionsJSON: v.actionsJSON, ProjectId: v.projectID, TableId: v.tableID, ConditionsJSON: v.conditionsJSON, ElseActionsJSON: v.elseActionsJSON,
	}
}

// workflowRefused is a check that refused, in the person's words: theirs to
// change, not ours to retry, so an install answers it 400 as the builder
// does, not 500 (CR-444 D1).
func workflowRefused(msg string) error {
	return &helpers.Refusal{Status: http.StatusBadRequest, Msg: msg}
}

// validate normalizes and checks an input, returning the persist-ready form.
func validate(in *WorkflowInput) (*validatedWorkflow, error) {
	out := &validatedWorkflow{}

	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(in.Name) > maxNameLen {
		return nil, fmt.Errorf("name is too long (max %d)", maxNameLen)
	}

	// Trigger type (default to message_posted for back-compat / empty input).
	out.triggerType = strings.TrimSpace(in.TriggerType)
	if out.triggerType == "" {
		out.triggerType = workflowModel.TriggerMessagePosted
	}
	if !workflowModel.ValidTriggerType(out.triggerType) {
		return nil, fmt.Errorf("unsupported trigger type %q", out.triggerType)
	}
	// Reject triggers the engine doesn't actively evaluate yet, so an admin
	// can't create a workflow that silently never runs.
	if !IsEngineTrigger(out.triggerType) {
		return nil, fmt.Errorf("trigger type %q is not available yet", out.triggerType)
	}

	// Trigger config (optional JSON object). Marshal defensively; default {}.
	if len(in.TriggerConfig) == 0 {
		out.triggerConfigJSON = "{}"
	} else {
		b, merr := json.Marshal(in.TriggerConfig)
		if merr != nil {
			return nil, fmt.Errorf("invalid trigger config")
		}
		out.triggerConfigJSON = string(b)
	}

	// Bot label (optional per-workflow override).
	if bn := strings.TrimSpace(in.BotName); bn != "" {
		if len(bn) > maxBotNameLen {
			return nil, fmt.Errorf("bot name too long (max %d)", maxBotNameLen)
		}
		out.botName = &bn
	}

	// Channel scope (optional). Keyword triggers (message_posted) may scope to
	// a channel; non-message triggers may also be channel-scoped where it makes
	// sense (e.g. user_joined_channel). An empty value means "any".
	if strings.TrimSpace(in.ChannelID) != "" {
		id, perr := uuid.Parse(strings.TrimSpace(in.ChannelID))
		if perr != nil {
			return nil, fmt.Errorf("invalid channel_id")
		}
		out.channelID = &id
	}

	// Keywords (only meaningful for message_posted, but harmless to store).
	if len(in.Keywords) > maxKeywords {
		return nil, fmt.Errorf("too many keywords (max %d)", maxKeywords)
	}
	cleanKeywords := make([]string, 0, len(in.Keywords))
	for _, kw := range in.Keywords {
		kw = strings.TrimSpace(kw)
		if kw == "" {
			continue
		}
		if len(kw) > maxKeywordLen {
			return nil, fmt.Errorf("keyword too long (max %d)", maxKeywordLen)
		}
		cleanKeywords = append(cleanKeywords, kw)
	}

	// Match type.
	if in.MatchType != workflowModel.MatchAll {
		in.MatchType = workflowModel.MatchAny
	}

	// Actions.
	timed := out.triggerType == workflowModel.TriggerSchedule || isDueTrigger(out.triggerType)
	if strings.TrimSpace(in.TableID) != "" {
		id, perr := uuid.Parse(strings.TrimSpace(in.TableID))
		if perr != nil || strings.TrimSpace(in.ProjectID) != "" {
			return nil, fmt.Errorf("invalid table")
		}
		out.tableID = &id
		if !isRowTrigger(out.triggerType) {
			return nil, fmt.Errorf("a table's rules start from a row being made or changed")
		}
	} else if isRowTrigger(out.triggerType) {
		return nil, fmt.Errorf("rules on rows are a table's rules")
	} else if strings.TrimSpace(in.ProjectID) != "" {
		id, perr := uuid.Parse(strings.TrimSpace(in.ProjectID))
		if perr != nil {
			return nil, fmt.Errorf("invalid project")
		}
		out.projectID = &id
		if !isTaskTrigger(out.triggerType) && out.triggerType != workflowModel.TriggerSchedule {
			return nil, fmt.Errorf("a project's rules start from something that happens to a task, or on a schedule")
		}
	} else if timed {
		return nil, fmt.Errorf("schedules and due dates are for a project's rules")
	} else if out.triggerType == workflowModel.TriggerFormSubmitted {
		return nil, fmt.Errorf("a form's rules are a project's rules")
	} else if out.triggerType == workflowModel.TriggerApprovalDecided {
		return nil, fmt.Errorf("an approval's rules are a project's rules")
	} else if out.triggerType == workflowModel.TriggerTaskArrived {
		return nil, fmt.Errorf("rules on arriving work are a project's rules")
	}

	mode := modeOf(out.triggerType, in.TriggerConfig)
	// A row's conditions read its cells, a task's its fields: neither the
	// other's (after the trim validate gives them below).
	if err := in.Conditions.validate(); err != nil {
		return nil, err
	}
	if err := in.Conditions.forMode(mode == modeRow); err != nil {
		return nil, err
	}
	if mode == modeEvent && (len(in.Conditions.Items) > 0 || len(in.ElseActions) > 0) {
		return nil, fmt.Errorf("conditions and an otherwise branch are for rules about tasks")
	}
	if mode == modeOnce && (len(in.Conditions.Items) > 0 || len(in.ElseActions) > 0) {
		return nil, fmt.Errorf("a schedule that makes a task has no conditions; to act on tasks that match, run it for each task")
	}
	if mode == modeEachTask && len(in.ElseActions) > 0 {
		return nil, fmt.Errorf("a schedule for each task has no otherwise: its conditions choose the tasks")
	}
	// Every door: deciding, and testing the door, are for arriving work only
	// (after the conditions are trimmed, so a padded field is the field).
	if err := arrivalOnly(out.triggerType, in.Conditions, in.Actions, in.ElseActions); err != nil {
		return nil, err
	}
	if len(in.Actions) == 0 {
		return nil, fmt.Errorf("at least one action is required")
	}
	limit := MaxActionsPerWorkflow
	if mode != modeEvent {
		limit = MaxActionsPerBranch
	}
	if len(in.Actions) > limit || len(in.ElseActions) > limit {
		return nil, fmt.Errorf("too many actions (max %d)", limit)
	}
	if err := validateActions(in.Actions, out.triggerType, mode); err != nil {
		return nil, err
	}
	if err := validateActions(in.ElseActions, out.triggerType, mode); err != nil {
		return nil, err
	}

	kwBytes, _ := json.Marshal(cleanKeywords)
	actBytes, _ := json.Marshal(in.Actions)
	elseActions := in.ElseActions
	if elseActions == nil {
		elseActions = []WorkflowAction{}
	}
	elseBytes, _ := json.Marshal(elseActions)
	condBytes, _ := json.Marshal(in.Conditions)
	out.keywordsJSON = string(kwBytes)
	out.actionsJSON = string(actBytes)
	out.elseActionsJSON = string(elseBytes)
	out.conditionsJSON = string(condBytes)
	return out, nil
}

// What a rule's steps act on.
const (
	// modeEvent: a workspace workflow's event (a message, a join, a call).
	modeEvent = iota
	// modeTask: the task an event or a due date is about.
	modeTask
	// modeOnce: a schedule that makes a task; the steps after it act on it.
	modeOnce
	// modeEachTask: a schedule that acts for each task its conditions hold
	// for.
	modeEachTask
	// modeRow: the row a table's event is about (rowTrigger.go).
	modeRow
)

// modeOf is what a rule's steps act on.
func modeOf(triggerType string, cfg map[string]interface{}) int {
	switch {
	case triggerType == workflowModel.TriggerSchedule:
		if each, _ := cfg["each_task"].(bool); each {
			return modeEachTask
		}
		return modeOnce
	case isTaskTrigger(triggerType):
		return modeTask
	case isRowTrigger(triggerType):
		return modeRow
	}
	return modeEvent
}

// validateActions checks one branch's actions for a trigger, tidying them.
func validateActions(actions []WorkflowAction, triggerType string, mode int) error {
	made := false
	for i := range actions {
		act := &actions[i]
		if isRowAction(act.Type) {
			if mode != modeRow {
				return fmt.Errorf("%s works on the row a table's rule is about", act.Type)
			}
			if err := validateRowAction(act); err != nil {
				return err
			}
			continue
		}
		if mode == modeRow && act.Type != ActionReply && act.Type != ActionCreateTask {
			return fmt.Errorf("a table's rule changes the row, posts to a channel or makes a task")
		}
		if isTaskAction(act.Type) {
			switch {
			case mode == modeEvent:
				return fmt.Errorf("%s works on the task a rule is about; pick a task trigger", act.Type)
			case mode == modeOnce && !made:
				return fmt.Errorf("make the task first: a schedule's steps act on the task it makes")
			}
			if err := validateTaskAction(act); err != nil {
				return err
			}
			continue
		}
		if mode == modeEachTask {
			return fmt.Errorf("a schedule for each task acts on those tasks")
		}
		if mode == modeOnce && act.Type != ActionCreateTask {
			return fmt.Errorf("a schedule makes a task, then acts on it")
		}
		if mode == modeOnce && made {
			return fmt.Errorf("a schedule makes one task a run")
		}
		if act.Type == ActionCreateTask {
			made = true
		}
		switch act.Type {
		case ActionReply, ActionReplyEphemeral:
			act.Text = strings.TrimSpace(act.Text)
			if act.Text == "" {
				return fmt.Errorf("reply action requires text")
			}
			if len(act.Text) > maxReplyLen {
				return fmt.Errorf("reply text too long (max %d)", maxReplyLen)
			}
		case ActionCreateTask:
			act.ProjectID = strings.TrimSpace(act.ProjectID)
			if act.ProjectID == "" {
				return fmt.Errorf("create_task action requires project_id")
			}
			if _, perr := uuid.Parse(act.ProjectID); perr != nil {
				return fmt.Errorf("create_task action has invalid project_id")
			}
			act.TaskName = strings.TrimSpace(act.TaskName)
			// Only message_posted carries triggering text to default the task
			// name from. For other triggers an explicit task name is required.
			if act.TaskName == "" && triggerType != workflowModel.TriggerMessagePosted {
				return fmt.Errorf("create_task action requires a task name for this trigger")
			}
			act.Priority = strings.ToLower(strings.TrimSpace(act.Priority))
			// Empty: the task has no priority.
			if !taskPriority.IsOrNone(act.Priority) {
				return fmt.Errorf("create_task priority must be urgent, high, medium or low, or none")
			}
		case ActionWarnUser:
			act.Text = strings.TrimSpace(act.Text)
			if act.Text == "" {
				return fmt.Errorf("warn_user action requires text")
			}
			if len(act.Text) > maxReplyLen {
				return fmt.Errorf("warn_user text too long (max %d)", maxReplyLen)
			}
		case ActionDeleteMessage:
			// Deletes the triggering message — only the message_posted trigger
			// carries one. Reject on other triggers so the rule isn't a silent
			// no-op.
			if triggerType != workflowModel.TriggerMessagePosted {
				return fmt.Errorf("delete_message is only available for the 'message posted' trigger")
			}
		case ActionFlagToChannel:
			act.TargetChannelID = strings.TrimSpace(act.TargetChannelID)
			if act.TargetChannelID == "" {
				return fmt.Errorf("flag_to_channel action requires a target channel")
			}
			if _, perr := uuid.Parse(act.TargetChannelID); perr != nil {
				return fmt.Errorf("flag_to_channel action has invalid target channel")
			}
			if triggerType != workflowModel.TriggerMessagePosted {
				return fmt.Errorf("flag_to_channel is only available for the 'message posted' trigger")
			}
		default:
			return fmt.Errorf("unknown action type %q", act.Type)
		}
	}
	return nil
}

// Actor is the user performing a workflow management action, with the
// authority bits needed for ownership/permission decisions.
type Actor struct {
	UserID  uuid.UUID
	IsAdmin bool
}

// canManage reports whether the actor may edit/toggle/delete a given workflow.
// Admins manage any workflow; a non-admin manages only the ones they created
// (helpers.OwnerOrAdmin: one with no recorded creator is the admins' alone).
func canManage(a Actor, wf *workflowModel.Workflow) bool {
	return wf != nil && helpers.OwnerOrAdmin(&wf.CreatedBy, a.UserID, a.IsAdmin)
}

// errForbidden signals the actor isn't allowed to manage the target workflow.
var errForbidden = fmt.Errorf("not authorized to manage this workflow")

// errNotFound signals the workflow doesn't exist (or was deleted).
var errNotFound = fmt.Errorf("workflow not found")

// CreateWorkflow validates, persists, and hot-reloads a new workflow.
func CreateWorkflow(ctx context.Context, in WorkflowInput, createdBy uuid.UUID) (*workflowModel.Workflow, error) {
	if helpers.ActsThroughToken(ctx) {
		return nil, ErrThroughToken
	}
	in.ProjectID = "" // a project's rules are made in the project
	if err := normalizeTaskStatusTrigger(ctx, &in); err != nil {
		return nil, err
	}
	v, err := validate(&in)
	if err != nil {
		// validate reads nothing: what it refuses is the input's.
		return nil, workflowRefused(err.Error())
	}
	if err := access.checkScope(ctx, createdBy.String(), v.channelID, v.triggerType, in.TriggerConfig); err != nil {
		return nil, err
	}
	id, err := workflowModel.CreateWorkflow(ctx, createdBy, v.fields(&in))
	if err != nil {
		return nil, err
	}
	_ = reload(ctx)
	return workflowModel.GetWorkflowByID(ctx, id)
}

// UpdateWorkflow validates, persists edits, and hot-reloads. The actor must be
// allowed to manage the target workflow (admin, or its creator).
func UpdateWorkflow(ctx context.Context, id uuid.UUID, in WorkflowInput, actor Actor) (*workflowModel.Workflow, error) {
	if helpers.ActsThroughToken(ctx) {
		return nil, ErrThroughToken
	}
	in.ProjectID = ""
	existing, err := workflowModel.GetWorkflowByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, errNotFound
	}
	if !canManage(actor, existing) {
		return nil, errForbidden
	}
	if ownedElsewhere(existing) {
		return nil, errProjectRule
	}
	if err := normalizeTaskStatusTrigger(ctx, &in); err != nil {
		return nil, err
	}
	v, err := validate(&in)
	if err != nil {
		return nil, err
	}
	// The workflow runs as the person who made it, whoever edits it.
	if err := access.checkScope(ctx, existing.CreatedBy.String(), v.channelID, v.triggerType, in.TriggerConfig); err != nil {
		return nil, err
	}
	if err := workflowModel.UpdateWorkflow(ctx, id, v.fields(&in)); err != nil {
		return nil, err
	}
	_ = reload(ctx)
	return workflowModel.GetWorkflowByID(ctx, id)
}

// SetActive toggles a workflow and hot-reloads, enforcing manage permission.
func SetActive(ctx context.Context, id uuid.UUID, isActive bool, actor Actor) error {
	existing, err := workflowModel.GetWorkflowByID(ctx, id)
	if err != nil {
		return err
	}
	if existing == nil {
		return errNotFound
	}
	if !canManage(actor, existing) {
		return errForbidden
	}
	if ownedElsewhere(existing) {
		return errProjectRule
	}
	if err := workflowModel.SetWorkflowActive(ctx, id, isActive); err != nil {
		return err
	}
	_ = reload(ctx)
	return nil
}

// DeleteWorkflow soft-deletes a workflow and hot-reloads, enforcing manage
// permission.
func DeleteWorkflow(ctx context.Context, id uuid.UUID, actor Actor) error {
	existing, err := workflowModel.GetWorkflowByID(ctx, id)
	if err != nil {
		return err
	}
	if existing == nil {
		return errNotFound
	}
	if !canManage(actor, existing) {
		return errForbidden
	}
	if ownedElsewhere(existing) {
		return errProjectRule
	}
	if err := workflowModel.SoftDeleteWorkflow(ctx, id); err != nil {
		return err
	}
	_ = reload(ctx)
	return nil
}

// ListWorkflows returns workflows visible to the actor: admins see all,
// members see only the ones they created.
func ListWorkflows(ctx context.Context, actor Actor) ([]*workflowModel.Workflow, error) {
	if actor.IsAdmin {
		return workflowModel.ListWorkflows(ctx)
	}
	return workflowModel.ListWorkflowsByCreator(ctx, actor.UserID)
}

// GetWorkflow returns a single workflow by id if the actor may view it.
func GetWorkflow(ctx context.Context, id uuid.UUID, actor Actor) (*workflowModel.Workflow, error) {
	wf, err := workflowModel.GetWorkflowByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if wf == nil {
		return nil, nil
	}
	if !canManage(actor, wf) {
		return nil, errForbidden
	}
	if ownedElsewhere(wf) {
		return nil, errProjectRule
	}
	return wf, nil
}

// ownedElsewhere is a rule a project or a table keeps, which the workspace's
// workflow routes neither show nor change: their own routes check standing
// in the project or the table, which these don't.
func ownedElsewhere(wf *workflowModel.Workflow) bool {
	return wf.ProjectId != nil || wf.TableId != nil
}

// IsForbidden / IsNotFound let the controller map business errors to HTTP codes.
func IsForbidden(err error) bool { return err == errForbidden }
func IsNotFound(err error) bool  { return err == errNotFound }
