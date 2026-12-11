//go:build integration

package business

// The fixes to CODE-REVIEWER-885's findings (AT17-7), each held by a test:
// a close counts every table it shuts anyone out of and a delete never asks
// for tables its asker can't open (1); a table whose base was deleted comes
// back only where its restorer says (3); a walk over a base past its cap
// says so in words (6); the lists mark can_manage only where their reader
// manages (7); and the one-line mutants MU3-MU7.

import (
	"strings"
	"testing"
	"time"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/google/uuid"
)

// admin is a new admin of the workspace.
func (w *world) admin() tableBusiness.Actor {
	w.t.Helper()
	id := uuid.New()
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(w.ctx, `
		INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
		VALUES ($1, $2, $3, 'Admin', NOW(), NOW())`, id, "admin-"+id.String()[:8]+"@example.test", "admin"+id.String()[:8]); err != nil {
		w.t.Fatalf("seed admin: %v", err)
	}
	return tableBusiness.Actor{UserID: id, IsAdmin: true}
}

// searchAsks is how many search writes were asked for table.
func (w *world) searchAsks(table uuid.UUID) int {
	w.t.Helper()
	var n int
	if err := postgresInit.DBConn.SqlDB.QueryRowContext(w.ctx, `SELECT count(*) FROM outbox WHERE topic = 'tables.search' AND key = $1`,
		"table:"+table.String()).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func refusalWords(t *testing.T, err error) *Refusal {
	t.Helper()
	ref, ok := RefusalOf(err)
	if !ok {
		t.Fatalf("not refused in words: %v", err)
	}
	return ref
}

func TestAClosesWordsCountEveryTableItShutsAnyoneOutOf(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	ws, pv := "workspace", "private"
	b, err := Create(ctx, Input{Name: "Team", Visibility: ws}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	w.table("Diary", tableModel.VisibilityPrivate, b.Id, w.member)
	roster := w.table("Roster", tableModel.VisibilityWorkspace, b.Id, w.member)
	w.table("Own", tableModel.VisibilityPrivate, b.Id, w.owner)

	_, err = Update(ctx, b.Id, Patch{Visibility: &pv}, w.owner)
	ref := refusalWords(t, err)
	if l := ref.Loses; l == nil || !l.Workspace || !l.Maker || l.Tables != 2 || l.Makers != 1 {
		t.Errorf("the close's loss: %+v", ref.Loses)
	}
	for _, want := range []string{"1 table to everyone in the workspace", "1 private table of 1 member"} {
		if !strings.Contains(ref.Words, want) {
			t.Errorf("the close says %q, without %q", ref.Words, want)
		}
	}
	if strings.Contains(ref.Words, "Diary") || strings.Contains(ref.Words, "Roster") {
		t.Errorf("the close names a table: %q", ref.Words)
	}

	asked := w.searchAsks(roster.Id)
	it, err := Update(ctx, b.Id, Patch{Visibility: &pv, Confirm: true}, w.owner)
	if err != nil || it.WasVisibility != ws || it.Visibility != pv {
		t.Fatalf("the confirmed close: %+v %v", it, err)
	}
	// MU6: the close tells search (and open pages) who opens its tables now.
	got := w.searchAsks(roster.Id)
	for i := 0; i < 20 && got == asked; i++ {
		time.Sleep(100 * time.Millisecond)
		got = w.searchAsks(roster.Id)
	}
	if got != asked+1 {
		t.Errorf("the close asked search to write Roster %d times, want 1", got-asked)
	}

	// The owner opens Roster and Own, not Diary: the delete counts Diary,
	// never asks them to move it, and says how it can leave.
	err = Delete(ctx, b.Id, w.owner)
	ref = refusalWords(t, err)
	if !strings.HasPrefix(ref.Words, "This base holds 1 table you can't open: show the base to the workspace again") {
		t.Errorf("the delete says %q", ref.Words)
	}
	// An admin opens all three: theirs is the plain words.
	if err := Delete(ctx, b.Id, w.admin()); err == nil || err.Error() != errDeleteTables.Error() {
		t.Errorf("an admin's delete says %v", err)
	}
}

// MU7: a move that shuts the table's maker out asks first, though nobody
// else loses it.
func TestAMoveThatShutsOutOnlyItsMakerAsksFirst(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	admin := w.admin()
	mine, err := Create(ctx, Input{Name: "Admin's"}, admin)
	if err != nil {
		t.Fatal(err)
	}
	notes := w.table("Notes", tableModel.VisibilityPrivate, DefaultBase, w.member)
	_, err = MoveTable(ctx, notes.Id, MoveInput{Base: mine.Id}, admin)
	if ref := refusalWords(t, err); ref.Loses == nil || !ref.Loses.Maker || ref.Loses.Workspace {
		t.Fatalf("the move's loss: %+v", ref.Loses)
	}
	moved, err := MoveTable(ctx, notes.Id, MoveInput{Base: mine.Id, Confirm: true}, admin)
	if err != nil || moved.BaseID != mine.Id || moved.From != DefaultBase || !moved.Loses.Maker {
		t.Fatalf("the confirmed move: %+v %v", moved, err)
	}
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, notes.Id); ok {
		t.Error("the maker still opens a table moved into an admin's private base")
	}
}

func TestATableWhoseBaseWasDeletedComesBackOnlyWhereItsRestorerSays(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Scratch"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	draft := w.table("Draft", tableModel.VisibilityWorkspace, b.Id, w.owner)
	if err := tableBusiness.DeleteTable(ctx, draft.Id, w.owner); err != nil {
		t.Fatal(err)
	}
	if err := Delete(ctx, b.Id, w.owner); err != nil {
		t.Fatal(err)
	}
	// Its words are the answer's (controllers/RowLedger holds the 409 body).
	if _, err := tableBusiness.RestoreTable(ctx, draft.Id, w.owner); !tableBusiness.IsBaseDeleted(err) {
		t.Fatalf("a restore into a deleted base: %v", err)
	}
	trash, err := tableBusiness.TablesTrash(ctx, w.owner)
	if err != nil || len(trash) != 1 || trash[0].Table.Id != draft.Id {
		t.Fatalf("the owner's trash after the refusal: %+v %v", trash, err)
	}
	// Somewhere they may not add: a base they don't open, one they view.
	theirs, err := Create(ctx, Input{Name: "Theirs"}, w.member)
	if err != nil {
		t.Fatal(err)
	}
	viewOnly, err := Create(ctx, Input{Name: "Read", Visibility: "workspace", Level: "view"}, w.member)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tableBusiness.RestoreTableInto(ctx, draft.Id, theirs.Id, w.owner); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("a restore into a base its restorer doesn't open: %v", err)
	}
	if _, err := tableBusiness.RestoreTableInto(ctx, draft.Id, viewOnly.Id, w.owner); !tableBusiness.IsForbidden(err) {
		t.Errorf("a restore into a base its restorer only views: %v", err)
	}
	home, err := Create(ctx, Input{Name: "Home"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	back, err := tableBusiness.RestoreTableInto(ctx, draft.Id, home.Id, w.owner)
	if err != nil || back.BaseID != home.Id || back.DeletedAt != nil || !back.BaseClosed || back.BaseOwner != w.owner.UserID {
		t.Fatalf("a restore into the owner's base: %+v %v", back, err)
	}
	got, err := Get(ctx, home.Id, w.owner)
	if err != nil || len(got.TableList) != 1 || got.TableList[0].Id != draft.Id {
		t.Errorf("the base it came back into lists %+v (%v)", got, err)
	}
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, draft.Id); ok {
		t.Error("a table restored into a private base opens to a member")
	}
}

// MU3: a snapshot names a version only of the tables its taker edits; one
// they only view is counted, never named.
func TestASnapshotNamesOnlyTheTablesItsTakerEdits(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Ops", Visibility: "workspace"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	ledger := w.table("Ledger", tableModel.VisibilityWorkspace, b.Id, w.owner)
	if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `UPDATE data_tables SET general_level = 'view' WHERE id = $1`, ledger.Id); err != nil {
		t.Fatal(err)
	}
	mine := w.table("Mine", tableModel.VisibilityWorkspace, b.Id, w.member)
	snap, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "Friday"}, w.member)
	if err != nil || snap.Tables != 1 || snap.Skipped != 1 {
		t.Fatalf("the member's snapshot: %+v %v", snap, err)
	}
	versions, err := tableModel.SnapshotVersions(ctx, snap.Id, 10)
	if err != nil || len(versions) != 1 || versions[0].TableId != mine.Id {
		t.Errorf("the snapshot names %+v (%v), want Mine only", versions, err)
	}
}

// MU4: a preview counts what a restore would change, and changes nothing.
func TestARestoresPreviewWritesNothing(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Ops"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	tb := w.table("Mine", tableModel.VisibilityWorkspace, b.Id, w.owner)
	w.row(tb, w.owner, "a")
	time.Sleep(5 * time.Millisecond)
	snap, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "Before"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	w.row(tb, w.owner, "after")
	res, err := RestoreSnapshot(ctx, b.Id, snap.Id, RestoreInput{Preview: true}, w.owner)
	if err != nil || !res.Preview || len(res.Tables) != 1 || res.Tables[0].Result == nil || res.Tables[0].Result.Removed != 1 {
		t.Fatalf("the preview: %+v %v", res, err)
	}
	if rows, err := tableModel.ListRows(ctx, tb.Id, 10, 0); err != nil || len(rows) != 2 {
		t.Errorf("after a preview the table has %d rows (%v), want both still", len(rows), err)
	}
}

// MU5: a snapshot is listed to a reader only through the tables they open:
// one that named only a table they can't open is not there for them.
func TestASnapshotOfTablesAReaderCantOpenIsNotListedToThem(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Ops", Visibility: "workspace"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	w.table("Secret", tableModel.VisibilityPrivate, b.Id, w.owner)
	if _, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "Mine"}, w.owner); err != nil {
		t.Fatal(err)
	}
	if got, err := Snapshots(ctx, b.Id, w.owner); err != nil || len(got) != 1 {
		t.Fatalf("the owner's snapshots: %+v %v", got, err)
	}
	if got, err := Snapshots(ctx, b.Id, w.member); err != nil || len(got) != 0 {
		t.Errorf("a member who opens none of its tables is listed %+v (%v)", got, err)
	}
}

// Item 7: the tables list and a base's home mark can_manage on exactly the
// tables their reader manages (its maker, an admin), never on one they only
// open, so the web offers Move only where the server lets it.
func TestListsMarkOnlyTheTablesTheirReaderManages(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Team", Visibility: "workspace"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	roster := w.table("Roster", tableModel.VisibilityWorkspace, b.Id, w.owner)
	notes := w.table("Notes", tableModel.VisibilityWorkspace, b.Id, w.member)
	for _, c := range []struct {
		who  string
		as   tableBusiness.Actor
		want map[uuid.UUID]bool
	}{
		{"the owner", w.owner, map[uuid.UUID]bool{roster.Id: true, notes.Id: false}},
		{"the member", w.member, map[uuid.UUID]bool{roster.Id: false, notes.Id: true}},
		{"another member", w.other, map[uuid.UUID]bool{roster.Id: false, notes.Id: false}},
		{"an admin", w.admin(), map[uuid.UUID]bool{roster.Id: true, notes.Id: true}},
	} {
		listed, err := tableBusiness.ListTables(ctx, c.as)
		if err != nil {
			t.Fatalf("%s's list: %v", c.who, err)
		}
		home, err := Get(ctx, b.Id, c.as)
		if err != nil {
			t.Fatalf("%s's home: %v", c.who, err)
		}
		for where, tables := range map[string][]*tableModel.DataTable{"list": listed, "home": home.TableList} {
			seen := 0
			for _, tb := range tables {
				want, ours := c.want[tb.Id]
				if !ours {
					continue
				}
				seen++
				if tb.CanManage != want {
					t.Errorf("%s's %s marks %s can_manage %v, want %v", c.who, where, tb.Name, tb.CanManage, want)
				}
			}
			if seen != len(c.want) {
				t.Errorf("%s's %s holds %d of the base's 2 tables", c.who, where, seen)
			}
		}
	}
}
