// Package models (Guest) is the Postgres data-access layer for guest access
// grants (migration 97). Only the SHA-256 hash of a link token is stored;
// lookups are by hash. The business layer generates tokens, hashes them, and
// enforces the workspace guest-access policy.
//
// A guest grant authorizes an external person (no OneCamp account) to reach
// exactly one resource for a bounded time. Guests are never written to the
// users table, so they cannot leak into rosters, search, memory, or mentions.
package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	guestDomain "github.com/akashc777/OneCamp/domain/Guest"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	"github.com/akashc777/OneCamp/models/pgexec"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Resource types and capabilities.
const (
	ResourceMeeting = "meeting"
	// ResourceCall is one call's invite (HU13): its resource id is the call
	// (business/CallState's session), and it opens that call alone.
	ResourceCall    = "call"
	ResourceDoc     = "doc"
	ResourceBoard   = "board"
	ResourceTable   = "table"
	ResourceChannel = "channel"
	// ResourceProject is a client's view of one project's tasks.
	ResourceProject = "project"

	CapabilityJoin    = "join"
	CapabilityView    = "view"
	CapabilityComment = "comment"
	// CapabilityPost lets a channel guest write as well as read.
	CapabilityPost = "post"
	// CapabilityEdit is a board link's guest who draws (miro-33): reads,
	// comments and changes the canvas, and nothing else.
	CapabilityEdit = "edit"
)

// GuestGrant mirrors a row of guest_grants. The raw token is never stored.
type GuestGrant struct {
	Id           uuid.UUID `json:"id"`
	ResourceType string    `json:"resource_type"`
	ResourceID   string    `json:"resource_id"`
	Capability   string    `json:"capability"`
	CreatedBy    uuid.UUID `json:"created_by"`
	// ExpiresAt nil means the grant lasts until somebody revokes it. A sentinel
	// far-future date was the alternative and would read as a real expiry in the
	// admin's grant list.
	ExpiresAt *time.Time `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`

	// A doc's view grant published as a web page (docs C6, migration 350):
	// its address, whether search engines may find it, whether members may
	// copy it, its password (bcrypt) and the version every unlock is for.
	// Slug nil: not published.
	Slug          *string    `json:"slug,omitempty"`
	Indexable     bool       `json:"indexable"`
	AllowCopies   bool       `json:"allow_copies"`
	PasswordHash  *string    `json:"-"`
	UnlockVersion int        `json:"-"`
	PublishedAt   *time.Time `json:"published_at,omitempty"`
	PublishedBy   *uuid.UUID `json:"published_by,omitempty"`

	// InviteeEmail is the address a board invite was made for and mailed to
	// (migration 630), trimmed and in lower case; nil for a plain link, which
	// names no one.
	InviteeEmail *string `json:"invitee_email,omitempty"`
}

// ErrSlugTaken is an address another live grant has.
var ErrSlugTaken = errors.New("guest: that address is taken")

// LinkCapDays is the workspace's longest link lifetime in days (the policy
// guest.link.max_days, 0 for none). business/Guest sets it; the model only
// reads it, so every query that asks "is this grant live" asks the same thing.
var LinkCapDays = func(context.Context) int { return 0 }

// StandingSQL is the one SQL definition of a standing link, which the cap
// leaves alone: a meeting link with an address, a personal room (calls
// CALLS-2). IsStanding is its Go side; the two are held together by tests.
const StandingSQL = `(resource_type = 'meeting' AND slug IS NOT NULL)`

// IsStanding reports whether a grant is a standing link. Pure.
func IsStanding(g *GuestGrant) bool {
	return g != nil && g.ResourceType == ResourceMeeting && g.Slug != nil
}

// StandingOf is a resource's standing link among its links (a personal
// room's, nil for none), and the others in their order: what a room's host
// is shown, and which links "turn off the earlier links" may turn off. Pure.
func StandingOf(links []*GuestGrant) (*GuestGrant, []*GuestGrant) {
	var standing *GuestGrant
	others := make([]*GuestGrant, 0, len(links))
	for _, g := range links {
		if IsStanding(g) {
			if standing == nil {
				standing = g
			}
			continue
		}
		others = append(others, g)
	}
	return standing, others
}

// liveSQL is the one SQL predicate for a live grant, the cap as parameter n:
// not revoked, not past its own expiry, and, unless standing or there is no
// cap, made less than the cap's days ago. business/Guest grantExpired is its
// Go side.
// LiveGrantsSQL is a subquery of the live grants' ids, the link cap its $n:
// for the rows of another table that hang off a grant (call_admissions).
func LiveGrantsSQL(n int) string {
	return `SELECT id FROM guest_grants WHERE ` + liveSQL(n)
}

func liveSQL(n int) string {
	p := fmt.Sprintf("$%d::int", n)
	return `revoked_at IS NULL AND (expires_at IS NULL OR expires_at > NOW()) AND (` + p + ` = 0 OR ` + StandingSQL +
		` OR created_at > NOW() - make_interval(days => ` + p + `))`
}

type scanner interface {
	Scan(dest ...any) error
}

const grantColumns = `id, resource_type, resource_id, capability, created_by, expires_at, revoked_at, created_at,
	slug, indexable, allow_copies, password_hash, unlock_version, published_at, published_by, invitee_email`

// grantRow is scanGrant for pgexec's reads.
func grantRow(r pgexec.Row) (*GuestGrant, error) { return scanGrant(r) }

func scanGrant(s scanner) (*GuestGrant, error) {
	var g GuestGrant
	var revokedAt, expiresAt, publishedAt sql.NullTime
	var slug, password, invitee sql.NullString
	var publishedBy uuid.NullUUID
	if err := s.Scan(&g.Id, &g.ResourceType, &g.ResourceID, &g.Capability,
		&g.CreatedBy, &expiresAt, &revokedAt, &g.CreatedAt,
		&slug, &g.Indexable, &g.AllowCopies, &password, &g.UnlockVersion, &publishedAt, &publishedBy, &invitee); err != nil {
		return nil, err
	}
	if invitee.Valid {
		g.InviteeEmail = &invitee.String
	}
	if revokedAt.Valid {
		g.RevokedAt = &revokedAt.Time
	}
	if expiresAt.Valid {
		g.ExpiresAt = &expiresAt.Time
	}
	if slug.Valid {
		g.Slug = &slug.String
	}
	if password.Valid {
		g.PasswordHash = &password.String
	}
	if publishedAt.Valid {
		g.PublishedAt = &publishedAt.Time
	}
	if publishedBy.Valid {
		g.PublishedBy = &publishedBy.UUID
	}
	return &g, nil
}

// CreateGrant inserts a new grant (token hash + scope) and returns its id.
// expiresAt nil creates a grant that lasts until it is revoked.
//
// It runs through pgexec, so inside pgexec.InTx it is part of that
// transaction: a personal room's link is made and published at its address
// in one (business/Guest NewRoom).
func CreateGrant(ctx context.Context, tokenHash []byte, resourceType, resourceID, capability string, createdBy uuid.UUID, expiresAt *time.Time) (uuid.UUID, error) {
	return CreateLockedGrant(ctx, tokenHash, resourceType, resourceID, capability, createdBy, expiresAt, nil)
}

// CreateLockedGrant is CreateGrant for a link made with a password: its
// bcrypt hash (nil for none) is written with the row, so the link never
// opens without it, not even for a moment.
func CreateLockedGrant(ctx context.Context, tokenHash []byte, resourceType, resourceID, capability string, createdBy uuid.UUID, expiresAt *time.Time, passwordHash *string) (uuid.UUID, error) {
	id := uuid.New()
	const q = `INSERT INTO guest_grants (id, token_hash, resource_type, resource_id, capability, created_by, expires_at, password_hash)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`
	_, err := pgexec.Exec(ctx, q, id, tokenHash, resourceType, resourceID, capability, createdBy, expiresAt, passwordHash)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/CreateGrant err: %+v", err)
		return uuid.Nil, err
	}
	return id, nil
}

// CreateInvite is CreateLockedGrant for a board invite: the grant is written
// with the address it is for (email, as NormalInviteAddress keeps it), in one
// statement that writes nothing when the resource already holds a live invite
// for that address (domain/Guest InsertInvite). made is false then, and no
// row was written.
func CreateInvite(ctx context.Context, tokenHash []byte, resourceType, resourceID, capability string, createdBy uuid.UUID, expiresAt *time.Time, passwordHash *string, email string) (id uuid.UUID, made bool, err error) {
	id = uuid.New()
	n, err := pgexec.Exec(ctx, guestDomain.InsertInvite(liveSQL(10)), id, tokenHash, resourceType, resourceID, capability, createdBy, expiresAt, passwordHash, email, LinkCapDays(ctx))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/CreateInvite err: %+v", err)
		return uuid.Nil, false, err
	}
	if n == 0 {
		return uuid.Nil, false, nil
	}
	return id, true, nil
}

// GetActiveByHash returns the active (non-revoked, non-expired) grant for a
// token hash, or (nil, nil) if none. Used on every guest request.
func GetActiveByHash(ctx context.Context, tokenHash []byte) (*GuestGrant, error) {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	q := `SELECT ` + grantColumns + ` FROM guest_grants
		WHERE token_hash=$1 AND ` + liveSQL(2)
	g, err := scanGrant(postgresInit.DBConn.SqlDB.QueryRowContext(dbctx, q, tokenHash, LinkCapDays(ctx)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/GetActiveByHash err: %+v", err)
		return nil, err
	}
	return g, nil
}

// GetByID returns a grant by id regardless of state (admin lookup).
//
// Inside pgexec.InTx it reads that transaction's rows: a room's link is
// published in the transaction that made it.
func GetByID(ctx context.Context, id uuid.UUID) (*GuestGrant, error) {
	const q = `SELECT ` + grantColumns + ` FROM guest_grants WHERE id=$1`
	g, ok, err := pgexec.QueryOne(ctx, q, grantRow, id)
	if err == nil && !ok {
		return nil, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/GetByID err: %+v", err)
		return nil, err
	}
	return g, nil
}

// Revoke marks a grant revoked (idempotent). Admin-scoped: any admin may
// revoke any grant, so there is no created_by constraint here (the controller
// enforces the admin gate).
func Revoke(ctx context.Context, id uuid.UUID) error {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	const q = `UPDATE guest_grants SET revoked_at=NOW() WHERE id=$1 AND revoked_at IS NULL`
	res, err := postgresInit.DBConn.SqlDB.ExecContext(dbctx, q, id)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/Revoke err: %+v", err)
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// RevokeLiveForResource turns off every live grant to one resource (revoked
// as Revoke does; expired ones are left as they are) and answers how many.
// Inside pgexec.InTx it is part of that transaction.
func RevokeLiveForResource(ctx context.Context, resourceType, resourceID string) (int64, error) {
	return revokeLiveForResource(ctx, resourceType, resourceID, nil)
}

// RevokeLiveForResourceAt is RevokeLiveForResource with the grants revoked at
// at: a room's links end at the moment its meeting closes (business/CallRoom),
// so ReviveRevokedAt can bring back those links alone.
func RevokeLiveForResourceAt(ctx context.Context, resourceType, resourceID string, at time.Time) (int64, error) {
	return revokeLiveForResource(ctx, resourceType, resourceID, &at)
}

// revokeLiveForResource revokes at at, or at the database's now for nil.
func revokeLiveForResource(ctx context.Context, resourceType, resourceID string, at *time.Time) (int64, error) {
	q := `UPDATE guest_grants SET revoked_at = COALESCE($4::timestamptz, NOW())
		WHERE resource_type = $1 AND resource_id = $2 AND ` + liveSQL(3)
	n, err := pgexec.Exec(ctx, q, resourceType, resourceID, LinkCapDays(ctx), at)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/RevokeLiveForResource err: %+v", err)
		return 0, err
	}
	return n, nil
}

// ReviveRevokedAt turns back on the grants to one resource revoked at at
// (RevokeLiveForResourceAt's), at the addresses they had, and answers how
// many: an event call's links as its event comes back from the trash
// (business/CallRoom ReopenEventCall). A link revoked at any other moment (an
// admin's turn-off) stays off. An address another live grant took meanwhile
// is refused by the index of live addresses, as a unique violation. Inside
// pgexec.InTx it is part of that transaction.
func ReviveRevokedAt(ctx context.Context, resourceType, resourceID string, at time.Time) (int64, error) {
	return pgexec.Exec(ctx, `UPDATE guest_grants SET revoked_at = NULL
		WHERE resource_type = $1 AND resource_id = $2 AND revoked_at = $3`, resourceType, resourceID, at)
}

// ResourceExists reports whether ANY guest grant (active or not) exists for a
// resource id. Used by the LiveKit webhook router to decide whether a `meet-`
// room belongs to this instance (mirrors the DM "any participant in our DB"
// ownership check for a shared-LiveKit deployment).
func ResourceExists(ctx context.Context, resourceID string) (bool, error) {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	const q = `SELECT EXISTS (SELECT 1 FROM guest_grants WHERE resource_id=$1)`
	var exists bool
	if err := postgresInit.DBConn.SqlDB.QueryRowContext(dbctx, q, resourceID).Scan(&exists); err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/ResourceExists err: %+v", err)
		return false, err
	}
	return exists, nil
}

// ResourceCreator is who made the first grant to a resource, live or not: for
// an instant meeting, its host. ok is false when there is none.
func ResourceCreator(ctx context.Context, resourceType, resourceID string) (uuid.UUID, bool, error) {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	const q = `SELECT created_by FROM guest_grants
		WHERE resource_type = $1 AND resource_id = $2 ORDER BY created_at ASC LIMIT 1`
	var by uuid.UUID
	err := postgresInit.DBConn.SqlDB.QueryRowContext(dbctx, q, resourceType, resourceID).Scan(&by)
	if errors.Is(err, sql.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/ResourceCreator err: %+v", err)
		return uuid.Nil, false, err
	}
	return by, true, nil
}

// Used by the admin guest-grants view.
func ListActive(ctx context.Context) ([]*GuestGrant, error) {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	q := `SELECT ` + grantColumns + ` FROM guest_grants
		WHERE ` + liveSQL(1) + `
		ORDER BY created_at DESC`
	rows, err := postgresInit.DBConn.SqlDB.QueryContext(dbctx, q, LinkCapDays(ctx))
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/ListActive err: %+v", err)
		return nil, err
	}
	defer rows.Close()
	var out []*GuestGrant
	for rows.Next() {
		g, scanErr := scanGrant(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// WithActiveGrants is which of ids, resources of one type, have a live grant:
// not revoked, not expired. One query for a page of a list (the active-grants
// index covers it); none for no ids.
func WithActiveGrants(ctx context.Context, resourceType string, ids []string) (map[string]bool, error) {
	live := map[string]bool{}
	if len(ids) == 0 {
		return live, nil
	}
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	q := `SELECT DISTINCT resource_id FROM guest_grants
		WHERE resource_type = $1 AND resource_id = ANY($2) AND ` + liveSQL(3)
	rows, err := postgresInit.DBConn.SqlDB.QueryContext(dbctx, q, resourceType, pq.Array(ids), LinkCapDays(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		live[id] = true
	}
	return live, rows.Err()
}

// ListActiveForResource is the live grants to one resource, newest first:
// its share links and its guest invites.
func ListActiveForResource(ctx context.Context, resourceType, resourceID string) ([]*GuestGrant, error) {
	return ListActiveOfKind(ctx, resourceType, resourceID, guestDomain.AllGrants)
}

// ListActiveOfKind is the live grants of one kind to one resource, newest
// first (guestDomain.ListForResource).
func ListActiveOfKind(ctx context.Context, resourceType, resourceID string, kind guestDomain.ListKind) ([]*GuestGrant, error) {
	q := guestDomain.ListForResource(grantColumns, liveSQL(3), kind)
	out, err := pgexec.Query(ctx, q, grantRow, resourceType, resourceID, LinkCapDays(ctx))
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []*GuestGrant{}
	}
	return out, nil
}

// AddressesOf is the address of each room's live standing link, by room, in
// one read: what a page of calendar events shows of their calls (calendar
// B11). A room with none is left out.
func AddressesOf(ctx context.Context, rooms []string) (map[string]string, error) {
	out := map[string]string{}
	if len(rooms) == 0 {
		return out, nil
	}
	q := `SELECT ` + grantColumns + ` FROM guest_grants
		WHERE resource_type = $1 AND resource_id = ANY($2) AND ` + StandingSQL + ` AND ` + liveSQL(3)
	links, err := pgexec.Query(ctx, q, grantRow, ResourceMeeting, rooms, LinkCapDays(ctx))
	if err != nil {
		return nil, err
	}
	for _, g := range links {
		out[g.ResourceID] = *g.Slug
	}
	return out, nil
}

// ListLiveStanding is every live standing link (a personal room's), for
// putting their guests out of the rooms' calls when rooms are turned off.
func ListLiveStanding(ctx context.Context) ([]*GuestGrant, error) {
	q := `SELECT ` + grantColumns + ` FROM guest_grants WHERE ` + StandingSQL + ` AND ` + liveSQL(1)
	return pgexec.Query(ctx, q, grantRow, LinkCapDays(ctx))
}

// GetLiveBySlug is the grant a published address names: nobody revoked it.
// An expired one is answered too, so its page can say it expired; nil when
// no live grant has the address.
func GetLiveBySlug(ctx context.Context, slug string) (*GuestGrant, error) {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	const q = `SELECT ` + grantColumns + ` FROM guest_grants WHERE slug = $1 AND revoked_at IS NULL`
	g, err := scanGrant(postgresInit.DBConn.SqlDB.QueryRowContext(dbctx, q, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/GetLiveBySlug err: %+v", err)
		return nil, err
	}
	return g, nil
}

// Publication is what publishing sets on a grant.
type Publication struct {
	Slug        string
	Indexable   bool
	AllowCopies bool
	// PasswordHash is the password to keep; nil for none.
	PasswordHash *string
	// NewUnlock ends every unlock given before (a new password or address).
	NewUnlock   bool
	PublishedBy uuid.UUID
}

// Publish publishes a live grant at an address, and takes the address off
// any other live grant to the same resource: a doc has one published page.
// ErrSlugTaken when another resource's live grant has the address. Its two
// statements are one transaction (pgexec.InTx), or part of the caller's.
func Publish(ctx context.Context, id uuid.UUID, p Publication) (*GuestGrant, error) {
	const others = `UPDATE guest_grants SET slug = NULL, indexable = false, allow_copies = false, password_hash = NULL,
		unlock_version = unlock_version + 1, published_at = NULL, published_by = NULL
		WHERE id <> $1 AND slug IS NOT NULL AND revoked_at IS NULL
		  AND (resource_type, resource_id) = (SELECT resource_type, resource_id FROM guest_grants WHERE id = $1)`
	bump := 0
	if p.NewUnlock {
		bump = 1
	}
	const q = `UPDATE guest_grants SET slug = $2, indexable = $3, allow_copies = $4, password_hash = $5,
		unlock_version = unlock_version + $6, published_at = COALESCE(published_at, NOW()), published_by = COALESCE(published_by, $7)
		WHERE id = $1 AND revoked_at IS NULL RETURNING ` + grantColumns
	var g *GuestGrant
	err := pgexec.InTx(ctx, func(ctx context.Context) error {
		if _, err := pgexec.Exec(ctx, others, id); err != nil {
			return err
		}
		got, ok, err := pgexec.QueryOne(ctx, q, grantRow,
			id, p.Slug, p.Indexable, p.AllowCopies, p.PasswordHash, bump, p.PublishedBy)
		if ok {
			g = got
		}
		return err
	})
	switch {
	case helpers.IsUniqueViolation(err):
		return nil, ErrSlugTaken
	case err != nil:
		helpers.LogErrorWithContext(ctx, "models/Guest/Publish err: %+v", err)
		return nil, err
	}
	return g, nil
}

// SlugFree reports whether address slug is free for a grant to resource
// (resourceType, resourceID): no live grant to another resource has it.
// Asked before publishing inside a transaction, which a taken address would
// end (a personal room's name, then its name with letters).
func SlugFree(ctx context.Context, slug, resourceType, resourceID string) (bool, error) {
	taken, err := pgexec.Scalar[bool](ctx, `SELECT EXISTS (SELECT 1 FROM guest_grants WHERE slug = $1 AND revoked_at IS NULL AND (resource_type, resource_id) <> ($2, $3))`,
		slug, resourceType, resourceID)
	return !taken, err
}

// Unpublish takes a grant's address away, and its page with it; the link's
// token keeps working until it is revoked. Nil when the grant isn't live or
// has no address: a grant that isn't on the web keeps its password.
func Unpublish(ctx context.Context, id uuid.UUID) (*GuestGrant, error) {
	dbctx, cancel := context.WithTimeout(ctx, postgresInit.DBConn.DBTimeout)
	defer cancel()
	const q = `UPDATE guest_grants SET slug = NULL, indexable = false, allow_copies = false, password_hash = NULL,
		unlock_version = unlock_version + 1, published_at = NULL, published_by = NULL
		WHERE id = $1 AND revoked_at IS NULL AND slug IS NOT NULL RETURNING ` + grantColumns
	g, err := scanGrant(postgresInit.DBConn.SqlDB.QueryRowContext(dbctx, q, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/Unpublish err: %+v", err)
		return nil, err
	}
	return g, nil
}

// LiveGrantIDsOf is the ids of the live grants to these resources of one
// type, in one read.
func LiveGrantIDsOf(ctx context.Context, resourceType string, resourceIDs []string) ([]uuid.UUID, error) {
	if len(resourceIDs) == 0 {
		return nil, nil
	}
	return pgexec.Query(ctx, `SELECT id FROM guest_grants WHERE resource_type = $1 AND resource_id = ANY($2) AND `+liveSQL(3),
		func(r pgexec.Row) (id uuid.UUID, err error) {
			err = r.Scan(&id)
			return id, err
		}, resourceType, resourceIDs, LinkCapDays(ctx))
}

// ForgetResources removes every grant, live or not, to these resources of
// one type, gone for good. It says how many it removed.
func ForgetResources(ctx context.Context, resourceType string, resourceIDs []string) (int64, error) {
	if len(resourceIDs) == 0 {
		return 0, nil
	}
	return pgexec.Exec(ctx, `DELETE FROM guest_grants WHERE resource_type = $1 AND resource_id = ANY($2)`, resourceType, resourceIDs)
}

// LinkChange is a live link's new role, end and password, as ChangeLink
// writes them: PasswordHash is the whole new value (nil: none), and
// NewUnlock moves the unlock version, ending every unlock and live token
// given under the password before.
type LinkChange struct {
	Capability   string
	ExpiresAt    *time.Time
	PasswordHash *string
	NewUnlock    bool
}

// ChangeLink writes a live board link's role, end and password, and answers
// the link as it now is; nil when it is not a live board link (revoked, or
// never one) or is no longer as was (read before the change was made) left it:
// a compare-and-set, so a change made from a stale read (two managers at
// once) never writes back what the other just set, a new password above all.
func ChangeLink(ctx context.Context, id uuid.UUID, was *GuestGrant, c LinkChange) (*GuestGrant, error) {
	if was == nil {
		return nil, nil
	}
	bump := 0
	if c.NewUnlock {
		bump = 1
	}
	const q = `UPDATE guest_grants SET capability = $2, expires_at = $3, password_hash = $4, unlock_version = unlock_version + $5
		WHERE id = $1 AND revoked_at IS NULL AND resource_type = 'board'
		  AND capability = $6 AND expires_at IS NOT DISTINCT FROM $7 AND password_hash IS NOT DISTINCT FROM $8 AND unlock_version = $9
		RETURNING ` + grantColumns
	g, ok, err := pgexec.QueryOne(ctx, q, grantRow, id, c.Capability, c.ExpiresAt, c.PasswordHash, bump,
		was.Capability, was.ExpiresAt, was.PasswordHash, was.UnlockVersion)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "models/Guest/ChangeLink err: %+v", err)
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return g, nil
}
