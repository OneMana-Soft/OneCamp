// Package domain holds the booking pages' query text; models/postgres/Booking
// runs it.
package domain

import (
	"github.com/google/uuid"

	userDomain "github.com/akashc777/OneCamp/domain/User"
)

// PageLockKey is the lock a booking page's bookings are taken and moved
// under, for the rest of the transaction (pgexec.LockXact): one at a time per
// page.
func PageLockKey(page uuid.UUID) string { return "booking:" + page.String() }

// HostLockKey is the lock every page of one host takes a booking or a move
// under, before its page's (PageLockKey), for the rest of the transaction:
// two guests booking or moving to one person's time on two of their pages,
// one at a time.
func HostLockKey(host uuid.UUID) string { return "booking_host:" + host.String() }

// HostClash is whether an active booking other than $4 (NULL for none: the
// one being moved is no clash with itself) overlaps $2..$3 on page $1, or is
// host $5's on any page of theirs: one on a page they own that no other host
// was given (host_id NULL). Their pages by idx_booking_pages_user, each
// page's live bookings by idx_bookings_page_time.
const HostClash = `
	SELECT EXISTS (SELECT 1 FROM bookings WHERE page_id = $1 AND cancelled_at IS NULL
	                 AND starts_at < $3 AND ends_at > $2 AND id IS DISTINCT FROM $4)
	    OR EXISTS (SELECT 1 FROM booking_pages p JOIN bookings b ON b.page_id = p.id
	                WHERE p.user_id = $5 AND b.cancelled_at IS NULL AND b.host_id IS NULL
	                  AND b.starts_at < $3 AND b.ends_at > $2 AND b.id IS DISTINCT FROM $4)`

// OwnerClash is HostClash's second half alone: whether owner $1 has an active
// booking other than $4 (NULL for none) overlapping $2..$3 on any page of
// theirs that no other host was given (host_id NULL). A round-robin page asks
// it before giving a slot to its owner, whose other pages Turns doesn't read;
// the whole HostClash would count another host's booking on that page as the
// owner's. Their pages by idx_booking_pages_user, each page's live bookings by
// idx_bookings_page_time.
const OwnerClash = `
	SELECT EXISTS (SELECT 1 FROM booking_pages p JOIN bookings b ON b.page_id = p.id
	                WHERE p.user_id = $1 AND b.cancelled_at IS NULL AND b.host_id IS NULL
	                  AND b.starts_at < $3 AND b.ends_at > $2 AND b.id IS DISTINCT FROM $4)`

// RecentByEmail is how many bookings address $2 (any case) made on page $1
// since $3, cancelled ones too: the per-address cap (bookingModel.Cap) that
// Reserve counts under its locks.
const RecentByEmail = `
	SELECT COUNT(*) FROM bookings WHERE page_id = $1 AND lower(guest_email) = lower($2) AND created_at > $3`

// Turns is, for round-robin page $1, each of the people $2 (uuid[]) with a
// live booking on it, a booking theirs by its host_id, or the page's owner
// $5's when that is NULL: when their newest was made, and whether one but
// booking $6 (NULL for none) overlaps $3..$4. One pass over the page's live
// bookings (idx_bookings_page_time); the people never booked are not in it.
const Turns = `
	SELECT COALESCE(host_id, $5) AS who, max(created_at),
	       bool_or(starts_at < $4 AND ends_at > $3 AND id IS DISTINCT FROM $6)
	  FROM bookings WHERE page_id = $1 AND cancelled_at IS NULL AND COALESCE(host_id, $5) = ANY($2::uuid[])
	 GROUP BY 1`

// UpcomingBookedEvents is the event, guest name and page title of every
// active booking organiser $1 organises that hasn't ended by $2. A booking's
// organiser is its host_id (a round-robin booking given to a host), else its
// page's owner. Only pages $1 owns or was ever invited to host are read
// (idx_booking_pages_user; idx_booking_page_hosts_user, then each page by
// its key: a host who left still organises what was given them), each
// page's live bookings by idx_bookings_page_time.
const UpcomingBookedEvents = `
	SELECT b.event_uuid, b.guest_name, p.title
	  FROM (SELECT id, user_id, title FROM booking_pages WHERE user_id = $1
	        UNION SELECT p.id, p.user_id, p.title FROM booking_page_hosts h JOIN booking_pages p ON p.id = h.page_id
	         WHERE h.user_id = $1) p
	  JOIN bookings b ON b.page_id = p.id AND b.cancelled_at IS NULL
	 WHERE COALESCE(b.host_id, p.user_id) = $1 AND b.event_uuid IS NOT NULL AND b.ends_at > $2`

// BookingByID is one booking by its id, for a job that names it (its guest's
// reminder): the model selects its own columns before it.
const BookingByID = `FROM bookings WHERE id = $1`

// QuestionsKept ends the WHERE of SavePage's update: every question id the
// edit gives back ($14, text[]) is one the page asks now. A question's id is
// the server's: never one a client made up, or another page's.
const QuestionsKept = `
			   AND $14::text[] <@ ARRAY(SELECT q->>'id' FROM jsonb_array_elements(booking_pages.questions) q)`

// SlugHolder is the page at an address ($1), deleted or not: its owner, its
// title and whether it is deleted. The address's unique key holds a deleted
// page's address for its owner (making a page there revives it), so a clash
// on it is told whose it is.
const SlugHolder = `SELECT user_id, title, deleted_at IS NOT NULL FROM booking_pages WHERE slug = $1`

// EligibleHosts is which of $1 (uuid[]) can host a team page: active human
// members, never a bot, someone from outside the workspace or one who left
// (userDomain.MemberWhere, the one rule).
const EligibleHosts = `SELECT id FROM users WHERE id = ANY($1::uuid[]) AND ` + userDomain.MemberWhere

// InviteHosts invites $2 (uuid[]) to host page $1: someone new is invited,
// someone who left is invited again (accepted_at and left_at cleared), and
// someone invited or hosting already is left as they are. It returns who was
// invited now.
const InviteHosts = `INSERT INTO booking_page_hosts (page_id, user_id)
	SELECT $1, u FROM unnest($2::uuid[]) u
	ON CONFLICT (page_id, user_id) DO UPDATE SET invited_at = now(), accepted_at = NULL, left_at = NULL
	 WHERE booking_page_hosts.left_at IS NOT NULL
	RETURNING user_id`

// DropHosts takes every host of page $1 not among $2 (uuid[]) off it: their
// row stays, with left_at.
const DropHosts = `UPDATE booking_page_hosts SET left_at = now()
	WHERE page_id = $1 AND left_at IS NULL AND NOT (user_id = ANY($2::uuid[]))`

// HostsOfPages is every host row of pages $1 (uuid[]) whose member is still
// in the workspace, in the order they were invited: someone who left it is no
// host, named, counted or booked (CR-452).
const HostsOfPages = `SELECT h.page_id, h.user_id, h.invited_at, h.accepted_at, h.left_at
	FROM booking_page_hosts h JOIN users u ON u.id = h.user_id AND u.deleted_at IS NULL
	WHERE h.page_id = ANY($1::uuid[]) ORDER BY h.invited_at, h.user_id`

// HostsLeaveGonePage is a step after a `gone` step that deleted a page
// (RETURNING its id): every host still on it leaves, softly, so a page made
// again on its address asks them afresh (InviteHosts) rather than finding
// them accepted, and nobody stays on a page that is gone.
const HostsLeaveGonePage = `hosts_left AS (UPDATE booking_page_hosts h SET left_at = now()
	FROM gone WHERE h.page_id = gone.id AND h.left_at IS NULL)`

// Hosting is the live pages member $1 is invited to or hosts, through their
// own rows alone: newest invitation first.
const Hosting = `SELECT p.id, p.user_id, p.title, p.slug, h.invited_at, h.accepted_at, h.left_at
	FROM booking_page_hosts h JOIN booking_pages p ON p.id = h.page_id
	WHERE h.user_id = $1 AND h.left_at IS NULL AND p.deleted_at IS NULL
	ORDER BY h.invited_at DESC`

// hostRow is member $2's own row on live page $1, still on it: what accepting
// and leaving change, returning the page's owner.
const hostRow = `
	FROM booking_pages p WHERE h.page_id = $1 AND h.user_id = $2 AND h.left_at IS NULL
	 AND p.id = h.page_id AND p.deleted_at IS NULL RETURNING p.user_id`

// AcceptHost is member $2 accepting page $1 (once: a second accept keeps the
// first's time).
const AcceptHost = `UPDATE booking_page_hosts h SET accepted_at = COALESCE(h.accepted_at, now())` + hostRow

// LeaveHost is member $2 leaving page $1.
const LeaveHost = `UPDATE booking_page_hosts h SET left_at = now()` + hostRow
