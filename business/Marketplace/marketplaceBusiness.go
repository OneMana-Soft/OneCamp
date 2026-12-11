// Package business (Marketplace) is the management + install layer for
// shareable templates (agents, workflows, tables, and docs: docTemplates.go)
// (migration 93, simplified in 95).
//
// A template stores the create-input for its kind as a stable JSON payload.
// Install instantiates a fresh copy in the installer's workspace by replaying
// that payload through the SAME business Create functions the app uses, AS the
// installing user — so an install can never create something the user could
// not create by hand. For kinds that are capability-gated in the app (agents,
// workflows), install re-checks that capability.
package business

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	agentBusiness "github.com/akashc777/OneCamp/business/AIAgent"
	authz "github.com/akashc777/OneCamp/business/Authz"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	docBusiness "github.com/akashc777/OneCamp/business/Doc"
	workflowBusiness "github.com/akashc777/OneCamp/business/Workflow"
	marketplaceDomain "github.com/akashc777/OneCamp/domain/Marketplace"
	"github.com/akashc777/OneCamp/helpers"
	capabilityModels "github.com/akashc777/OneCamp/models/postgres/Capability"
	model "github.com/akashc777/OneCamp/models/postgres/Marketplace"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

const (
	maxNameLen        = 120
	maxDescriptionLen = 2000
	maxIconLen        = 64
	maxPayloadBytes   = 256 * 1024
)

var (
	errForbidden = fmt.Errorf("not authorized")
	errNotFound  = fmt.Errorf("template not found")
)

// IsForbidden / IsNotFound let controllers map to HTTP codes. A doc template
// that isn't there (docBusiness.ErrNoTemplate, wrapped or not) is not found
// too, not a failure to try again (CR-444 D1).
func IsForbidden(err error) bool { return err == errForbidden }
func IsNotFound(err error) bool {
	return errors.Is(err, errNotFound) || errors.Is(err, docBusiness.ErrNoTemplate)
}

// PublishInput is the payload for publishing a template.
type PublishInput struct {
	Kind        string          `json:"kind"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Icon        string          `json:"icon"`
	Payload     json.RawMessage `json:"payload"`
}

// InstallResult tells the FE what was created and where to find it.
type InstallResult struct {
	Kind     string `json:"kind"`
	EntityID string `json:"entity_id"`
	Name     string `json:"name"`
	// The project and channel made around a table template's tables, when
	// asked (InstallOptions.ProjectTeam; around.go).
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	ChannelID   string `json:"channel_id,omitempty"`
	ChannelName string `json:"channel_name,omitempty"`
	// BaseID is the base a table template's tables were made in, when it
	// made one of its own (two tables or more).
	BaseID string `json:"base_id,omitempty"`
}

func optStr(s string) *string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return &s
}

// payloadLimit is how large a kind's payload may be: a board's holds a
// board of a few hundred notes.
func payloadLimit(kind string) int {
	if kind == KindBoard {
		return maxBoardPayloadBytes
	}
	return maxPayloadBytes
}

// Publish validates and stores a new template owned by the user.
func Publish(ctx context.Context, in PublishInput, createdBy uuid.UUID) (*model.Template, error) {
	kind := strings.TrimSpace(in.Kind)
	if !validKind(kind) {
		return nil, fmt.Errorf("invalid template kind")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(name) > maxNameLen {
		return nil, fmt.Errorf("name is too long")
	}
	if len(in.Description) > maxDescriptionLen {
		return nil, fmt.Errorf("description is too long")
	}
	if len(in.Icon) > maxIconLen {
		return nil, fmt.Errorf("icon is too long")
	}
	payload := strings.TrimSpace(string(in.Payload))
	if payload == "" || payload == "null" {
		payload = "{}"
	}
	if len(payload) > payloadLimit(kind) {
		return nil, fmt.Errorf("template payload is too large")
	}
	// Validate the payload is well-formed JSON and decodes for its kind, so a
	// broken template can never be published (and thus never fail at install).
	if _, err := decodeForKind(kind, json.RawMessage(payload)); err != nil {
		return nil, fmt.Errorf("template payload is not valid for kind %s: %w", kind, err)
	}
	// A doc template is stored in its own form: a body with something in it
	// and no block ids, a title and a tile.
	if kind == KindDoc {
		p, err := readDocPayload(payload)
		if err != nil {
			return nil, fmt.Errorf("template payload is not valid for kind %s: %w", kind, err)
		}
		if p, err = normalDocPayload(p, uuid.NewString()); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		payload = string(raw)
	}

	id, err := model.CreateTemplate(ctx, kind, name, optStr(in.Description), optStr(in.Icon), payload, listedForm(kind, payload), createdBy)
	if err != nil {
		return nil, fmt.Errorf("failed to publish template")
	}
	t, err := model.GetTemplate(ctx, id)
	return asListed(t), err
}

// List returns listed templates, optionally filtered by kind. OneCamp's own
// doc templates come first, wherever doc templates are listed; a doc
// template carries its preview, never its body.
func List(ctx context.Context, kind string) ([]*model.Template, error) {
	if kind != "" && !validKind(kind) {
		return nil, fmt.Errorf("invalid kind")
	}
	items, err := marketplaceDomain.ListTemplates(ctx, kind)
	if err != nil {
		return nil, err
	}
	if err := listUnlisted(ctx, items); err != nil {
		return nil, err
	}
	var out []*model.Template
	if kind == "" || kind == KindDoc {
		out = builtinsListed()
	}
	if kind == "" || kind == model.KindTable {
		out = append(out, tableBuiltinsListed()...)
	}
	return append(out, items...), nil
}

// listUnlisted gives templates saved before their listed form was kept that
// form, made from their payloads, until StartListedFormBackfill keeps it.
func listUnlisted(ctx context.Context, items []*model.Template) error {
	var ids []uuid.UUID
	for _, t := range items {
		if t.Unlisted {
			ids = append(ids, t.Id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	payloads, err := model.Payloads(ctx, ids)
	if err != nil {
		return fmt.Errorf("failed to list templates")
	}
	for _, t := range items {
		if t.Unlisted {
			t.Payload = listedForm(t.Kind, payloads[t.Id])
		}
	}
	return nil
}

// Get returns a single listed template; a doc template with its body.
func Get(ctx context.Context, id uuid.UUID) (*model.Template, error) {
	if b, ok := builtinByID(id); ok {
		return builtinTemplate(b, true), nil
	}
	if b, ok := builtinTableByID(id); ok {
		return builtinTableTemplate(b), nil
	}
	t, err := model.GetTemplate(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to load template")
	}
	if t == nil {
		return nil, errNotFound
	}
	if t.Kind == KindDoc {
		if p, perr := readDocPayload(t.Payload); perr == nil {
			t.Payload = fullPayload(p)
		}
	}
	return t, nil
}

// Unpublish unlists a template the user owns (admins may unlist any).
// OneCamp's own templates are never removed.
func Unpublish(ctx context.Context, id uuid.UUID, userInfo *userModels.UserInfo) error {
	_, doc := builtinByID(id)
	if _, table := builtinTableByID(id); doc || table {
		return errBuiltinTemplate
	}
	if err := model.SoftDeleteTemplate(ctx, id, userInfo.UserPostgresInfo.Id, userInfo.UserPostgresInfo.IsAdmin); err != nil {
		return errNotFound
	}
	return nil
}

// Install instantiates a template in the installer's workspace and returns a
// reference to the new entity. Capability-gated kinds re-check the capability.
// A table template also makes the project and channel around its tables when
// opts asks (around.go); any other kind asked for them is refused.
func Install(ctx context.Context, id uuid.UUID, userInfo *userModels.UserInfo, opts InstallOptions) (*InstallResult, error) {
	aroundAsked := strings.TrimSpace(opts.ProjectTeam) != ""
	if _, ok := builtinByID(id); ok {
		if aroundAsked {
			return nil, errAroundNotTable
		}
		return installDoc(ctx, id, userInfo)
	}
	if b, ok := builtinTableByID(id); ok {
		return withAround(ctx, userInfo, opts, b.Name, func() (*InstallResult, []madeTable, error) {
			return installBuiltinTable(ctx, b, userInfo, aroundAsked)
		})
	}
	t, err := model.GetTemplate(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("failed to load template")
	}
	if t == nil {
		return nil, errNotFound
	}
	if aroundAsked && t.Kind != model.KindTable {
		return nil, errAroundNotTable
	}

	userID := userInfo.UserPostgresInfo.Id
	var res *InstallResult

	switch t.Kind {
	case model.KindAgent:
		if !authz.Can(ctx, userInfo, capabilityModels.CapAgentManage) {
			return nil, errForbidden
		}
		res, err = installAgent(ctx, t.Payload, userID)
	case model.KindWorkflow:
		if !authz.Can(ctx, userInfo, capabilityModels.CapWorkflowManage) {
			return nil, errForbidden
		}
		res, err = installWorkflow(ctx, t.Payload, userID)
	case model.KindTable:
		return withAround(ctx, userInfo, opts, t.Name, func() (*InstallResult, []madeTable, error) {
			return installTable(ctx, t.Payload, userInfo)
		})
	case KindDoc:
		res, err = installDoc(ctx, t.Id, userInfo)
	case KindBoard:
		res, err = installBoard(ctx, t.Payload, t.Name, userInfo)
	default:
		return nil, &helpers.Refusal{Status: http.StatusBadRequest, Msg: "unsupported template kind"}
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

// decodeForKind validates that a payload decodes into the expected shape for a
// kind (used at publish time so installs can't later fail on a bad payload).
func decodeForKind(kind string, payload json.RawMessage) (interface{}, error) {
	switch kind {
	case model.KindAgent:
		var in agentBusiness.AgentInput
		return in, json.Unmarshal(payload, &in)
	case model.KindWorkflow:
		var in workflowPayload
		return in, json.Unmarshal(payload, &in)
	case model.KindTable:
		var in tablePayload
		return in, json.Unmarshal(payload, &in)
	case KindDoc:
		var in DocPayload
		return in, json.Unmarshal(payload, &in)
	case KindBoard:
		return readBoardPayload(string(payload))
	default:
		return nil, fmt.Errorf("unsupported kind")
	}
}

// ── agent ──

func installAgent(ctx context.Context, payload string, userID uuid.UUID) (*InstallResult, error) {
	var in agentBusiness.AgentInput
	if err := json.Unmarshal([]byte(payload), &in); err != nil {
		return nil, &helpers.Refusal{Status: http.StatusBadRequest, Msg: "invalid agent template"}
	}
	// A freshly installed agent starts inactive so the installer can review it
	// before it runs.
	in.IsActive = false
	agent, err := agentBusiness.CreateAgent(ctx, in, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to install agent: %w", err)
	}
	return &InstallResult{Kind: model.KindAgent, EntityID: agent.Id.String(), Name: agent.Name}, nil
}

// ── workflow ──

// workflowPayload mirrors the workflow create body (snake_case) so a published
// workflow template is exactly what the builder would POST.
type workflowPayload struct {
	Name          string                            `json:"name"`
	IsActive      bool                              `json:"is_active"`
	TriggerType   string                            `json:"trigger_type"`
	TriggerConfig map[string]interface{}            `json:"trigger_config"`
	BotName       string                            `json:"bot_name"`
	ChannelID     string                            `json:"channel_id"`
	Keywords      []string                          `json:"keywords"`
	MatchType     string                            `json:"match_type"`
	Actions       []workflowBusiness.WorkflowAction `json:"actions"`
}

func installWorkflow(ctx context.Context, payload string, userID uuid.UUID) (*InstallResult, error) {
	var p workflowPayload
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return nil, &helpers.Refusal{Status: http.StatusBadRequest, Msg: "invalid workflow template"}
	}
	in := workflowBusiness.WorkflowInput{
		Name:          p.Name,
		IsActive:      false, // installed inactive; the installer enables it
		TriggerType:   p.TriggerType,
		TriggerConfig: p.TriggerConfig,
		BotName:       p.BotName,
		ChannelID:     "", // channel ids are workspace-specific; start unbound
		Keywords:      p.Keywords,
		MatchType:     p.MatchType,
		Actions:       p.Actions,
	}
	wf, err := workflowBusiness.CreateWorkflow(ctx, in, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to install workflow: %w", err)
	}
	return &InstallResult{Kind: model.KindWorkflow, EntityID: wf.Id.String(), Name: wf.Name}, nil
}

// ── table ──

// tablePayload captures a table's structure (header + columns + saved views).
type tablePayload struct {
	Table  dataTableBusiness.TableInput   `json:"table"`
	Fields []dataTableBusiness.FieldInput `json:"fields"`
	Views  []dataTableBusiness.ViewInput  `json:"views"`
}

func installTable(ctx context.Context, payload string, userInfo *userModels.UserInfo) (*InstallResult, []madeTable, error) {
	var p tablePayload
	if err := json.Unmarshal([]byte(payload), &p); err != nil {
		return nil, nil, &helpers.Refusal{Status: http.StatusBadRequest, Msg: "invalid table template"}
	}
	actor := dataTableBusiness.Actor{UserID: userInfo.UserPostgresInfo.Id, IsAdmin: userInfo.UserPostgresInfo.IsAdmin}
	if strings.TrimSpace(p.Table.Name) == "" {
		return nil, nil, &helpers.Refusal{Status: http.StatusBadRequest, Msg: "table template is missing a name"}
	}
	tbl, err := dataTableBusiness.CreateTableFromTemplate(ctx, p.Table, p.Fields, p.Views, actor)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to install table: %w", err)
	}
	return &InstallResult{Kind: model.KindTable, EntityID: tbl.Id.String(), Name: tbl.Name}, []madeTable{{ID: tbl.Id, Name: tbl.Name}}, nil
}
