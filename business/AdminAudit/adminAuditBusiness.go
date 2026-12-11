// Package business (AdminAudit) records admin configuration changes for
// compliance. It extracts the actor, IP, and user-agent from the request and
// writes a redacted, append-only entry. Rows join the chain in the order they
// were recorded in (models/AdminAudit chainWriter.go). Record is best-effort:
// an audit failure is logged but never blocks the originating admin action.
package business

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"fmt"

	"github.com/akashc777/OneCamp/helpers"
	auditModel "github.com/akashc777/OneCamp/models/postgres/AdminAudit"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// Re-export categories so callers use one import.
const (
	CategorySettings    = auditModel.CategorySettings
	CategoryIntegration = auditModel.CategoryIntegration
	CategoryAuth        = auditModel.CategoryAuth
	CategoryApp         = auditModel.CategoryApp
	CategorySecurity    = auditModel.CategorySecurity
)

// Record writes an audit entry derived from the request context. `metadata`
// may be nil; if provided it must already be redacted (no raw secrets).
// Record writes an entry for the person making this request.
//
// The kind is not a parameter because this function reads a browser session:
// there is a human on the other end by construction, and letting a caller claim
// otherwise would make the field a suggestion rather than a fact.
func Record(r *http.Request, action, category, summary string, metadata map[string]interface{}) {
	// Handed to the chain's writer, which writes it after every row recorded
	// before it: the action waits for no database, and the log's order is the
	// order the actions happened in. A row that can't be written is logged.
	auditModel.Append(requestEntry(r, action, category, summary, metadata))
}

// RecordWritten is Record for an action that mustn't happen unrecorded: it
// waits until the row is written and returns the write's error, so the
// caller refuses the action when it can't be recorded ("no record, no
// action"). Same chain, so it never overtakes a row Record took first.
func RecordWritten(r *http.Request, action, category, summary string, metadata map[string]interface{}) error {
	return auditModel.Insert(r.Context(), requestEntry(r, action, category, summary, metadata))
}

// CallPrivacyPrefix starts the action of every call-privacy row: what a
// person agreed to in a call (zoom-09: "consent_accepted", "consent_left"),
// and what an admin acknowledged of where a call's audio goes.
const CallPrivacyPrefix = "call.privacy."

// RecordCallPrivacy writes a call-privacy row of kind for the person making
// this request and waits until it is written: a member through their session,
// or a call's guest, who has none, so the row names no member and the guest is
// in metadata, as the caller proved them. The calls category, so admins read
// it beside what the people running calls did, on every plan.
func RecordCallPrivacy(r *http.Request, kind, summary string, metadata map[string]interface{}) error {
	return auditModel.Insert(r.Context(), callPrivacyEntry(r, kind, summary, metadata))
}

// callPrivacyEntry is RecordCallPrivacy's row. Pure but for the request.
func callPrivacyEntry(r *http.Request, kind, summary string, metadata map[string]interface{}) *auditModel.AuditEntry {
	return requestEntry(r, CallPrivacyPrefix+kind, CategoryCalls, truncate(summary, 1024), metadata)
}

// requestEntry is the entry for the person making this request.
func requestEntry(r *http.Request, action, category, summary string, metadata map[string]interface{}) *auditModel.AuditEntry {
	entry := &auditModel.AuditEntry{
		Action:    action,
		Category:  category,
		Summary:   summary,
		ActorKind: ActorHuman,
		IPAddress: helpers.ClientIP(r),
		UserAgent: truncate(r.UserAgent(), 512),
	}

	if id, email, ok := ActorFromContext(r.Context()); ok {
		entry.ActorID = &id
		entry.ActorEmail = email
	}

	if metadata != nil {
		if b, err := json.Marshal(metadata); err == nil {
			s := string(b)
			entry.Metadata = &s
		}
	}
	return entry
}

// ListWhere is List with an initiator filter.
//
// initiator is the client's one word: a kind ("schedule", "handoff", ...),
// "unattended" for every kind nobody was watching, or empty for no filter. The
// translation to a set lives here so the query and the predicate on Initiator
// cannot disagree about what unattended means.
func ListWhere(ctx context.Context, category, initiator string, limit, offset int) ([]*auditModel.AuditEntry, error) {
	f := auditModel.ListFilter{Category: category}
	switch {
	case initiator == "":
	case initiator == "unattended":
		f.Initiators = UnattendedInitiators()
	case Initiator(initiator).Valid():
		f.Initiators = []string{initiator}
	default:
		return nil, fmt.Errorf("audit: unknown initiator filter %q", initiator)
	}
	return auditModel.ListFiltered(ctx, f, limit, offset)
}

// ActorFromContext resolves the authenticated user behind a request.
//
// Extracted because a second caller needed it and the two must agree: an audit
// entry names an actor, and so does an evidence pack, and a pack that disagreed
// with the log about who asked for it would undermine the one thing it exists
// to establish. Returns ok=false for an unauthenticated or system context, which
// callers record as an empty actor rather than inventing one.
func ActorFromContext(ctx context.Context) (uuid.UUID, string, bool) {
	ui, ok := ctx.Value(helpers.UserInfoContextKey).(userModels.UserInfo)
	if !ok {
		return uuid.Nil, "", false
	}
	return ui.UserPostgresInfo.Id, ui.UserPostgresInfo.EmailID, true
}

// Verify recomputes the audit hash chain and reports the first divergence (if
// any), so an admin/auditor can confirm the log is unaltered.
func Verify(ctx context.Context) (*auditModel.VerifyResult, error) {
	return auditModel.Verify(ctx)
}

// VerifyRecent recomputes the chain over the last limit entries, for callers on a
// request path where a full walk would grow without bound. The result discloses
// that it checked a window; pass that through rather than reporting it as a full
// verification.
func VerifyRecent(ctx context.Context, limit int) (*auditModel.VerifyResult, error) {
	return auditModel.VerifyRecent(ctx, limit)
}

// ExportEntries returns the audit entries (oldest-first, chain order) for an
// admin export, optionally filtered by category and date range.
func ExportEntries(ctx context.Context, category string, from, to *time.Time) ([]*auditModel.AuditEntry, error) {
	return auditModel.ListForExport(ctx, category, from, to)
}

// EntriesToCSV renders audit entries as CSV for reading in a spreadsheet. Each
// row carries its hash and the one before it, so the chain's order can be
// followed, but the chain is verified from the JSON export: the CSV cuts
// created_at to seconds, leaves actor_id out, and marks a cell that starts like
// a formula. It starts with the byte order mark, and every cell goes through
// helpers.CSVCell: a summary, an email or metadata someone else wrote that
// starts like a formula reads as text when an admin opens the file, never runs.
func EntriesToCSV(entries []*auditModel.AuditEntry) ([]byte, error) {
	var buf bytes.Buffer
	cw, err := helpers.NewCSVWriter(&buf)
	if err != nil {
		return nil, err
	}
	write := func(cells ...string) {
		for i, c := range cells {
			cells[i] = helpers.CSVCell(c)
		}
		_ = cw.Write(cells)
	}
	write("seq", "id", "created_at", "actor_email", "action", "category", "summary", "metadata", "ip_address", "entry_hash", "prev_hash")
	for _, e := range entries {
		meta := ""
		if e.Metadata != nil {
			meta = *e.Metadata
		}
		write(
			strconv.FormatInt(e.Seq, 10),
			e.Id.String(),
			e.CreatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
			e.ActorEmail,
			e.Action,
			e.Category,
			e.Summary,
			meta,
			e.IPAddress,
			e.EntryHash,
			e.PrevHash,
		)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// SecretChangeSummary builds a redacted summary for a secret field change:
// "set", "cleared", or "unchanged". Never includes the value.
func SecretChangeSummary(field string, newValue *string) string {
	if newValue == nil {
		return field + " unchanged"
	}
	if strings.TrimSpace(*newValue) == "" {
		return field + " cleared"
	}
	return field + " set"
}

// CategoryAgent covers actions taken by an agent rather than by a person at a
// keyboard — including actions arriving over MCP from outside the workspace.
//
// Re-exported from the model alongside the other five rather than declared here.
// It was originally defined in this file, and being the one category living apart
// from the rest is exactly how the admin UI's filter list came to omit it.
const CategoryAgent = auditModel.CategoryAgent

// CategoryDocs is what happened to docs: shares, access and lock changes,
// deletes, restores, purges, exports, publishes, transfers and recoveries.
const CategoryDocs = auditModel.CategoryDocs

// CategoryCalls is what the people running a call did in it.
const CategoryCalls = auditModel.CategoryCalls

// CategoryCalendar is what happened to the calendar's events.
const CategoryCalendar = auditModel.CategoryCalendar

// CategoryTables is who may change a table: its general level and the
// people granted edit on it; and every export of tables, one table's or
// every table its reader can open.
const CategoryTables = auditModel.CategoryTables

// CategoryBoards is who a board was shared with, who lost a place on it,
// and every export of it.
const CategoryBoards = auditModel.CategoryBoards

// Who acted, as opposed to who answers for it.
//
// The actor id names the accountable human, which for an agent is whoever's
// credential it used. That is the right answer to "who is responsible" and it
// reads, on the row, as though the person did the thing themselves. Enterprise
// buyers now ask for a log that tells the two apart, and this is that field.
const (
	// ActorHuman is a person at a keyboard.
	ActorHuman = "human"
	// ActorAgent is an AI agent acting under a person's authority.
	ActorAgent = "agent"
	// ActorSystem is the workspace acting on its own: a sweep, a scheduler, a
	// migration. Distinct from an agent because nobody authorised it for a task.
	ActorSystem = "system"
)

// AllCategories is the canonical category list, for callers that need to present
// every filter rather than record one entry.
func AllCategories() []string { return auditModel.AllCategories() }

// RecordForPrincipal writes an audit entry SYNCHRONOUSLY for an actor identified
// explicitly, rather than read from a request's session.
//
// TWO DIFFERENCES FROM Record, both deliberate.
//
// It takes the actor as a parameter because there is no session to read. An agent
// acting over MCP has no request context carrying a logged-in user; its authority
// comes from a credential, and the human accountable for it is that credential's
// creator. The caller has already resolved that person, and passing it in is what
// keeps this function honest about whose action it is recording.
//
// It WAITS until the row is written and returns an error, where Record hands its
// row over and returns. That asymmetry is the point. Record covers admin UI
// actions, where losing one row to a restart is a shame but the action is already
// visible in the product. An agent action recorded nowhere is an action nobody can
// review — and under logging obligations for high-risk AI systems, an unrecorded
// action is worse than a refused one. So the caller can adopt "no record, no
// action": if this fails, fail the call. Both go through the chain's one writer,
// so a row recorded here never overtakes one Record took first.
//
// metadata must already be redacted; nothing here strips secrets.
func RecordForPrincipal(
	ctx context.Context,
	actorID *uuid.UUID,
	actorEmail, actorKind, action, category, summary string,
	metadata map[string]interface{},
) error {
	entry, err := principalEntry(ctx, PrincipalRow{ActorID: actorID, ActorEmail: actorEmail, ActorKind: actorKind,
		Action: action, Category: category, Summary: summary, Metadata: metadata})
	if err != nil {
		return err
	}
	return auditModel.Insert(ctx, entry)
}

// PrincipalRow is one row for RecordAllForPrincipal: RecordForPrincipal's
// arguments. Metadata must already be redacted.
type PrincipalRow struct {
	ActorID                                          *uuid.UUID
	ActorEmail, ActorKind, Action, Category, Summary string
	Metadata                                         map[string]interface{}
}

// RecordAllForPrincipal is RecordForPrincipal for several rows at once, for
// one action that touched many things (a bulk change refused in several
// projects): one hand-over to the chain's writer, so the rows join the chain
// together and in order, and it waits until every one is written. A row with
// no actor kind refuses them all, before any is handed over. None is nil.
func RecordAllForPrincipal(ctx context.Context, rows []PrincipalRow) error {
	entries := make([]*auditModel.AuditEntry, 0, len(rows))
	for _, r := range rows {
		e, err := principalEntry(ctx, r)
		if err != nil {
			return err
		}
		entries = append(entries, e)
	}
	return auditModel.InsertAll(ctx, entries)
}

// principalEntry is r as the chain's writer takes it. Pure but for the
// context's initiator.
func principalEntry(ctx context.Context, r PrincipalRow) (*auditModel.AuditEntry, error) {
	// Required rather than inferred. This path has no session to read, so
	// whether a person or an agent acted is knowledge only the caller has, and
	// defaulting it would put a confident value in a compliance record on the
	// strength of a guess.
	if r.ActorKind != ActorHuman && r.ActorKind != ActorAgent && r.ActorKind != ActorSystem {
		return nil, fmt.Errorf("audit: actor kind must be %q, %q or %q, got %q",
			ActorHuman, ActorAgent, ActorSystem, r.ActorKind)
	}
	entry := &auditModel.AuditEntry{
		Action:     r.Action,
		Category:   r.Category,
		Summary:    truncate(r.Summary, 1024),
		ActorID:    r.ActorID,
		ActorEmail: r.ActorEmail,
		ActorKind:  r.ActorKind,
	}
	// What started this, from the context, so every row an agent run writes
	// carries the answer without each call site being told. See initiator.go.
	metadata := stampInitiator(ctx, r.ActorKind, r.Metadata)
	if metadata != nil {
		if b, err := json.Marshal(metadata); err == nil {
			s := string(b)
			entry.Metadata = &s
		}
	}
	return entry, nil
}
