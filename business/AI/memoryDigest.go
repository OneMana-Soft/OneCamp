package business

// Memory-aware proactive digest.
//
// WHY
// ---
// The memory layer already answers "what's still open / who owns what" when
// asked. The digest flips that from pull to PUSH: once a day it finds each
// person's overdue commitments and stalled open questions and emails them a
// short, personal "open items" nudge. This is the kind of compounding,
// workspace-aware automation a chat-only tool can't do — it requires owning
// the structured knowledge AND the delivery channel.
//
// PRODUCTION PROPERTIES
//   - Reuses the existing notification pipeline (Dispatch), so it inherits
//     suppression, quiet-hours, unsubscribe, dedup, and the email queue +
//     retry/backoff worker for free. The digest sets SkipOnlineCheck (email
//     is the primary channel) and is deduped per (recipient, day).
//   - Self-gating: no-op unless AI + memory layer are enabled, and a no-op
//     when email is unconfigured (Dispatch short-circuits).
//   - Respects each user's email_digest_frequency ("off"/"daily"/"weekly")
//     — "off" recipients are skipped; "weekly" only fires on the configured
//     weekday.
//   - One DB query for ALL actionable items, grouped in-memory by owner, so
//     a large workspace costs O(1) item queries, not O(users).
//   - Private at send time: each recipient gets only the items they can still
//     read where they live (readableDigestItems), by their profile as it is
//     now: one cached profile read per recipient, and none on failure.
//   - Bounded: per-recipient item count is capped; the body is plain text
//     (the email template renders Body as text).
//   - Runs at a configurable local hour; a per-day Redis lock makes the
//     daily run idempotent across overlapping ticks / instances.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	notification "github.com/akashc777/OneCamp/business/Notification"
	"github.com/akashc777/OneCamp/helpers"
	prefModels "github.com/akashc777/OneCamp/models/postgres/UserNotificationPreference"
	memoryModels "github.com/akashc777/OneCamp/models/postgres/WorkspaceMemory"
	"github.com/akashc777/OneCamp/models/redis/registry"
	redisStore "github.com/akashc777/OneCamp/models/redis/store"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/google/uuid"
)

const (
	// Digest cadence check interval. The worker wakes hourly and only acts
	// when the local hour matches the configured send hour (and the per-day
	// lock is free), so the actual send happens once/day.
	digestTickInterval = 1 * time.Hour

	// Default local hour-of-day to send (08:00). Tunable via
	// AI_MEMORY_DIGEST_HOUR (0-23).
	digestDefaultHour = 8

	// A commitment is "overdue" once its due date passed. A question/commit
	// is "stale" once untouched for this long.
	digestStaleAfter = 7 * 24 * time.Hour

	// Max items shown per recipient in one digest (keeps the email short and
	// the LLM-free path cheap).
	maxDigestItemsPerUser = 12

	// The most actionable rows one page of a run's read holds: a run walks
	// every page (runDigest), so it bounds a read, not who is reached.
	maxDigestRowsPerPage = 4000

	// The most pages one run reads: a walk ends at the last owner, and each
	// page moves it past at least one, so only a runaway (a read that never
	// ends) reaches this; it ends the walk, logged. 1000 pages of 4000 rows
	// is far past any workspace's open items.
	maxDigestPagesPerRun = 1000

	// Initial delay after boot before the first cadence check.
	digestInitialDelay = 15 * time.Minute
)

// StartMemoryDigestLoop launches the proactive digest worker. Safe to call
// once at startup; it self-gates on settings every tick and is inert until
// the memory layer is enabled (and email configured). ctx drives shutdown.
func StartMemoryDigestLoop(ctx context.Context) {
	helpers.GoSafeLoop("business/AI/memoryDigest:StartMemoryDigestLoop", func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(digestInitialDelay):
		}
		ticker := time.NewTicker(digestTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				helpers.MessageLogs.InfoLog.Println("Memory digest worker shutting down")
				return
			case <-ticker.C:
				maybeRunDigest(ctx)
			}
		}
	})
}

// maybeRunDigest fires the digest exactly once on the configured local hour
// per day. The per-day lock guards against multiple ticks within the send
// hour and multiple instances.
func maybeRunDigest(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			helpers.MessageLogs.ErrorLog.Printf("panic in memory digest: %v", r)
		}
	}()

	now := time.Now()
	if now.Hour() != digestSendHour() {
		return
	}

	settings, err := getAISettingsForMemory(ctx)
	if err != nil || !settings.enabled || !settings.memoryEnabled {
		return
	}
	if svc := ai.GetService(); svc == nil || !svc.IsEnabled() {
		return
	}

	runDigest(ctx, now)
}

// sendMemoryDigest queues a person's daily digest; sendMemoryDigestNow sends
// the test one at once and answers how many it reached. Variables, so a test
// reads what a digest says.
var (
	sendMemoryDigest    = notification.DispatchMemoryDigest
	sendMemoryDigestNow = notification.DispatchMemoryDigestTestNow
)

// readableDigestItems is those of a person's items they can read now
// (NOTIF-H5): a digest's items are gathered by owner, so at send time it asks
// again where each one lives, by the person's profile as it is now
// (ownerScopesNow, memoryScopes: the check every memory reader uses). ok is
// false when the profile can't be read: then nothing is sent.
func readableDigestItems(ctx context.Context, ownerID uuid.UUID, items []*memoryModels.MemoryItem) ([]*memoryModels.MemoryItem, bool) {
	scopes, err := ownerScopesNow(ctx, ownerID)
	if err != nil || scopes == nil {
		return nil, false
	}
	return scopes.readable(items), true
}

// digestRead is the digest's read at now of the owners from `from` on, a
// page of at most maxDigestRowsPerPage: their overdue commitments, and
// commitments and questions untouched for digestStaleAfter, however old (no
// lower bound: the digest lists them all).
func digestRead(now time.Time, from uuid.UUID) memoryModels.ActionableRead {
	return memoryModels.ActionableRead{
		OverdueBefore: now,
		StaleBefore:   now.Add(-digestStaleAfter),
		StaleKinds:    []string{memoryModels.KindCommitment, memoryModels.KindQuestion},
		FromOwner:     from,
		Limit:         maxDigestRowsPerPage,
	}
}

// digestReadOf is the digest's read at now of one person's items alone (the
// test digest).
func digestReadOf(now time.Time, person uuid.UUID) memoryModels.ActionableRead {
	r := digestRead(now, person)
	r.ToOwner = person
	return r
}

// digestStep is what a run does after one page of its walk: whose digests
// go out now (send), and where the next page starts when there is one
// (more, next). A walk that would not move past where the page started
// (stuck) or has read maxDigestPagesPerRun pages (ceiling) ends there.
type digestStep struct {
	send           []memoryModels.DigestItem
	next           uuid.UUID
	more           bool
	stuck, ceiling bool
}

// digestPage is the step after page number `page` of a run's walk, read
// from the owners from `from` on, limit rows a page (nextActionablePage): it
// sends every owner the page read whole, or the one owner who fills the page
// alone. The owner a full page was cut in is left to the next page, which
// reads them whole, so each owner is in exactly one page's send. A walk
// always advances: a next page that would not start past `from` ends it.
func digestPage(items []memoryModels.DigestItem, limit int, from uuid.UUID, page int) digestStep {
	cutAt, complete, next := nextActionablePage(items, limit)
	if complete {
		return digestStep{send: items}
	}
	step := digestStep{send: items, next: next, more: true}
	if next == cutAt {
		whole := len(items)
		for whole > 0 && items[whole-1].OwnerID == cutAt {
			whole--
		}
		step.send = items[:whole]
	}
	switch {
	case bytes.Compare(next[:], from[:]) <= 0:
		step.next, step.more, step.stuck = uuid.Nil, false, true
	case page >= maxDigestPagesPerRun:
		step.next, step.more, step.ceiling = uuid.Nil, false, true
	}
	return step
}

// runDigest sends each person's digest for now's calendar day, once. It runs
// only under the per-day lock (AIMemoryDigestLock): Redis lets the day's
// first run through and turns away every other, on any instance, before its
// first read, so a second run the same day sends nobody a second digest and
// no instance starts a walk beside another. A lock that can't be checked
// (Redis down) sends nothing: a push channel fails closed. The run walks the
// actionable read a page at a time (digestPage), from the first owner to the
// last, so every owner is reached however many items the workspace holds,
// each in exactly one page; it holds one page at a time. A failed read ends
// the walk: those not reached wait for tomorrow's run, as a run cut short by
// a restart leaves them.
func runDigest(ctx context.Context, now time.Time) {
	lock := redisStore.AllowFixedWindow(ctx, registry.AIMemoryDigestLock, []string{now.Format("2006-01-02")}, 1)
	if lock.Unchecked {
		helpers.LogWarnWithContext(ctx, "memory digest: the day's lock could not be checked; no digest from this run")
		return
	}
	if !lock.Allowed {
		return
	}
	from, sent, pages := uuid.Nil, 0, 0
	for {
		items, err := listActionable(ctx, digestRead(now, from))
		if err != nil {
			helpers.LogErrorWithContext(ctx, "memory digest: query actionable items failed after %d page(s): %v", pages, err)
			break
		}
		pages++
		step := digestPage(items, maxDigestRowsPerPage, from, pages)
		n, ok := sendDigests(ctx, now.Weekday(), step.send)
		sent += n
		if !ok {
			break
		}
		if step.stuck {
			helpers.LogWarnWithContext(ctx, "memory digest: page %d (%d items, from hashed %s) would not move the walk past where it started: the walk stops there", pages, len(items), helpers.HashString(from.String())[:12])
		}
		if step.ceiling {
			helpers.LogWarnWithContext(ctx, "memory digest: the walk read its ceiling of %d pages (%d digest(s) sent): it stops there", maxDigestPagesPerRun, sent)
		}
		if !step.more || ctx.Err() != nil {
			break
		}
		from = step.next
	}
	helpers.LogInfoWithContext(ctx, "memory digest: dispatched to %d user(s) over %d page(s) of the read", sent, pages)
}

// sendDigests sends the digest of each owner of items (a page of the walk)
// who wants one today, quoting only what they can read now, and answers how
// many it sent: one read of the page's owners' preferences. ok is false when
// that read fails: then nothing is sent (a push channel fails closed).
func sendDigests(ctx context.Context, weekday time.Weekday, items []memoryModels.DigestItem) (sent int, ok bool) {
	if len(items) == 0 {
		return 0, true
	}
	byOwner := make(map[uuid.UUID][]*memoryModels.MemoryItem)
	for _, di := range items {
		byOwner[di.OwnerID] = append(byOwner[di.OwnerID], di.Item)
	}
	ownerIDs := make([]uuid.UUID, 0, len(byOwner))
	for id := range byOwner {
		ownerIDs = append(ownerIDs, id)
	}
	prefs, err := prefModels.GetByUserIDs(ownerIDs)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "memory digest: prefs lookup for %d owner(s) failed: %v", len(ownerIDs), err)
		return 0, false
	}
	for ownerID, list := range byOwner {
		if !digestWantedToday(prefs[ownerID], weekday) {
			continue
		}
		list, readable := readableDigestItems(ctx, ownerID, list)
		if !readable {
			helpers.LogErrorWithContext(ctx, "memory digest: could not read what one person can read now (hashed %s); no digest for them today", helpers.HashString(ownerID.String())[:12])
			continue
		}
		subject, body := buildDigest(list)
		if body == "" {
			continue
		}
		sendMemoryDigest(ownerID.String(), subject, body)
		sent++
	}
	return sent, true
}

// digestWantedToday decides whether the recipient should get a digest now,
// based on their email_digest_frequency. Missing prefs row → no digest
// (user hasn't opted in). "daily" → every day; "weekly" → Mondays only.
// "off"/"" → never. email_enabled is re-checked downstream by Dispatch.
func digestWantedToday(pref *prefModels.UserNotificationPreference, weekday time.Weekday) bool {
	if pref == nil || !pref.EmailEnabled {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(pref.EmailDigestFrequency)) {
	case "daily":
		return true
	case "weekly":
		return weekday == time.Monday
	default:
		return false
	}
}

// buildDigest renders a recipient's actionable items into (subject, body).
// Body is plain text (the email template renders it as text). Overdue
// commitments come first, then stale open questions; bounded by
// maxDigestItemsPerUser.
func buildDigest(items []*memoryModels.MemoryItem) (string, string) {
	// Stable ordering: overdue commitments (by due date) first, then
	// questions/other (by recency of content creation).
	sort.SliceStable(items, func(i, j int) bool {
		oi, oj := digestRank(items[i]), digestRank(items[j])
		if oi != oj {
			return oi < oj
		}
		if items[i].DueAt != nil && items[j].DueAt != nil {
			return items[i].DueAt.Before(*items[j].DueAt)
		}
		return items[i].CreatedAt.Before(items[j].CreatedAt)
	})

	if len(items) > maxDigestItemsPerUser {
		items = items[:maxDigestItemsPerUser]
	}

	var commitments, questions []string
	for _, it := range items {
		line := digestLine(it)
		switch it.Kind {
		case memoryModels.KindCommitment:
			commitments = append(commitments, line)
		case memoryModels.KindQuestion:
			questions = append(questions, line)
		default:
			questions = append(questions, line)
		}
	}

	var sb strings.Builder
	if len(commitments) > 0 {
		sb.WriteString("Overdue / due commitments:\n")
		for _, l := range commitments {
			sb.WriteString("• " + l + "\n")
		}
		sb.WriteString("\n")
	}
	if len(questions) > 0 {
		sb.WriteString("Open questions that need attention:\n")
		for _, l := range questions {
			sb.WriteString("• " + l + "\n")
		}
	}
	body := strings.TrimSpace(sb.String())
	if body == "" {
		return "", ""
	}

	total := len(commitments) + len(questions)
	subject := fmt.Sprintf("You have %d open item%s in OneCamp", total, plural(total))
	return subject, body
}

// digestRank orders kinds: overdue commitments (0), other commitments (1),
// questions (2).
func digestRank(it *memoryModels.MemoryItem) int {
	if it.Kind == memoryModels.KindCommitment {
		if it.DueAt != nil {
			return 0
		}
		return 1
	}
	return 2
}

// digestLine renders one item as a compact plain-text line with optional
// due-date suffix.
func digestLine(it *memoryModels.MemoryItem) string {
	line := strings.TrimSpace(it.Content)
	if len(line) > 200 {
		line = line[:200] + "…"
	}
	if it.DueAt != nil {
		line += " (due " + memoryDueDay(*it.DueAt).Format("Jan 2") + ")"
	}
	return line
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// SendTestMemoryDigest builds the requesting admin's current open-items digest
// and emails it to them immediately, bypassing the daily schedule, the per-day
// lock, and the per-user frequency preference, so an admin can verify email
// delivery. If they have no actionable items, a short confirmation is sent
// instead (delivery is always testable). The recipient's email_enabled and
// suppression rules are still honored by Dispatch.
func SendTestMemoryDigest(ctx context.Context, userUUID string) error {
	uid, err := uuid.Parse(strings.TrimSpace(userUUID))
	if err != nil {
		return fmt.Errorf("invalid user id")
	}
	if settings, serr := getAISettingsForMemory(ctx); serr != nil || !settings.enabled || !settings.memoryEnabled {
		return fmt.Errorf("enable Workspace AI and Workspace Memory first")
	}

	items, err := listActionable(ctx, digestReadOf(time.Now(), uid))
	if err != nil {
		return fmt.Errorf("load actionable items: %w", err)
	}
	mine := make([]*memoryModels.MemoryItem, 0, len(items))
	for _, di := range items {
		mine = append(mine, di.Item)
	}

	mine, ok := readableDigestItems(ctx, uid, mine)
	if !ok {
		return fmt.Errorf("could not check what you can read right now; try again")
	}

	subject, body := buildDigest(mine)
	if body == "" {
		subject = "OneCamp digest - test"
		body = "This is a test of your OneCamp open-items digest. You have no overdue commitments or stale open questions right now, so a normal digest would not be sent - but email delivery is working."
	} else {
		subject = "[Test] " + subject
	}
	// Synchronous, and the result is CHECKED. This is a test button: reporting
	// success without knowing is how a broken email queue looked like a working
	// one for as long as nobody read the server log.
	if sent := sendMemoryDigestNow(ctx, uid.String(), subject, body); sent == 0 {
		return fmt.Errorf("the digest could not be sent. Check that email is configured for this workspace, " +
			"that your account has an email address, and that email notifications are enabled in your settings")
	}
	return nil
}

// digestSendHour reads AI_MEMORY_DIGEST_HOUR (0-23), defaulting to
// digestDefaultHour. Unset or out-of-range falls back to the default.
func digestSendHour() int {
	v := strings.TrimSpace(os.Getenv("AI_MEMORY_DIGEST_HOUR"))
	if v == "" {
		return digestDefaultHour
	}
	h, err := strconv.Atoi(v)
	if err != nil || h < 0 || h > 23 {
		return digestDefaultHour
	}
	return h
}
