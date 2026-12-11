package helpers

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Marks is every mark this package keeps on a context, as plain data: where
// its work came from (GitHub, a stranger's submission, an agent, an API
// token), how it is to be done (quietly, inside the workspace, at an
// import's times, in its reader's time zone, as one action's) and what its
// own write already read of the store (tasks it made open, a project with no
// cycle schedule).
//
// Work one process hands to another carries it, so the far side does the work
// as this side would have: an event a SERVICE_ROLE=api server hands to the
// workers (business/Webhook eventHandoff.go) reaches their listeners with the
// marks the writer's context had, as the listeners in one process hear it.
// Without the token's mark an AI teammate given a task through an API token
// was queued on a worker without a member's cap (HANDOFF-MARK, CR 4888).
//
// Every key a reader in this package reads from a context is one of its
// fields, read by MarksOf and put back by Context:
// helpers/handoffMarksGuard_test.go fails on a mark that doesn't cross. The
// first five fields keep the names the hand-off's first entries (v1) used.
//
// A grant is never one of them: the server's own read (WithSystemRead) lets
// work past the access checks, and is a read site's word that it reads with
// no one's access, said where background work reads; never a fact of the
// work. Carried on an entry kept and tried again for hours, it would lift the
// checks a listener's gates make on every worker and every retry, so it
// stays behind (the guard lists it: grantsNeverCross), and the in-process
// dispatch takes it off too (business/Webhook notifyEventListeners), so every
// listener hears an event without it on every path.
type Marks struct {
	GitHub           bool `json:"github,omitempty"`
	PublicSubmission bool `json:"public_submission,omitempty"`
	// Door is the door a stranger's submission came through (SubmissionDoor);
	// an entry written before doors were named has none: a form.
	Door string `json:"submission_door,omitempty"`
	// ArrivalDoor is the door a member sent the work in by (WithArrivalDoor:
	// the chat door), which is no stranger's.
	ArrivalDoor string `json:"arrival_door,omitempty"`
	AgentWrite  bool   `json:"agent_write,omitempty"`
	// Action is the action the work is one of (WithOrigin).
	Action string `json:"action,omitempty"`

	// The API token the work came through: its id, the agent it is bound to,
	// its scopes and its app (what the API token middleware sets), and the
	// mark of work a token asked for once its id is gone
	// (WithActsThroughToken). Either holds the work to a member's powers
	// (ActsThroughToken).
	ThroughToken bool      `json:"through_token,omitempty"`
	TokenID      string    `json:"token_id,omitempty"`
	TokenAgentID string    `json:"token_agent_id,omitempty"`
	TokenScopes  *[]string `json:"token_scopes,omitempty"`
	AppID        string    `json:"app_id,omitempty"`
	// CallChange is the change id an API call named (WithCallChange). It
	// crosses taken: only the call's first change set may take it
	// (TakeCallChange), and one process can't tell another whether it has, so
	// the far side reads it (CallChange) and its own writes get ids of their
	// own rather than a second change set under the call's id.
	CallChange *uuid.UUID `json:"call_change,omitempty"`

	Quiet             bool       `json:"quiet,omitempty"`
	BulkImport        bool       `json:"bulk_import,omitempty"`
	WorkflowGenerated bool       `json:"workflow_generated,omitempty"`
	ImportAt          *time.Time `json:"import_at,omitempty"`
	WorkspaceOnly     bool       `json:"workspace_only,omitempty"`
	MessageKind       string     `json:"message_kind,omitempty"`
	RemoteBrain       *string    `json:"remote_brain,omitempty"`
	// Zone is the reader's time zone (WithZone) by its IANA name.
	Zone string `json:"zone,omitempty"`

	// What the write read of the store, which holds on the far side only
	// while the work is fresh (Context): the project it found runs its cycles
	// by hand (WithNoCycleSchedule), and the tasks of the work's own that it
	// made open (WithOpenTasks).
	NoCycleSchedule *uuid.UUID  `json:"no_cycle_schedule,omitempty"`
	OpenTasks       []uuid.UUID `json:"open_tasks,omitempty"`
}

// MarksOf is ctx's marks. tasks are the work's own tasks (an event's): of the
// tasks ctx marks open, only those cross, since ctx may mark a whole batch
// open and each of the batch's n events would carry all n.
func MarksOf(ctx context.Context, tasks ...string) Marks {
	if ctx == nil {
		return Marks{}
	}
	m := Marks{
		GitHub:            IsGitHubOrigin(ctx),
		PublicSubmission:  IsPublicSubmission(ctx),
		Door:              SubmissionDoor(ctx),
		AgentWrite:        IsAgentWrite(ctx),
		TokenID:           GetApiTokenID(ctx),
		TokenAgentID:      GetApiAgentID(ctx),
		AppID:             GetApiAppID(ctx),
		BulkImport:        IsBulkImport(ctx),
		WorkflowGenerated: IsWorkflowGenerated(ctx),
		ImportAt:          GetImportTimestamp(ctx),
		WorkspaceOnly:     IsWorkspaceOnly(ctx),
		MessageKind:       MessageKind(ctx),
	}
	m.Action, _ = OriginOf(ctx)
	m.ArrivalDoor, _ = ctx.Value(arrivalDoorKey{}).(string)
	m.ThroughToken, _ = ctx.Value(actsThroughTokenKey).(bool)
	if scopes, ok := ctx.Value(ApiScopesContextKey).([]string); ok {
		m.TokenScopes = &scopes
	}
	if id, ok := CallChange(ctx); ok {
		m.CallChange = &id
	}
	m.Quiet = ctx.Value(quietKey{}) != nil
	if agent, ok := RemoteBrain(ctx); ok {
		m.RemoteBrain = &agent
	}
	if loc, ok := ctx.Value(zoneKey{}).(*time.Location); ok && loc != nil {
		m.Zone = loc.String()
	}
	if p, ok := ctx.Value(noCycleScheduleKey{}).(uuid.UUID); ok {
		m.NoCycleSchedule = &p
	}
	open, _ := ctx.Value(openTasksKey{}).(map[uuid.UUID]bool)
	for _, t := range tasks {
		if id, err := uuid.Parse(t); err == nil && open[id] {
			m.OpenTasks = append(m.OpenTasks, id)
		}
	}
	return m
}

// Context is ctx with m's marks on it, so what the context MarksOf read said
// is said again. fresh says the work is still about as new as when it was
// handed over: the marks that are the write's reads of the store hold only
// then, and work taken later reads the store again, which may have changed
// while it waited.
func (m Marks) Context(ctx context.Context, fresh bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.GitHub {
		ctx = WithGitHubOrigin(ctx)
	}
	if m.PublicSubmission || m.Door != "" {
		ctx = WithSubmissionDoor(ctx, m.Door)
	}
	ctx = WithArrivalDoor(ctx, m.ArrivalDoor)
	if m.AgentWrite {
		ctx = WithAgentWrite(ctx)
	}
	ctx = WithOrigin(ctx, m.Action)
	if m.ThroughToken {
		ctx = WithActsThroughToken(ctx)
	}
	if m.TokenID != "" {
		ctx = context.WithValue(ctx, ApiTokenIDContextKey, m.TokenID)
	}
	if m.TokenAgentID != "" {
		ctx = context.WithValue(ctx, ApiAgentIDContextKey, m.TokenAgentID)
	}
	if m.TokenScopes != nil {
		ctx = context.WithValue(ctx, ApiScopesContextKey, *m.TokenScopes)
	}
	if m.AppID != "" {
		ctx = context.WithValue(ctx, ApiAppIDContextKey, m.AppID)
	}
	if m.CallChange != nil {
		taken := &callChange{id: *m.CallChange}
		taken.taken.Store(true)
		ctx = context.WithValue(ctx, callChangeKey, taken)
	}
	if m.Quiet {
		ctx = Quietly(ctx)
	}
	if m.BulkImport {
		ctx = context.WithValue(ctx, BulkImportContextKey, true)
	}
	if m.WorkflowGenerated {
		ctx = WithWorkflowGenerated(ctx)
	}
	if m.ImportAt != nil {
		ctx = WithImportTimestamp(ctx, *m.ImportAt)
	}
	if m.WorkspaceOnly {
		ctx = WithWorkspaceOnly(ctx)
	}
	if m.MessageKind != "" {
		ctx = WithMessageKind(ctx, m.MessageKind)
	}
	if m.RemoteBrain != nil {
		ctx = WithRemoteBrain(ctx, *m.RemoteBrain)
	}
	ctx = WithZone(ctx, m.Zone)
	if fresh && m.NoCycleSchedule != nil {
		ctx = WithNoCycleSchedule(ctx, *m.NoCycleSchedule)
	}
	if fresh && len(m.OpenTasks) > 0 {
		ctx = WithOpenTasks(ctx, m.OpenTasks...)
	}
	return ctx
}
