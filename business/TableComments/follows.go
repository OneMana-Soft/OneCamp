package business

// Following a row (gsheets-collab-02, B11): anyone who may open a row may
// follow all of it, through Follow's one store and routes (business/Follow,
// /follows with resource_kind "table_row"), and then hears of every change to
// it and every comment on it:
//
//   - a change (an edit, a paste, an autofill, an import, an AI fill, an undo,
//     a row added, deleted or brought back) is told by the row ledger's
//     observer after the write has committed, off the write's path: one
//     notice a change set, to each follower once, however many of their rows
//     it changed, and never to the person who made it;
//   - a comment or a reply on the row is told by notify.go, with the thread's
//     people (tellComment).
//
// Nobody is told what they can't open now: the followers are decided at the
// change, as a mention is (RowReadersOfMany), and a deleted row by what they
// could open before it went to the trash. A change set costs the same however
// many rows and followers it has: four reads (the follows, who may open the
// rows, the rows' names, who made it) and one Tell (one read of who is active,
// one write of the notices); one read when nobody follows its rows.

import (
	"context"
	"errors"
	"slices"
	"strconv"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	followBusiness "github.com/akashc777/OneCamp/business/Follow"
	notificationBusiness "github.com/akashc777/OneCamp/business/Notification"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	"github.com/akashc777/OneCamp/helpers"
	firebaseInit "github.com/akashc777/OneCamp/initializers/firebaseInit"
	followModels "github.com/akashc777/OneCamp/models/postgres/Follow"
	"github.com/google/uuid"
)

// The notices a row's followers get. Never renamed once shipped: the inbox
// words each (the web app's lib/activity/notice.ts).
const (
	// KindChanged is a change to rows someone follows.
	KindChanged = "table_row.changed"
	// KindCommented is a new comment on a row someone follows.
	KindCommented = "table_row.commented"
)

func init() {
	followBusiness.RegisterKind(Kind, followRow)
	rowLedger.Observers.Register(rowLedger.Observer{Name: "tables.row_follows", Committed: followersCommitted})
}

// Seams for tests: the row's rule, the follows, and who could open a row
// before it went to the trash.
var (
	followDecide = func(ctx context.Context, who accessBusiness.Subject, res accessBusiness.Resource) (accessBusiness.Decision, error) {
		return accessBusiness.Rules.Resolve(ctx, who, res)
	}
	followersOf       = followModels.FollowersOfMany
	notifyReadersWere = dataTableBusiness.RowReadersOfManyAsWere
)

// followRow is Follow's rule for a row: whoever may open it may follow it,
// and with no choice made hears what a row has always told them (an
// @mention, and their own threads), which is "none". A row in the trash, one
// they can't open, and an id the server wouldn't write can't be followed.
func followRow(ctx context.Context, who accessBusiness.Subject, rowID string) (string, error) {
	if !canonical(rowID) {
		return "", followBusiness.ErrNotFound
	}
	d, err := followDecide(ctx, who, accessBusiness.Resource{Kind: Kind, UUID: rowID})
	switch {
	case errors.Is(err, accessBusiness.ErrNotFound):
		return "", followBusiness.ErrNotFound
	case err != nil:
		return "", err
	case d.Deleted || d.Level < accessBusiness.LevelView:
		return "", followBusiness.ErrNotFound
	}
	return followBusiness.ModeNone, nil
}

// followersCommitted is the ledger's observer: it hands the change set on at
// once, so the write never waits on its followers, nor fails for them.
func followersCommitted(ctx context.Context, cs *rowLedger.ChangeSet) {
	ctx = context.WithoutCancel(ctx)
	helpers.GoSafeNamed("tables.row_follows", func() { tellFollowers(ctx, cs) })
}

// tellFollowers tells each follower of the rows cs changed, once.
func tellFollowers(ctx context.Context, cs *rowLedger.ChangeSet) {
	rows := changedRows(cs)
	if len(rows) == 0 {
		return
	}
	follows, err := followersOf(ctx, Kind, rows, followBusiness.ModeAll)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/TableComments: the followers of change set %s couldn't be read, so nobody was told: %+v", cs.ID, err)
		return
	}
	if len(follows) == 0 {
		return
	}
	actor := cs.By.User.String()
	people := map[string][]string{}
	for row, ids := range follows {
		for _, id := range ids {
			if id != actor {
				people[row] = append(people[row], id)
			}
		}
	}
	if len(people) == 0 {
		return
	}
	readersOf := notifyReaders
	if cs.Kind == rowLedger.ChangeDelete {
		readersOf = notifyReadersWere
	}
	can, err := readersOf(ctx, people)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/TableComments: who may open the rows of change set %s couldn't be read, so nobody was told: %+v", cs.ID, err)
		return
	}
	// Each follower's rows, in the order cs changed them.
	theirs := map[string][]string{}
	var order []string
	for _, row := range rows {
		for _, id := range people[row] {
			if can[row][id] {
				if theirs[id] == nil {
					order = append(order, id)
				}
				theirs[id] = append(theirs[id], row)
			}
		}
	}
	if len(order) == 0 {
		return
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if len(people[row]) > 0 {
			ids = append(ids, uuid.MustParse(row))
		}
	}
	titles, err := notifyTitles(ctx, ids)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/TableComments: the rows of change set %s couldn't be named, so nobody was told: %+v", cs.ID, err)
		return
	}
	agent := ""
	if cs.By.Agent != uuid.Nil {
		agent = cs.By.Agent.String()
	}
	c := castOf(ctx, resourceEventBusiness.Event{Kind: resourceEventBusiness.TableRowsChanged, Actor: resourceEventBusiness.Actor{UserUUID: actor, AgentUUID: agent}})
	// One notice for the change set and one Tell, so its cost is the same
	// for one follower or many (one read of who is active, one write): it
	// names the rows when every follower follows the same ones, and the table
	// alone when their rows differ, about a row each of them may open where
	// there is one (the inbox titles a notice by its row, for its reader).
	to := make([]notificationBusiness.NoticeRecipient, 0, len(order))
	same := true
	for _, id := range order {
		to = append(to, notificationBusiness.NoticeRecipient{UserUUID: id, Reason: "follow"})
		same = same && slices.Equal(theirs[id], theirs[order[0]])
	}
	about := theirs[order[0]][0]
	named := theirs[order[0]]
	if !same {
		named = nil
		about = openToAll(rows, order, can, about)
	}
	if n, ok := changedNotice(cs, named, about, titles, c); ok {
		tell(ctx, n, to)
	}
}

// openToAll is the first of rows every one of people may open, or fallback
// when there is none. Pure.
func openToAll(rows, people []string, can map[string]map[string]bool, fallback string) string {
	for _, row := range rows {
		all := true
		for _, id := range people {
			all = all && can[row][id]
		}
		if all {
			return row
		}
	}
	return fallback
}

// changedRows is the rows cs changed, each once, in order; a column's change
// changes no row. Pure.
func changedRows(cs *rowLedger.ChangeSet) []string {
	seen := map[uuid.UUID]bool{}
	var out []string
	for _, ch := range cs.Changes {
		if ch.Row == uuid.Nil || ch.Field == rowLedger.FieldColumn || seen[ch.Row] {
			continue
		}
		seen[ch.Row] = true
		out = append(out, ch.Row.String())
	}
	return out
}

// changedNotice is the followers' one notice of cs. rows is the rows of
// theirs it changed when they all follow the same ones: the row named when
// it's one ("Maya changed Acme in Deals"), a count when it's more ("Maya
// changed 3 rows you follow in Deals"). With no rows (their rows differ) it
// names the table alone, never a row's title or a count of someone else's
// rows, and opens the table ("Maya changed rows you follow in Deals"). about
// is the row it is about. Pure but for the names read before.
func changedNotice(cs *rowLedger.ChangeSet, rows []string, about string, titles map[uuid.UUID]dataTableBusiness.RowTitle, c cast) (notificationBusiness.Notice, bool) {
	first, ok := titles[uuid.MustParse(about)]
	if !ok {
		return notificationBusiness.Notice{}, false
	}
	table := first.Table.String()
	n := notificationBusiness.Notice{
		Kind:         KindChanged,
		ResourceKind: Kind,
		ResourceUUID: about,
		Actor:        c.actor,
		Agent:        c.agent,
		// One inbox item a change set for each follower.
		DedupKey: KindChanged + "|" + cs.ID.String(),
		Data:     map[string]string{"table_id": table, "change_set_id": cs.ID.String(), "change": string(cs.Kind)},
		Push:     &notificationBusiness.Push{Type: firebaseInit.FIREBASE_PUSH_DATA_TYPE_TABLE_ROW, ID: table},
	}
	if len(rows) == 0 {
		n.ResourceTitle = first.TableName
		n.Title = c.who() + " " + changeVerb(cs.Kind) + " rows you follow in " + first.TableName
		n.Path = "/app/tables/" + table
		return n, true
	}
	n.Data["rows"] = strconv.Itoa(len(rows))
	n.Push.Thread = rows[0]
	if len(rows) == 1 {
		n.ResourceTitle = place(first)
		n.Title = c.who() + " " + changeVerb(cs.Kind) + " " + place(first)
		n.Path = path(first, rows[0], "")
		return n, true
	}
	n.ResourceTitle = first.TableName
	n.Title = c.who() + " " + changeVerb(cs.Kind) + " " + strconv.Itoa(len(rows)) + " rows you follow in " + first.TableName
	n.Path = "/app/tables/" + table
	return n, true
}

// changeVerb is what a change did to a row, as a notice says it. Pure.
func changeVerb(k rowLedger.ChangeKind) string {
	switch k {
	case rowLedger.ChangeCreate:
		return "added"
	case rowLedger.ChangeDelete:
		return "deleted"
	case rowLedger.ChangeRestore, rowLedger.ChangePutBack:
		return "brought back"
	case rowLedger.ChangeMove:
		return "moved"
	}
	return "changed"
}
