package business

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// The parts of a task a project can keep to fewer people than may change the
// task (asana-14): each a group of fields with its own "who" policy.
const (
	FieldStatus   = "status"
	FieldDates    = "dates"
	FieldAssignee = "assignee"
	FieldValues   = "values"
	FieldPlanning = "planning"
	FieldContent  = "content"
)

// Who may change a group of a task's fields (projects.fields.<group>.who).
const (
	FieldEditors = "editors"
	FieldMembers = "members"
	FieldAdmins  = "admins"
)

// FieldRules is a project's "who" for each group of a task's fields; "" is
// FieldEditors, whoever may change the task (today's behaviour).
type FieldRules struct {
	Status, Dates, Assignee, Values, Planning, Content string
}

// Of is the rule's "who" for group, FieldEditors when unset. Pure.
func (r FieldRules) Of(group string) string {
	var who string
	switch group {
	case FieldStatus:
		who = r.Status
	case FieldDates:
		who = r.Dates
	case FieldAssignee:
		who = r.Assignee
	case FieldValues:
		who = r.Values
	case FieldPlanning:
		who = r.Planning
	case FieldContent:
		who = r.Content
	}
	if who == "" {
		return FieldEditors
	}
	return who
}

// RefusalRow is the audit row of a task edit a field rule refused, as the
// recorder gets it: the person (by uuid), whether they or an agent acted, and
// nothing of the task's text.
type RefusalRow struct {
	Actor, ActorKind string
	Summary          string
	Metadata         map[string]any
}

// ActionTaskEditRefused is the audit action of a task edit a field rule
// refused.
const ActionTaskEditRefused = "projects.task.edit.refused"

// Seams: many projects' field rules, and where a check's refused edits' rows
// go.
var (
	fieldWhoIn     = projectsFieldRules
	recordRefusals = auditRefusals
)

// auditRefusals writes a check's refused edits' rows to the admin audit log in
// one hand-over, waiting for them (no fire-and-forget); rows that can't be
// written are logged, and the refusals stand either way.
func auditRefusals(ctx context.Context, rows []RefusalRow) {
	all := make([]auditBusiness.PrincipalRow, 0, len(rows))
	for _, r := range rows {
		var actor *uuid.UUID
		if id, err := uuid.Parse(r.Actor); err == nil {
			actor = &id
		}
		all = append(all, auditBusiness.PrincipalRow{ActorID: actor, ActorKind: r.ActorKind, Action: ActionTaskEditRefused,
			Category: auditBusiness.CategorySecurity, Summary: r.Summary, Metadata: r.Metadata})
	}
	if err := auditBusiness.RecordAllForPrincipal(ctx, all); err != nil {
		helpers.LogErrorWithContext(ctx, "business/WorkAccess couldn't record %d refused edits: %v", len(rows), err)
	}
}

// fieldPolicies are the six field rules, in FieldRules' order.
var fieldPolicies = []policyBusiness.ChoicePolicy{policyBusiness.ProjectsFieldsStatusWho, policyBusiness.ProjectsFieldsDatesWho,
	policyBusiness.ProjectsFieldsAssigneeWho, policyBusiness.ProjectsFieldsValuesWho, policyBusiness.ProjectsFieldsPlanningWho,
	policyBusiness.ProjectsFieldsContentWho}

// projectsFieldRules is each of projects' six field rules, by id as asked,
// from the values set for it (or the workspace's): one read of the projects'
// scopes not already kept (OfMany has primed them), however many projects.
func projectsFieldRules(ctx context.Context, projects []string) map[string]FieldRules {
	got := policyBusiness.Policies.ChoicesIn(ctx, fieldPolicies, policyBusiness.ScopeProject, projects)
	out := make(map[string]FieldRules, len(got))
	for id, v := range got {
		out[id] = FieldRules{
			Status:   v[policyBusiness.ProjectsFieldsStatusWho.Key],
			Dates:    v[policyBusiness.ProjectsFieldsDatesWho.Key],
			Assignee: v[policyBusiness.ProjectsFieldsAssigneeWho.Key],
			Values:   v[policyBusiness.ProjectsFieldsValuesWho.Key],
			Planning: v[policyBusiness.ProjectsFieldsPlanningWho.Key],
			Content:  v[policyBusiness.ProjectsFieldsContentWho.Key],
		}
	}
	return out
}

// FieldRulesForTest gives every project the rules r until restore.
func FieldRulesForTest(r FieldRules) (restore func()) {
	old := fieldWhoIn
	fieldWhoIn = func(_ context.Context, projects []string) map[string]FieldRules {
		out := make(map[string]FieldRules, len(projects))
		for _, p := range projects {
			out[p] = r
		}
		return out
	}
	return func() { fieldWhoIn = old }
}

// ObserveRefusalsForTest hands each refused edit's row to f until restore,
// with the throttle's window emptied on both sides.
func ObserveRefusalsForTest(f func(RefusalRow)) (restore func()) {
	old := recordRefusals
	refused.Purge()
	recordRefusals = func(_ context.Context, rows []RefusalRow) {
		for _, r := range rows {
			f(r)
		}
	}
	return func() { recordRefusals = old; refused.Purge() }
}

// refused throttles refusal rows: one per person, project, task (none for a
// bulk change) and group in refusedWindow. In-process memory, per instance,
// lost on a restart; a stale entry only holds back a duplicate audit row,
// never anyone's access, and expiry is its only invalidation.
var (
	refused   = helpers.NewTTLCache[bool](refusedWindow)
	refusedMu sync.Mutex
)

// refusedWindow is how long one refusal row stands for its repeats.
const refusedWindow = 10 * time.Minute

// needKey is a set-need as a refusal row names it (TaskAccess's names).
var needKey = map[Need]string{NeedSetStatus: "set_status", NeedSetDates: "set_dates", NeedSetAssignee: "set_assignee",
	NeedSetFields: "set_fields", NeedSetPlan: "set_plan", NeedSetContent: "set_content"}

// CheckTaskOn is nil when standing s may do n on the task taskUUID with facts
// f, else a Refusal. Every task write door asks it: a change only a field
// rule refuses is recorded (refusalRow), one they couldn't make anyway, or a
// task they can't see, is not.
func (s Standing) CheckTaskOn(ctx context.Context, n Need, f TaskFacts, taskUUID string) error {
	err := s.checkTask(n, f)
	if r, ok := err.(*Refusal); ok && r.Group != "" {
		if row, fresh := s.refusalRow(ctx, n, r.Group, taskUUID, 1); fresh {
			recordRefusals(ctx, []RefusalRow{row})
		}
	}
	return err
}

// CheckTaskOnAll is CheckTaskOn for a request that asks several needs of one
// task (a batch of changes, or a door whose change is more than one of them):
// every need checked in order on the one standing and facts; the first
// refused is the answer, and only it may write a refusal row (one at most).
func (s Standing) CheckTaskOnAll(ctx context.Context, f TaskFacts, taskUUID string, needs ...Need) error {
	i := slices.IndexFunc(needs, func(n Need) bool { return s.checkTask(n, f) != nil })
	if i < 0 {
		return nil
	}
	return s.CheckTaskOn(ctx, needs[i], f, taskUUID)
}

// OnlyViews is whether needs ask no more than reading, which the graph's
// answer settles without a standing. Pure.
func OnlyViews(needs ...Need) bool {
	for _, n := range needs {
		if n != NeedView {
			return false
		}
	}
	return true
}

// CheckTasks is what stops the person (userUUID, graph uid userUID) from n on
// each of ts, by lower-case task uuid; a task missing from the map they may do
// it to. One read of their roles and one of the tasks' restrictions however
// many tasks, and one refusal row per project for the tasks a field rule kept
// from them (refused_count), all written in one hand-over. A read that fails refuses every task with it.
func CheckTasks(ctx context.Context, userUUID, userUID string, ts []*dgraphStruct.DgraphTask, n Need) map[string]error {
	out := map[string]error{}
	var projects []*dgraphStruct.DgraphProject
	for _, t := range ts {
		if t.Project != nil {
			projects = append(projects, t.Project)
		}
	}
	standings, err := OfMany(ctx, userUUID, projects)
	var facts map[string]TaskFacts
	if err == nil {
		facts, err = FactsForMany(ctx, userUUID, userUID, ts...)
	}
	if err != nil {
		for _, t := range ts {
			out[strings.ToLower(t.Uuid)] = err
		}
		return out
	}
	kept := map[string]int{}
	for _, t := range ts {
		var s Standing
		if t.Project != nil {
			s = standings[strings.ToLower(t.Project.Uuid)]
		}
		e := s.checkTask(n, facts[strings.ToLower(t.Uuid)])
		if e == nil {
			continue
		}
		out[strings.ToLower(t.Uuid)] = e
		if r, ok := e.(*Refusal); ok && r.Group != "" {
			kept[s.ProjectUUID]++
		}
	}
	var rows []RefusalRow
	for project, count := range kept {
		if row, fresh := standings[project].refusalRow(ctx, n, fieldGroup(n), "", count); fresh {
			rows = append(rows, row)
		}
	}
	if len(rows) > 0 {
		recordRefusals(ctx, rows)
	}
	return out
}

// refusalRow is the audit row saying a field rule refused standing s n on the
// task taskUUID ("" for count tasks of a bulk change in its project), fresh
// at most once per person, project, task and group in the throttle's window:
// a row not fresh is not written. Reads no store.
func (s Standing) refusalRow(ctx context.Context, n Need, group, taskUUID string, count int) (RefusalRow, bool) {
	key := s.Who + "|" + s.ProjectUUID + "|" + taskUUID + "|" + group
	refusedMu.Lock()
	_, seen := refused.Get(key)
	if !seen {
		refused.Set(key, true)
	}
	refusedMu.Unlock()
	if seen {
		return RefusalRow{}, false
	}
	via, kind := "app", auditBusiness.ActorHuman
	if viaToken(ctx) {
		via = "token"
	}
	if helpers.GetApiAgentID(ctx) != "" {
		kind = auditBusiness.ActorAgent
	}
	meta := map[string]any{"by": "field_rule", "group": group, "need": needKey[n], "project_uuid": s.ProjectUUID,
		"role": string(s.Role), "token_id": helpers.GetApiTokenID(ctx), "via": via}
	summary := "Refused a change to " + group + " on task " + taskUUID
	if taskUUID == "" {
		meta["refused_count"] = count
		summary = fmt.Sprintf("Refused a change to %s on %d tasks in project %s", group, count, s.ProjectUUID)
	} else {
		meta["task_uuid"] = taskUUID
	}
	return RefusalRow{Actor: s.Who, ActorKind: kind, Summary: summary, Metadata: meta}, true
}

// PageTasks is a board or list page's tasks, gathered once: the list's rows
// and the cards in each of its board columns, in that order. What the page is
// readied with (business/Project DecoratePage: its rights here and its due
// while away marks) goes over this one gather. Pure.
func PageTasks(p *dgraphStruct.DgraphProject) []*dgraphStruct.DgraphTask {
	if p == nil {
		return nil
	}
	ts := append([]*dgraphStruct.DgraphTask(nil), p.Tasks...)
	for _, c := range dgraphStruct.BoardColumns {
		if col := p.Column(c.Key); col != nil {
			ts = append(ts, *col...)
		}
	}
	return ts
}

// DecoratePage sets Access on a board or list page's project p and on each of
// ts, its tasks as PageTasks gathers them, for the person (userUUID, graph uid
// userUID): what the page offers on a card is what its write door allows,
// field rules included. One read of their roles (none when the request's read
// filter read them already: rolesOnce) and one of the tasks' restrictions,
// however many tasks the page has.
func DecoratePage(ctx context.Context, userUUID, userUID string, p *dgraphStruct.DgraphProject, ts []*dgraphStruct.DgraphTask) error {
	if p == nil {
		return nil
	}
	standings, err := OfMany(ctx, userUUID, []*dgraphStruct.DgraphProject{p})
	if err != nil {
		return err
	}
	s := standings[strings.ToLower(p.Uuid)]
	p.Access = s.Access()
	if len(ts) == 0 {
		return nil
	}
	facts, err := pageFacts(ctx, userUUID, userUID, ts...)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if t != nil {
			t.Access = s.TaskAccess(facts[strings.ToLower(t.Uuid)])
		}
	}
	return nil
}
