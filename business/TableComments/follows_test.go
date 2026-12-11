package business

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	followBusiness "github.com/akashc777/OneCamp/business/Follow"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	threadBusiness "github.com/akashc777/OneCamp/business/Thread"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// Following a row (gsheets-collab-02 B11): anyone who may open a row may
// follow it, and with no choice made hears what a row has always told them
// (an @mention, and their own threads), so the default is "none". Someone
// who can't open it, a row in the trash, and an id the server wouldn't write
// can't be followed, and all say so alike. It is the rule Follow asks for a
// row: Follow itself knows no row.
//
// Someone who can't open the row is answered as the Access Resolver answers a
// member on a private table's row (business/DataTable rowKind, through
// Rules.Resolve; TestARowIsDecidedByItsOwnTable): a decision of none, with no
// error. ErrNotFound is only for a row that isn't there.
func TestARowIsFollowedByWhoeverMayOpenIt(t *testing.T) {
	old := followDecide
	t.Cleanup(func() { followDecide = old })
	missing := uuid.NewString()
	followDecide = func(_ context.Context, who accessBusiness.Subject, res accessBusiness.Resource) (accessBusiness.Decision, error) {
		if res.Kind != Kind {
			t.Errorf("a row's follow decided %q", res.Kind)
		}
		switch {
		case res.UUID == missing:
			return accessBusiness.Decision{}, accessBusiness.ErrNotFound
		case who.UserUUID == maya:
			return accessBusiness.Decision{Level: accessBusiness.LevelView}, nil
		case who.UserUUID == bo:
			return accessBusiness.Decision{Level: accessBusiness.LevelEdit, Deleted: true}, nil
		}
		return accessBusiness.Decision{Level: accessBusiness.LevelNone, Was: accessBusiness.LevelNone, Unlocked: accessBusiness.LevelNone}, nil
	}
	ctx := context.Background()
	if mode, err := followRow(ctx, accessBusiness.Subject{UserUUID: maya}, row); err != nil || mode != followBusiness.ModeNone {
		t.Errorf("a viewer's follow of a row: %q, %v; want none by default", mode, err)
	}
	// Checked first, and fatal: past it Follow would write the follow.
	if _, err := followRow(ctx, accessBusiness.Subject{UserUUID: sam}, row); !errors.Is(err, followBusiness.ErrNotFound) {
		t.Fatalf("a member who can't open the private table's row (none, no error): %v, want followBusiness.ErrNotFound", err)
	}
	for _, c := range []struct{ who, id, why string }{
		{bo, row, "a row in the trash"},
		{maya, missing, "a row that isn't there"},
		{maya, strings.ToUpper(row), "an id the server wouldn't write"},
	} {
		if _, err := followRow(ctx, accessBusiness.Subject{UserUUID: c.who}, c.id); !errors.Is(err, followBusiness.ErrNotFound) {
			t.Errorf("%s: %v, want followBusiness.ErrNotFound", c.why, err)
		}
	}
	// PUT and GET /follows answer 404 alike (controllers/Follow), and the
	// choice is refused before anything is stored: Set writes only after
	// the row's rule says yes.
	if _, err := followBusiness.Get(ctx, accessBusiness.Subject{UserUUID: sam}, Kind, row); !errors.Is(err, followBusiness.ErrNotFound) {
		t.Errorf("Follow doesn't ask a row's own rule: %v", err)
	}
	if _, err := followBusiness.Set(ctx, accessBusiness.Subject{UserUUID: sam}, Kind, row, followBusiness.ModeAll); !errors.Is(err, followBusiness.ErrNotFound) {
		t.Errorf("a member who can't open the row chose to follow it: %v, want followBusiness.ErrNotFound", err)
	}
}

// changeSet is Maya's change to the rows named, a cell on each.
func changeSet(kind rowLedger.ChangeKind, rows ...string) *rowLedger.ChangeSet {
	cs := &rowLedger.ChangeSet{ID: uuid.New(), Table: table, Kind: kind, At: time.Now(), Rows: len(rows),
		By: rowLedger.By{Who: tableAccess.Who{User: uuid.MustParse(maya)}}}
	for _, r := range rows {
		cs.Changes = append(cs.Changes, rowLedger.Change{Row: uuid.MustParse(r), Field: "status"})
	}
	return cs
}

const row2 = "7a7a7a7a-7777-4777-8777-77777777777b"

// A change to followed rows tells each of their followers once, however many
// of their rows it changed (a paste, an autofill, an import is one notice),
// and never the person who made it, nor a follower who can't open the row
// now. The follows, who may open the rows and the rows' names are each read
// once for the whole change set, however many rows and followers.
func TestARowsFollowersHearOfAChangeOnce(t *testing.T) {
	w := &notifyWorld{levels: map[string]accessBusiness.Level{maya: accessBusiness.LevelEdit, bo: accessBusiness.LevelView, gone: accessBusiness.LevelEdit}}
	w.install(t)
	reads := countReads(t)
	w.follows = map[string][]string{row: {maya, bo, sam, gone}, row2: {bo}}
	other := uuid.NewString()
	tellFollowers(context.Background(), changeSet(rowLedger.ChangePaste, row, row, row2, other))
	got := w.of(KindChanged)
	var heard []string
	for _, x := range got {
		heard = append(heard, recipients(x)...)
	}
	if strings.Join(heard, ",") != bo+":follow" {
		t.Fatalf("the paste told %v, want Bo once (Maya made it, Sam can't open it, Gil is gone)", heard)
	}
	n := got[0].n
	if n.ResourceKind != Kind || n.Title != "Maya changed 2 rows you follow in Deals" || n.Path != "/app/tables/"+table.String() {
		t.Errorf("Bo's notice reads %q, of %s, opening %s", n.Title, n.ResourceKind, n.Path)
	}
	if !strings.Contains(n.DedupKey, "|") || n.Data["table_id"] != table.String() {
		t.Errorf("the notice's key %q and data %v", n.DedupKey, n.Data)
	}
	if w.followReads != 1 || reads.titles != 1 || reads.readers != 1 {
		t.Errorf("the change set read the follows %d times, the names %d and the readers %d; want once each", w.followReads, reads.titles, reads.readers)
	}

	// One row changed: its follower hears which, and opens it.
	w.told, w.followReads = nil, 0
	tellFollowers(context.Background(), changeSet(rowLedger.ChangeEdit, row2))
	if got := w.of(KindChanged); len(got) != 1 || got[0].n.Title != "Maya changed Acme in Deals" ||
		got[0].n.Path != "/app/tables/"+table.String()+"?row="+row2 || got[0].n.ResourceUUID != row2 {
		t.Errorf("an edit of one followed row told %+v", w.told)
	}
	// What happened to the row is said as it happened.
	for kind, verb := range map[rowLedger.ChangeKind]string{rowLedger.ChangeDelete: "deleted", rowLedger.ChangeRestore: "brought back", rowLedger.ChangeCreate: "added"} {
		w.told = nil
		tellFollowers(context.Background(), changeSet(kind, row2))
		if got := w.of(KindChanged); len(got) != 1 || got[0].n.Title != "Maya "+verb+" Acme in Deals" {
			t.Errorf("a %s told %+v", kind, w.told)
		}
	}
}

// reads counts the reads tellFollowers makes past the follows.
type reads struct{ titles, readers int }

func countReads(t *testing.T) *reads {
	t.Helper()
	r := &reads{}
	titles, readers := notifyTitles, notifyReaders
	notifyTitles = func(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]dataTableBusiness.RowTitle, error) {
		r.titles++
		return titles(ctx, ids)
	}
	notifyReaders = func(ctx context.Context, people map[string][]string) (map[string]map[string]bool, error) {
		r.readers++
		return readers(ctx, people)
	}
	return r
}

// A change to rows nobody follows costs one read of the follows and tells
// nobody, however many rows it changed; a change to columns alone reads
// nothing.
func TestAChangeNobodyFollowsCostsOneRead(t *testing.T) {
	w := &notifyWorld{levels: map[string]accessBusiness.Level{bo: accessBusiness.LevelView}}
	w.install(t)
	reads := countReads(t)
	ids := make([]string, 500)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	tellFollowers(context.Background(), changeSet(rowLedger.ChangePaste, ids...))
	if w.followReads != 1 || reads.titles != 0 || reads.readers != 0 || len(w.told) != 0 {
		t.Errorf("500 unfollowed rows read the follows %d times, the names %d, the readers %d, and told %d",
			w.followReads, reads.titles, reads.readers, len(w.told))
	}
	w.followReads = 0
	cs := changeSet(rowLedger.ChangeField)
	cs.Changes = []rowLedger.Change{{Field: rowLedger.FieldColumn}}
	tellFollowers(context.Background(), cs)
	if w.followReads != 0 {
		t.Errorf("a column's change read the follows %d times", w.followReads)
	}
}

// A change set is ONE notice and one tell, outside any loop, whoever follows
// its rows (gsheets-collab-02 C4): when every follower follows the same rows
// of it, the notice names them, and only people who may open them hear it;
// when their rows differ, it names the table alone (no row's title, no count
// of anyone else's rows) and opens the table, about a row each of them may
// open; a follower who may open none of the rows hears nothing.
func TestAChangeSetIsOneNoticeWhoeverFollowsIt(t *testing.T) {
	ivy := "55555555-5555-4555-8555-555555555555"
	w := &notifyWorld{levels: map[string]accessBusiness.Level{bo: accessBusiness.LevelView, ivy: accessBusiness.LevelEdit}}
	w.install(t)

	// The same rows: named, to both (recipients sorts them by id).
	w.follows = map[string][]string{row2: {ivy, bo}}
	tellFollowers(context.Background(), changeSet(rowLedger.ChangeEdit, row2))
	if len(w.told) != 1 || strings.Join(recipients(w.told[0]), ",") != bo+":follow,"+ivy+":follow" ||
		w.told[0].n.Title != "Maya changed Acme in Deals" || w.told[0].n.Path != "/app/tables/"+table.String()+"?row="+row2 {
		t.Fatalf("one row two people follow told %+v", w.told)
	}

	// Different rows: one notice naming the table alone, to both.
	w.told = nil
	w.follows = map[string][]string{row: {bo}, row2: {ivy, bo}}
	tellFollowers(context.Background(), changeSet(rowLedger.ChangePaste, row, row2))
	if len(w.told) != 1 {
		t.Fatalf("followers of different rows were told %d times, want once", len(w.told))
	}
	n := w.told[0].n
	if got := strings.Join(recipients(w.told[0]), ","); got != bo+":follow,"+ivy+":follow" {
		t.Errorf("the notice went to %s", got)
	}
	if n.Title != "Maya changed rows you follow in Deals" || n.ResourceTitle != "Deals" || n.Path != "/app/tables/"+table.String() {
		t.Errorf("the notice of different rows reads %q (%q), opening %s", n.Title, n.ResourceTitle, n.Path)
	}
	if _, counted := n.Data["rows"]; counted || n.ResourceUUID != row2 || n.Push == nil || n.Push.Thread != "" {
		t.Errorf("the notice of different rows carries %v, is about %s, pushes %+v; want no count, the row both may open, the table", n.Data, n.ResourceUUID, n.Push)
	}

	// Nobody who may open a changed row: nothing.
	w.told = nil
	w.follows = map[string][]string{row: {sam}}
	tellFollowers(context.Background(), changeSet(rowLedger.ChangeEdit, row))
	if len(w.told) != 0 {
		t.Errorf("a follower who can't open the row was told %+v", w.told)
	}
}

// The reads a change set costs are fixed: one with nobody following its rows
// (TestAChangeNobodyFollowsCostsOneRead), and with followers the same for one
// row and fifty, one follower and twenty, each of them following other rows.
func TestAChangeSetsReadsAreFixedWhateverItsFollowers(t *testing.T) {
	type cost struct{ follows, readers, titles, people, tells int }
	measure := func(rows, followers int) cost {
		w := &notifyWorld{levels: map[string]accessBusiness.Level{}}
		w.install(t)
		r := countReads(t)
		people, oldPeople := 0, notifyPeople
		t.Cleanup(func() { notifyPeople = oldPeople })
		notifyPeople = func(ctx context.Context, ids []string) (map[string]*dgraphStruct.DgraphUser, error) {
			people++
			return oldPeople(ctx, ids)
		}
		ids := make([]string, rows)
		w.follows = map[string][]string{}
		for i := range ids {
			ids[i] = uuid.NewString()
		}
		for f := 0; f < followers; f++ {
			id := uuid.NewString()
			w.levels[id] = accessBusiness.LevelView
			w.follows[ids[f%rows]] = append(w.follows[ids[f%rows]], id)
		}
		tellFollowers(context.Background(), changeSet(rowLedger.ChangePaste, ids...))
		return cost{w.followReads, r.readers, r.titles, people, len(w.told)}
	}
	want := cost{follows: 1, readers: 1, titles: 1, people: 1, tells: 1}
	if one := measure(1, 1); one != want {
		t.Fatalf("one row one follower cost %+v, want %+v", one, want)
	}
	for _, c := range []struct{ rows, followers int }{{50, 1}, {1, 20}, {50, 20}} {
		if got := measure(c.rows, c.followers); got != want {
			t.Errorf("%d rows, %d followers cost %+v, want %+v as for one", c.rows, c.followers, got, want)
		}
	}
}

// Followers are told after the write has committed and off its path: the
// ledger's observer takes no part in the transaction, and hands the work on
// at once, so a write never waits on its followers or fails for them.
func TestRowFollowersAreToldOffTheWritePath(t *testing.T) {
	var ob *rowLedger.Observer
	for _, o := range rowLedger.Observers.All() {
		if o.Name == "tables.row_follows" {
			o := o
			ob = &o
		}
	}
	if ob == nil || ob.Committing != nil || ob.Committed == nil {
		t.Fatalf("the row follows' observer: %+v, want one told after the commit alone", ob)
	}
	w := &notifyWorld{}
	w.install(t)
	reading, release := make(chan struct{}), make(chan struct{})
	followersOf = func(context.Context, string, []string, string) (map[string][]string, error) {
		close(reading)
		<-release
		return nil, nil
	}
	done := make(chan struct{})
	go func() { ob.Committed(context.Background(), changeSet(rowLedger.ChangeEdit, row)); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the write waited on its followers")
	}
	select {
	case <-reading:
	case <-time.After(2 * time.Second):
		t.Fatal("the followers were never read")
	}
	close(release)
}

// A row's followers hear of every new comment on it, and of every reply, as
// someone in the thread does: never the writer, nor a follower who can't open
// the row.
func TestARowsFollowersHearOfItsComments(t *testing.T) {
	w := &notifyWorld{levels: map[string]accessBusiness.Level{maya: accessBusiness.LevelEdit, bo: accessBusiness.LevelView}}
	w.install(t)
	w.body = "<p>Signed today</p>"
	w.follows = map[string][]string{row: {maya, bo, sam}}
	notify(context.Background(), resourceEventBusiness.Event{
		Kind: threadBusiness.ThreadCreated, ResourceKind: Kind, ResourceUUID: row, At: time.Now(),
		Actor: resourceEventBusiness.Actor{UserUUID: maya}, Subjects: []string{maya},
		Data: map[string]string{"thread_id": "t1", "comment_id": c1},
	})
	got := w.of(KindCommented)
	if len(got) != 1 || strings.Join(recipients(got[0]), ",") != bo+":follow" {
		t.Fatalf("a new comment told the followers %+v", w.told)
	}
	if got[0].n.Title != "Maya commented on Acme in Deals" || got[0].n.DedupKey != "comment|"+c1 || got[0].n.Body != "Signed today" {
		t.Errorf("the follower's notice reads %+v", got[0].n)
	}
	w.told = nil
	notify(context.Background(), resourceEventBusiness.Event{
		Kind: threadBusiness.ThreadReplied, ResourceKind: Kind, ResourceUUID: row, At: time.Now(),
		Actor: resourceEventBusiness.Actor{UserUUID: bo}, Subjects: []string{bo},
		Data: map[string]string{"thread_id": "t1", "comment_id": c2},
	})
	replies := w.of(string(threadBusiness.ThreadReplied))
	if len(replies) != 1 || strings.Join(recipients(replies[0]), ",") != maya+":follow" {
		t.Errorf("a reply told the followers %+v", w.told)
	}
}
