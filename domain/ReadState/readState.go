package domain

// A person's read marks, every kind read in one statement: their Inbox's last
// look (last_seen_activity), the mark and unread count of each channel
// (last_seen_channel) and each DM or group (last_seen_chat) they have read,
// and each thread they have read since that last look
// (thread_participants.last_read_at).
// The sidebar, the unread summary, the Inbox badge and the feed's dots read
// them here once per request; each used to read its own, up to eight
// statements a sidebar.

import (
	"context"
	"time"

	savedItemDomain "github.com/akashc777/OneCamp/domain/SavedItem"
	"github.com/akashc777/OneCamp/models/pgexec"
	readStateModels "github.com/akashc777/OneCamp/models/postgres/ReadState"
	"github.com/google/uuid"
)

// Mark is one conversation's read mark: when the person last read it, how
// many messages since are others' and live (models/postgres/ReadState's
// Unread rule), and when the newest of those came. Unread and LastUnreadAt are
// only counted for the conversations a read asks about.
type Mark struct {
	At           time.Time
	Unread       uint64
	LastUnreadAt *time.Time
}

// State is all of a person's read marks: Activity is their Inbox's last look
// (zero when they never opened it), Channels are by channel id and Chats by a
// DM's or group's grouping id. A conversation they never read has no entry.
// Threads are the threads' marks (the marker the Threads badge counts by), by
// the root's lower-case uuid, a thread's id (business/ThreadIndex): only those
// after the last look, the only ones that can clear an item from the Inbox
// (business/Activity's unreadInInbox: an item after the last look, read at or
// after it came).
//
// Snoozed are the notices they snoozed from their Inbox that are still to
// come back (domain/SavedItem SnoozeMarks), by the feed's key, with the time
// each comes back: the Inbox and its badge leave them out until then.
// Returned are those whose snooze came back at its time since the last look
// (domain/SavedItem ReturnedMarks), by the feed's key, with the time each came
// back: the Inbox counts them unread from then, as new arrivals.
type State struct {
	Activity time.Time
	Channels map[string]Mark
	Chats    map[string]Mark
	Threads  map[string]time.Time
	Snoozed  map[string]time.Time
	Returned map[string]time.Time
}

// Sidebar is every read mark of user, with the unread counts of the channels
// and the DMs and groups asked (the ones the sidebar lists): one statement.
// Every mark comes back, a channel left included, as Marks reads them; only
// the counts are bound to what was asked. A channel id that is not a uuid is
// not asked: it has no posts to count, and would fail the whole statement.
func Sidebar(ctx context.Context, user uuid.UUID, channels, chats []string) (State, error) {
	asked := make([]string, 0, len(channels))
	for _, ch := range channels {
		if _, err := uuid.Parse(ch); err == nil {
			asked = append(asked, ch)
		}
	}
	return read(ctx, sidebarQuery, user, readStateModels.Keys(asked), readStateModels.Keys(chats))
}

// Marks is every read mark of user, without counts: one statement, for the
// Inbox badge and the feed's dots.
func Marks(ctx context.Context, user uuid.UUID) (State, error) {
	return read(ctx, marksQuery, user)
}

// sidebarQuery is each kind's marks: a channel's and a conversation's with
// its unread rows, counted only when its key is among those asked ($2 the
// channels, $3 the grouping ids), the Inbox's last look and the threads' marks
// since it.
var sidebarQuery = counted("c", readStateModels.Channel, "$2") + `
		UNION ALL
		` + counted("m", readStateModels.Chat, "$3") + `
		UNION ALL
		` + lastLook + `
		UNION ALL
		` + threadMarks + `
		UNION ALL
		` + savedItemDomain.SnoozeMarks + `
		UNION ALL
		` + savedItemDomain.ReturnedMarks

// marksQuery is each kind's marks alone.
var marksQuery = marked("c", readStateModels.Channel) + `
		UNION ALL
		` + marked("m", readStateModels.Chat) + `
		UNION ALL
		` + lastLook + `
		UNION ALL
		` + threadMarks + `
		UNION ALL
		` + savedItemDomain.SnoozeMarks + `
		UNION ALL
		` + savedItemDomain.ReturnedMarks

// lastLook is the Inbox's last look of $1.
const lastLook = `SELECT 'a', '', user_last_seen, 0::bigint, NULL::timestamptz FROM last_seen_activity WHERE user_id = $1`

// threadMarks is each thread's mark of $1 after their Inbox's last look (all
// of them when they never opened it), served by idx_thread_participants_user.
// The bound is safe: unreadInInbox needs an item after the last look, and
// engaged a mark at or after the item, so a mark at or before the last look
// never clears one; `>` also drops a thread opened but never read (NULL).
const threadMarks = `SELECT 't', thread_id::text, last_read_at, 0::bigint, NULL::timestamptz FROM thread_participants
		 WHERE user_uuid = $1 AND last_read_at > COALESCE((SELECT user_last_seen FROM last_seen_activity WHERE user_id = $1), '-infinity'::timestamptz)`

// counted is kind's marks of $1 with the rows each hasn't read: the rows'
// own key is bound to the asked list, so the rows of a conversation not asked
// are never read.
func counted(kind string, t readStateModels.Table, asked string) string {
	return `SELECT '` + kind + `' AS kind, lsc.` + t.Key + `::text AS ref, lsc.user_last_seen AS at,
			COUNT(m.id) AS unread, MAX(m.created_at) AS last_unread_at
		FROM ` + t.Marker + ` lsc
		LEFT JOIN ` + t.Rows + ` m ON m.` + t.RowKey + ` = ANY(` + asked + `::` + t.KeyOf + `[]) AND ` + t.Unread() + `
		WHERE lsc.user_id = $1
		GROUP BY lsc.` + t.Key + `, lsc.user_last_seen`
}

// marked is kind's marks of $1, with nothing counted.
func marked(kind string, t readStateModels.Table) string {
	return `SELECT '` + kind + `' AS kind, ` + t.Key + `::text AS ref, user_last_seen AS at, 0::bigint AS unread, NULL::timestamptz AS last_unread_at
		FROM ` + t.Marker + ` WHERE user_id = $1`
}

// markRow is one row of either statement.
type markRow struct {
	kind, ref string
	at        time.Time
	unread    int64
	last      *time.Time
}

func read(ctx context.Context, q string, args ...any) (State, error) {
	rows, err := pgexec.Query(ctx, q, func(r pgexec.Row) (markRow, error) {
		var m markRow
		err := r.Scan(&m.kind, &m.ref, &m.at, &m.unread, &m.last)
		return m, err
	}, args...)
	if err != nil {
		return State{}, err
	}
	s := State{Channels: map[string]Mark{}, Chats: map[string]Mark{}, Threads: map[string]time.Time{}, Snoozed: map[string]time.Time{}, Returned: map[string]time.Time{}}
	for _, m := range rows {
		switch m.kind {
		case "c":
			s.Channels[m.ref] = Mark{At: m.at, Unread: uint64(m.unread), LastUnreadAt: m.last}
		case "m":
			s.Chats[m.ref] = Mark{At: m.at, Unread: uint64(m.unread), LastUnreadAt: m.last}
		case "a":
			s.Activity = m.at
		case "t":
			s.Threads[m.ref] = m.at
		case "s":
			s.Snoozed[m.ref] = m.at
		case "b":
			s.Returned[m.ref] = m.at
		}
	}
	return s, nil
}
