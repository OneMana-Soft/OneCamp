package Calendar

// CalDAV reports (gcal-8 H5b): how a calendar app keeps in step without
// re-reading every event. calendar-query is the range reads' (Overlaps,
// MovedInto) on one calendar; calendar-multiget is one read of the events
// named; sync-collection (RFC 6578) is what changed and what left since a
// token. Each shows what the grid shows (davShown, davTags) and writes
// what a GET serves (davObjects). Read only.
//
// A sync token is a watermark (a time) and a fingerprint of the ids its
// reader was shown then, rebuilt from now on each sync: the ids shown now
// that existed by the watermark, and those soft-deleted since that did.
// When that set's fingerprint isn't the token's, something left without a
// tombstone (moved off, no longer shown), or the token is another
// calendar's or person's, and the sync is refused (ErrSyncToken) so the app
// reads everything again: a phone never keeps an event that left.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	models "github.com/akashc777/OneCamp/models/postgres/CalendarV2"
	model "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/google/uuid"
)

// ErrSyncToken is a sync token this calendar can't prove a complete delta
// from (RFC 6578 3.2, DAV:valid-sync-token): the app syncs in full.
var ErrSyncToken = errors.New("calendar: not a valid sync token here")

// ErrDAVTooMany is a multiget naming more than maxDAVMultiget events.
var ErrDAVTooMany = errors.New("calendar: too many events asked at once")

// maxDAVMultiget is the most events one multiget names: apps ask in
// batches of tens. Below what the route's 64 KiB body holds of absolute
// hrefs (about 430), so a body that names too many answers 507, not 400.
const maxDAVMultiget = 300

// syncSettle is how far a token's watermark stays behind the read. A change
// is stamped with the app's clock (s.now()), taken before its write's reads
// and transaction, so it commits after its stamp; one committed within
// syncSettle of it is still after the watermark, and told. Only changes of
// the last syncSettle are told twice. A var for SetSyncSettleForTest alone.
var syncSettle = 5 * time.Minute

const syncPrefix = "urn:onecamp:caldav:sync:"

// DAVQuery is calendar-query: the events on a calendar who may see that
// overlap from-to (either end open), as the range reads find them, a series
// with an instance there included. Each with its etag and, withData, its
// iCalendar. Reads as DAVItems does, and the names of what is written.
func (s *service) DAVQuery(ctx context.Context, who *model.UserInfo, calendarID string, from, to *time.Time, withData bool) ([]DAVObject, error) {
	f, t := everything.From, everything.To
	if from != nil {
		f = *from
	}
	if to != nil {
		t = *to
	}
	on, err := s.davOn(ctx, who, calendarID, spanWindow(f, t))
	if err != nil {
		return nil, err
	}
	return s.davObjects(ctx, personOf(who), on, withData)
}

// DAVMultiget is calendar-multiget: of the events named, those on the
// calendar its grid shows who, as DAVQuery answers them; the rest are left
// out (the app is told 404). One read of them all, however many.
func (s *service) DAVMultiget(ctx context.Context, who *model.UserInfo, calendarID string, eventIDs []string, withData bool) ([]DAVObject, error) {
	if len(eventIDs) > maxDAVMultiget {
		return nil, ErrDAVTooMany
	}
	if err := s.ready(ctx); err != nil {
		return nil, err
	}
	cal, d, cals, err := s.davCalendar(ctx, who, calendarID)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(eventIDs))
	for _, raw := range eventIDs {
		names = append(names, strings.TrimSpace(raw))
	}
	// By the app's names (davHref): live, on this calendar, never an
	// instance; one read however many.
	rows, err := s.store.davNamed(ctx, cal, names, nil)
	if err != nil {
		return nil, err
	}
	me := personOf(who)
	on, err := s.davSeenOf(ctx, me, davSeen{cal: cal, d: d, cals: cals}, rows)
	if err != nil {
		return nil, err
	}
	return s.davObjects(ctx, me, on, withData)
}

// DAVSyncDelta is a sync-collection's answer: the events that changed
// since the token, the ids of those that left, and the next token.
type DAVSyncDelta struct {
	Changed []DAVObject
	Gone    []string
	Token   string
}

// DAVSync is sync-collection: since token ("" for the first sync, which
// is everything), what changed and what left on a calendar who may see,
// or ErrSyncToken. One range read, one of its tombstones, one of the
// guests and at most one of the series' instances, however many events.
func (s *service) DAVSync(ctx context.Context, who *model.UserInfo, calendarID, token string, withData bool) (DAVSyncDelta, error) {
	on, err := s.davOn(ctx, who, calendarID, everything)
	if err != nil {
		return DAVSyncDelta{}, err
	}
	me := personOf(who)
	changed, gone, next, err := s.davSyncState(ctx, me, on, token)
	if err != nil {
		return DAVSyncDelta{}, err
	}
	on.rows = changed
	objects, err := s.davObjects(ctx, me, on, withData)
	return DAVSyncDelta{Changed: objects, Gone: gone, Token: next}, err
}

// davSyncState is, since token, which of on's rows changed (all of them
// for the first sync), the ids put in the trash that me was shown, and the
// next token; or ErrSyncToken. A token is a watermark (since: what changed
// after it is told) and the read's own time (cut: the fingerprint holds
// every id sent, however young). A capped read of rows needs no refusal:
// its fingerprint proves it, and an event moving across the cap leaves or
// arrives without a tombstone (403). One read of the tombstones since.
func (s *service) davSyncState(ctx context.Context, me uuid.UUID, on davSeen, token string) ([]*models.Event, []string, string, error) {
	now := s.now().Truncate(time.Microsecond)
	since, cut, sum := now.Add(-syncSettle), now, ""
	if token != "" {
		var ok bool
		if since, cut, sum, ok = readSyncToken(token); !ok || cut.After(now) {
			return nil, nil, "", ErrSyncToken
		}
	}
	gone, err := s.store.deletedSince(ctx, on.cal, since, maxExportEvents)
	if err != nil {
		return nil, nil, "", err
	}
	if len(gone) >= maxExportEvents {
		// More tombstones than one read holds: the delta can't be proven whole.
		return nil, nil, "", ErrSyncToken
	}
	if token != "" && syncFingerprint(on.cal, me, on.d, cut, on.rows, gone) != sum {
		return nil, nil, "", ErrSyncToken
	}
	latest := since
	var changed []*models.Event
	for _, e := range on.rows {
		at := on.read.tags[e.ID].synced
		if token == "" || at.After(since) {
			changed = append(changed, e)
		}
		if at.After(latest) {
			latest = at
		}
	}
	var left []string
	for _, e := range davShown(gone, on.d) {
		if e.DeletedAt.After(latest) {
			latest = *e.DeletedAt
		}
		if token != "" {
			left = append(left, davHref(e))
		}
	}
	if token != "" && len(changed) == 0 && len(left) == 0 {
		// Nothing told: the app holds what the token proves, so it keeps it.
		return nil, nil, token, nil
	}
	return changed, left, syncToken(syncWatermark(since, now, latest), now, syncFingerprint(on.cal, me, on.d, now, on.rows, gone)), nil
}

// syncWatermark is the next token's time: the latest change seen, never
// before the last token's (since) nor later than now less syncSettle. Pure.
func syncWatermark(since, now, latest time.Time) time.Time {
	at := latest
	if settled := now.Add(-syncSettle); at.After(settled) {
		at = settled
	}
	if at.Before(since) {
		at = since
	}
	return at.Truncate(time.Microsecond)
}

// syncFingerprint is the fingerprint of the ids me was shown on cal when
// read at at (a token's cut), rebuilt from now: those shown now (live,
// davShown) that existed by then, and those put in the trash since (gone)
// that did and were shown. With the calendar, the person and how much of
// it they see. Pure.
func syncFingerprint(cal, me uuid.UUID, d accessBusiness.Decision, at time.Time, live, gone []*models.Event) string {
	ids := make([]string, 0, len(live)+len(gone))
	for _, e := range live {
		if !e.CreatedAt.After(at) {
			ids = append(ids, e.ID.String())
		}
	}
	for _, e := range davShown(gone, d) {
		if e.DeletedAt != nil && e.DeletedAt.After(at) && !e.CreatedAt.After(at) {
			ids = append(ids, e.ID.String())
		}
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(cal.String() + "|" + me.String() + "|" + davViewOf(d) + "|" + strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:16])
}

// syncToken is a token's text: an opaque URI (RFC 6578 3.2) of its
// watermark, its cut and its fingerprint. Pure.
func syncToken(at, cut time.Time, sum string) string {
	return syncPrefix + strconv.FormatInt(at.UnixMicro(), 10) + ":" + strconv.FormatInt(cut.UnixMicro(), 10) + ":" + sum
}

// readSyncToken is a token's watermark, cut and fingerprint; false for one
// this server didn't write. Pure.
func readSyncToken(token string) (time.Time, time.Time, string, bool) {
	rest, ok := strings.CutPrefix(token, syncPrefix)
	parts := strings.Split(rest, ":")
	if !ok || len(parts) != 3 || len(parts[2]) != 32 {
		return time.Time{}, time.Time{}, "", false
	}
	at, aerr := strconv.ParseInt(parts[0], 10, 64)
	cut, cerr := strconv.ParseInt(parts[1], 10, 64)
	if _, herr := hex.DecodeString(parts[2]); aerr != nil || cerr != nil || herr != nil || at <= 0 || cut < at {
		return time.Time{}, time.Time{}, "", false
	}
	return time.UnixMicro(at).UTC(), time.UnixMicro(cut).UTC(), parts[2], true
}
