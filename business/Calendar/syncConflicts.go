package Calendar

// Calendar sync's conflict record (gcal-8 H3a). When both sides changed an
// event, the later change wins as before (applyPulled); when the provider's
// does, Google Calendar would drop the owner's edit without a word. It is
// kept instead (calendar_sync_conflicts, migration 610): one open conflict
// per event, a newer one superseding it. Its owner, and nobody else, lists
// it, puts the losing version back ("Keep mine": the ordinary event edit,
// with its checks and its calendar.sync send) or dismisses it. A conflict is
// never deleted, only resolved. An admin's ledger counts the open ones.

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/akashc777/OneCamp/helpers"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// ErrNoSuchSyncConflict is an id no open conflict of the caller's has:
// another's, one resolved, or none.
var ErrNoSuchSyncConflict = errors.New("calendar: no such sync conflict")

// How a conflict was resolved.
const (
	conflictKept       = "kept"
	conflictDismissed  = "dismissed"
	conflictSuperseded = "superseded"
)

const (
	conflictPageSize = 20
	conflictPageMax  = 100
)

// LosingVersion is the owner's version a provider's change replaced, as the
// event edit takes it. Who comes isn't in it: a pull never changes it
// (takeRemote), so nothing of it is lost.
type LosingVersion struct {
	Title       string      `json:"title"`
	Start       When        `json:"start"`
	End         When        `json:"end"`
	AllDay      bool        `json:"all_day"`
	Location    string      `json:"location"`
	Notes       string      `json:"notes"`
	NotesFormat string      `json:"notes_format,omitempty"`
	Recurrence  *Recurrence `json:"recurrence,omitempty"`
	// Whether it showed as busy, and who saw its details: a pull takes the
	// provider's over both. Empty in a conflict kept before they were.
	Transparency string `json:"transparency,omitempty"`
	Visibility   string `json:"visibility,omitempty"`
}

// SyncConflict is one of the owner's open conflicts: the event, the provider
// whose change won and when it was made (when the provider said), the
// owner's losing version, and when it was kept.
type SyncConflict struct {
	ID       string        `json:"id"`
	Event    string        `json:"event_uuid"`
	Provider string        `json:"provider"`
	Losing   LosingVersion `json:"losing"`
	WonAt    *time.Time    `json:"won_at,omitempty"`
	At       time.Time     `json:"created_at"`
}

// SyncConflicts is a page of the owner's open conflicts, newest first, and
// the next page's cursor.
type SyncConflicts struct {
	Conflicts []SyncConflict `json:"conflicts"`
	Next      string         `json:"next,omitempty"`
}

// losingOf is e as the event edit takes it. Pure.
func losingOf(e *models.Event) LosingVersion {
	start, end := whenOf(e)
	v := LosingVersion{Title: e.Title, Start: start, End: end, AllDay: e.AllDay(), Location: e.Location, Notes: e.Notes, NotesFormat: e.NotesFormat,
		Transparency: e.Transparency, Visibility: e.Visibility}
	if e.RRule != "" {
		v.Recurrence = &Recurrence{Rule: e.RRule}
	}
	return v
}

// patchOf is the edit that puts v back over cur: how it repeats only when
// that changed, busy and private only when v has them. Pure.
func (v LosingVersion) patchOf(cur *models.Event) EventPatch {
	seq := cur.Sequence
	p := EventPatch{Sequence: &seq, Title: &v.Title, Notes: &v.Notes, Location: &v.Location, Start: &v.Start, End: &v.End}
	if v.NotesFormat != "" {
		p.NotesFormat = &v.NotesFormat
	}
	if v.Transparency != "" {
		p.Transparency = &v.Transparency
	}
	if v.Visibility != "" {
		p.Visibility = &v.Visibility
	}
	rule := ""
	if v.Recurrence != nil {
		rule = v.Recurrence.Rule
	}
	if rule != cur.RRule {
		p.Recurrence = &Recurrence{Rule: rule}
	}
	return p
}

// conflictOf is the conflict that keeps lost, the owner's version the
// provider's change (made at won, zero when it didn't say) replaced on link.
// Pure.
func conflictOf(link uuid.UUID, provider string, lost *models.Event, won, now time.Time) (models.SyncConflict, error) {
	v, err := json.Marshal(losingOf(lost))
	c := models.SyncConflict{ID: uuid.New(), EventID: lost.ID, OwnerID: lost.CreatedBy, LinkID: uuid.NullUUID{UUID: link, Valid: true},
		Provider: provider, Losing: v, CreatedAt: now}
	if !won.IsZero() {
		c.WonAt = &won
	}
	return c, err
}

// keepConflicts keeps a pull page's conflicts in one write. A failure is
// logged: the pull goes on as before.
func (s *service) keepConflicts(ctx context.Context, cs []models.SyncConflict) {
	if len(cs) == 0 {
		return
	}
	if err := s.ledger.keepConflicts(ctx, cs); err != nil {
		helpers.LogErrorWithContext(ctx, "business/Calendar: calendar sync couldn't keep %d losing versions: %v", len(cs), err)
	}
}

// SyncConflicts is a page of the caller's open conflicts: ?limit= by the
// list helpers' rule, ?cursor= the offset the last page handed out.
func (s *service) SyncConflicts(ctx context.Context, who *model.UserInfo, q url.Values) (*SyncConflicts, error) {
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	limit, offset := helpers.SizeParam(q, "limit", conflictPageSize, conflictPageMax), helpers.CursorOffset(q.Get("cursor"))
	rows, err := s.ledger.conflictsOf(ctx, personOf(who), limit, offset)
	if err != nil {
		return nil, err
	}
	out := &SyncConflicts{Conflicts: make([]SyncConflict, 0, len(rows))}
	for _, r := range rows {
		var v LosingVersion
		if err := json.Unmarshal(r.Losing, &v); err != nil {
			return nil, err
		}
		out.Conflicts = append(out.Conflicts, SyncConflict{ID: r.ID.String(), Event: r.EventID.String(), Provider: r.Provider, Losing: v, WonAt: r.WonAt, At: r.CreatedAt})
	}
	if len(rows) == limit {
		out.Next = helpers.OffsetCursor(offset + limit)
	}
	return out, nil
}

// conflictID is a conflict's id as the caller sent it, once the store is
// ready.
func (s *service) conflictID(ctx context.Context, id string) (uuid.UUID, error) {
	cid, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return uuid.Nil, ErrNoSuchSyncConflict
	}
	return cid, s.ready(ctx)
}

// openConflictOf is the caller's open conflict id.
func (s *service) openConflictOf(ctx context.Context, who *model.UserInfo, id string) (*models.SyncConflict, error) {
	cid, err := s.conflictID(ctx, id)
	if err != nil {
		return nil, err
	}
	c, err := s.ledger.openConflict(ctx, cid, personOf(who))
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, ErrNoSuchSyncConflict
	}
	return c, nil
}

// KeepMine puts the caller's losing version of a conflict back, as their own
// edit of the event (Update: its checks, and the calendar.sync entry that
// sends it), and resolves the conflict as kept.
func (s *service) KeepMine(ctx context.Context, who *model.UserInfo, id string) (*Event, error) {
	c, err := s.openConflictOf(ctx, who, id)
	if err != nil {
		return nil, err
	}
	var v LosingVersion
	if err := json.Unmarshal(c.Losing, &v); err != nil {
		return nil, err
	}
	cur, err := s.store.get(ctx, c.EventID)
	if err != nil {
		return nil, err
	}
	if cur == nil || cur.DeletedAt != nil {
		return nil, ErrNoSuchSyncConflict
	}
	ev, err := s.Update(ctx, who, c.EventID.String(), v.patchOf(cur))
	if err != nil {
		return nil, err
	}
	if _, err := s.ledger.resolveConflict(ctx, c.ID, personOf(who), conflictKept); err != nil {
		helpers.LogErrorWithContext(ctx, "business/Calendar: couldn't resolve sync conflict %s as kept: %v", c.ID, err)
	}
	return ev, nil
}

// DismissConflict resolves the caller's conflict as dismissed: the event is
// left as the provider's change made it.
func (s *service) DismissConflict(ctx context.Context, who *model.UserInfo, id string) error {
	cid, err := s.conflictID(ctx, id)
	if err != nil {
		return err
	}
	ok, err := s.ledger.resolveConflict(ctx, cid, personOf(who), conflictDismissed)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoSuchSyncConflict
	}
	return nil
}

func (postgresLedger) keepConflicts(ctx context.Context, cs []models.SyncConflict) error {
	return models.KeepSyncConflicts(ctx, cs)
}

func (postgresLedger) conflictsOf(ctx context.Context, owner uuid.UUID, limit, offset int) ([]models.SyncConflict, error) {
	return models.SyncConflictsOf(ctx, owner, limit, offset)
}

func (postgresLedger) openConflict(ctx context.Context, id, owner uuid.UUID) (*models.SyncConflict, error) {
	return models.OpenSyncConflict(ctx, id, owner)
}

func (postgresLedger) resolveConflict(ctx context.Context, id, owner uuid.UUID, how string) (bool, error) {
	return models.ResolveSyncConflict(ctx, id, owner, how)
}
