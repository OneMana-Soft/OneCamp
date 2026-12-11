//go:build integration

package business

// Bases end to end (airtable-17): an outsider gets nothing from a private
// base on any of its routes' calls; a move that closes a table is confirmed
// first, and refused while guests read it by link; a snapshot names only
// what its taker edits, and a restore puts back only what its restorer
// manages, the rest counted and never named.

import (
	"context"
	"testing"
	"time"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	guestBusiness "github.com/akashc777/OneCamp/business/Guest"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	tableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	guestModel "github.com/akashc777/OneCamp/models/postgres/Guest"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

type world struct {
	t                    *testing.T
	ctx                  context.Context
	env                  *integration.Env
	owner, member, other tableBusiness.Actor
}

func newWorld(t *testing.T) *world {
	env := integration.SetupEnv(t)
	ctx := context.Background()
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	user := func(name string) tableBusiness.Actor {
		id := uuid.New()
		if _, err := postgresInit.DBConn.SqlDB.ExecContext(ctx, `
			INSERT INTO users (id, email_id, username, display_name, created_at, updated_at)
			VALUES ($1, $2, $3, $4, NOW(), NOW())`, id, name+"-"+id.String()[:8]+"@example.test", name+id.String()[:8], name); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		return tableBusiness.Actor{UserID: id}
	}
	return &world{t: t, ctx: ctx, env: env, owner: user("owner"), member: user("member"), other: user("other")}
}

func (w *world) table(name, visibility string, base uuid.UUID, by tableBusiness.Actor) *tableModel.DataTable {
	w.t.Helper()
	tb, err := tableBusiness.CreateTable(w.ctx, tableBusiness.TableInput{Name: name, Visibility: visibility, BaseID: base}, by)
	if err != nil {
		w.t.Fatalf("make %s: %v", name, err)
	}
	return tb
}

func (w *world) row(tb *tableModel.DataTable, by tableBusiness.Actor, name string) uuid.UUID {
	w.t.Helper()
	fields, err := tableModel.ListFields(w.ctx, tb.Id)
	if err != nil || len(fields) == 0 {
		w.t.Fatalf("%s has no fields: %v", tb.Name, err)
	}
	r, err := tableBusiness.CreateRow(w.ctx, tb.Id, tableBusiness.RowInput{Values: map[string]any{fields[0].Id.String(): name}}, by)
	if err != nil {
		w.t.Fatalf("row in %s: %v", tb.Name, err)
	}
	return r.Id
}

func TestAnOutsiderGetsNothingFromAPrivateBase(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Payroll"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	if b.Visibility != "private" || !b.Mine || !b.CanChange {
		t.Fatalf("a new base is %s, mine %v, changes %v", b.Visibility, b.Mine, b.CanChange)
	}
	tb := w.table("Salaries", tableModel.VisibilityWorkspace, b.Id, w.owner)
	w.row(tb, w.owner, "Ana")
	snap, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "Before review"}, w.owner)
	if err != nil || snap.Tables != 1 {
		t.Fatalf("snapshot: %+v %v", snap, err)
	}

	list, err := List(ctx, w.member)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list {
		if it.Id == b.Id {
			t.Error("a member's list names someone's private base")
		}
	}
	if _, err := Get(ctx, b.Id, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("Get: %v", err)
	}
	name := "Mine now"
	if _, err := Update(ctx, b.Id, Patch{Name: &name}, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("Update: %v", err)
	}
	if err := Delete(ctx, b.Id, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("Delete: %v", err)
	}
	if _, err := Snapshots(ctx, b.Id, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("Snapshots: %v", err)
	}
	if _, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "x"}, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("TakeSnapshot: %v", err)
	}
	if _, err := RestoreSnapshot(ctx, b.Id, snap.Id, RestoreInput{Preview: true}, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("RestoreSnapshot: %v", err)
	}
	// Their own table can't be moved into it, nor the base's table out.
	theirs := w.table("Theirs", tableModel.VisibilityWorkspace, uuid.Nil, w.member)
	if _, err := MoveTable(ctx, theirs.Id, MoveInput{Base: b.Id, Confirm: true}, w.member); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("move into it: %v", err)
	}
	if _, err := MoveTable(ctx, tb.Id, MoveInput{Base: DefaultBase, Confirm: true}, w.member); !tableBusiness.IsForbidden(err) {
		t.Errorf("move its table out: %v", err)
	}
	if _, err := tableBusiness.GetBundle(ctx, tb.Id, w.member); !tableBusiness.IsForbidden(err) {
		t.Errorf("its table's bundle: %v", err)
	}

	// Shown to the workspace at view, the member opens it and its table, but
	// adds nothing and changes nothing.
	ws, view := "workspace", "view"
	if _, err := Update(ctx, b.Id, Patch{Visibility: &ws, Level: &view}, w.owner); err != nil {
		t.Fatal(err)
	}
	home, err := Get(ctx, b.Id, w.member)
	if err != nil || len(home.TableList) != 1 || home.CanAdd || home.CanChange {
		t.Fatalf("shown at view: %+v %v", home, err)
	}
	if _, err := tableBusiness.CreateTable(ctx, tableBusiness.TableInput{Name: "Add", BaseID: b.Id}, w.member); !tableBusiness.IsForbidden(err) {
		t.Errorf("a viewer added a table: %v", err)
	}
	if _, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "x"}, w.member); !tableBusiness.IsForbidden(err) {
		t.Errorf("a viewer took a snapshot: %v", err)
	}
	if got, err := Snapshots(ctx, b.Id, w.member); err != nil || len(got) != 1 {
		t.Errorf("a viewer sees %d snapshots: %v", len(got), err)
	}
	// They don't manage the table, so a restore leaves it and counts it.
	res, err := RestoreSnapshot(ctx, b.Id, snap.Id, RestoreInput{}, w.member)
	if err != nil || len(res.Tables) != 0 || res.Skipped != 1 {
		t.Errorf("a viewer's restore: %+v %v", res, err)
	}
	// Closing it again closes the table to the workspace: it asks first.
	pv := "private"
	if _, err := Update(ctx, b.Id, Patch{Visibility: &pv}, w.owner); err == nil {
		t.Error("closing a base with a workspace table didn't ask first")
	} else if ref, ok := RefusalOf(err); !ok || ref.Loses == nil || !ref.Loses.Workspace {
		t.Errorf("closing asked with %v", err)
	}
	if _, err := Update(ctx, b.Id, Patch{Visibility: &pv, Confirm: true}, w.owner); err != nil {
		t.Fatal(err)
	}
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, tb.Id); ok {
		t.Error("the member still opens the table once its base closed")
	}
}

func TestAMoveThatClosesATableAsksFirstAndGuestLinksStopIt(t *testing.T) {
	t.Setenv("GUEST_ACCESS_ENABLED", "true") // guest links are made only while the workspace lets guests in
	w := newWorld(t)
	ctx := w.ctx
	b, err := Create(ctx, Input{Name: "Private"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	tb := w.table("Roadmap", tableModel.VisibilityWorkspace, uuid.Nil, w.owner)
	if _, err := MoveTable(ctx, tb.Id, MoveInput{Base: b.Id}, w.owner); err == nil {
		t.Fatal("a move closing a table to the workspace didn't ask first")
	} else if ref, ok := RefusalOf(err); !ok || ref.Loses == nil || !ref.Loses.Workspace {
		t.Fatalf("the move asked with %v", err)
	}
	link, err := guestBusiness.CreateResourceGrant(ctx, w.owner.UserID, guestModel.ResourceTable, tb.Id.String(), guestModel.CapabilityView, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MoveTable(ctx, tb.Id, MoveInput{Base: b.Id, Confirm: true}, w.owner); err == nil {
		t.Fatal("a table guests read by link moved into a private base")
	}
	if done := guestBusiness.RevokeGrants(ctx, []uuid.UUID{link.GrantID}); len(done) != 1 {
		t.Fatalf("revoked %v", done)
	}
	moved, err := MoveTable(ctx, tb.Id, MoveInput{Base: b.Id, Confirm: true}, w.owner)
	if err != nil || moved.BaseID != b.Id {
		t.Fatalf("confirmed move: %+v %v", moved, err)
	}
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, tb.Id); ok {
		t.Error("the member opens a table moved into a private base")
	}
	// Closing a base is refused too while guests read one of its tables by
	// link, confirmed or not, and its tables stay open.
	open, err := Create(ctx, Input{Name: "Open", Visibility: "workspace"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	shown := w.table("Shown", tableModel.VisibilityWorkspace, open.Id, w.owner)
	if _, err := guestBusiness.CreateResourceGrant(ctx, w.owner.UserID, guestModel.ResourceTable, shown.Id.String(), guestModel.CapabilityView, 0, true); err != nil {
		t.Fatal(err)
	}
	closed := "private"
	if _, err := Update(ctx, open.Id, Patch{Visibility: &closed, Confirm: true}, w.owner); err == nil {
		t.Error("a base closed while guests read one of its tables by link")
	}
	if ok, _ := tableBusiness.ViewableBy(ctx, w.member, shown.Id); !ok {
		t.Error("a refused close closed the table to the member")
	}
	if err := Delete(ctx, b.Id, w.owner); err == nil {
		t.Error("a base holding a table was deleted")
	}
	if err := Delete(ctx, DefaultBase, tableBusiness.Actor{UserID: uuid.New(), IsAdmin: true}); err == nil {
		t.Error("the Tables base was deleted")
	}
	ws := "private"
	if _, err := Update(ctx, DefaultBase, Patch{Visibility: &ws, Confirm: true}, tableBusiness.Actor{UserID: uuid.New(), IsAdmin: true}); err == nil {
		t.Error("the Tables base was closed")
	}
}

func TestARestorePutsBackOnlyWhatItsRestorerManages(t *testing.T) {
	w := newWorld(t)
	ctx := w.ctx
	ws := "workspace"
	b, err := Create(ctx, Input{Name: "Ops", Visibility: ws}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	mine := w.table("Mine", tableModel.VisibilityWorkspace, b.Id, w.owner)
	theirs := w.table("Theirs", tableModel.VisibilityWorkspace, b.Id, w.member)
	hidden := w.table("Hidden", tableModel.VisibilityPrivate, b.Id, w.other)
	w.row(mine, w.owner, "a")
	w.row(theirs, w.member, "b")
	w.row(hidden, w.other, "c")
	time.Sleep(5 * time.Millisecond)

	// The member takes it: they edit Mine and Theirs (workspace, edit), not
	// Hidden, which they don't open.
	snap, err := TakeSnapshot(ctx, b.Id, SnapshotInput{Name: "Friday"}, w.member)
	if err != nil || snap.Tables != 2 || snap.Skipped != 0 {
		t.Fatalf("snapshot: %+v %v", snap, err)
	}
	time.Sleep(5 * time.Millisecond)
	w.row(mine, w.owner, "after")
	w.row(theirs, w.member, "after")

	// The owner opens Mine and Theirs, both named by it.
	got, err := Snapshots(ctx, b.Id, w.owner)
	if err != nil || len(got) != 1 || got[0].Tables != 2 {
		t.Fatalf("the owner's snapshots: %+v %v", got, err)
	}
	// The other person opens Mine and Theirs (shown to the workspace, in a
	// base shown to it) and manages neither: they see the snapshot, and
	// their restore puts back nothing, both counted, neither named.
	if got, err := Snapshots(ctx, b.Id, w.other); err != nil || len(got) != 1 || got[0].Tables != 2 {
		t.Errorf("a member who opens both tables sees %+v: %v", got, err)
	}
	if res, err := RestoreSnapshot(ctx, b.Id, snap.Id, RestoreInput{}, w.other); err != nil || len(res.Tables) != 0 || res.Skipped != 2 {
		t.Errorf("a member who manages none of its tables restored %+v: %v", res, err)
	}
	if rows, err := tableModel.ListRows(ctx, mine.Id, 10, 0); err != nil || len(rows) != 2 {
		t.Errorf("Mine has %d rows after a restore by someone who doesn't manage it (%v), want 2", len(rows), err)
	}
	// Someone the base doesn't open gets its 404 for the snapshot too.
	priv, err := Create(ctx, Input{Name: "Closed"}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RestoreSnapshot(ctx, priv.Id, snap.Id, RestoreInput{}, w.other); !tableBusiness.IsBaseNotFound(err) {
		t.Errorf("a restore through a base its asker doesn't open: %v", err)
	}
	// The owner manages Mine, not Theirs: one put back, one left and counted.
	res, err := RestoreSnapshot(ctx, b.Id, snap.Id, RestoreInput{}, w.owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tables) != 1 || res.Tables[0].TableID != mine.Id || res.Skipped != 1 {
		t.Fatalf("the owner's restore: %+v", res)
	}
	if r := res.Tables[0].Result; r == nil || r.Removed != 1 {
		t.Errorf("Mine's put back: %+v", r)
	}
	for _, tr := range res.Tables {
		if tr.TableID == theirs.Id || tr.TableID == hidden.Id {
			t.Errorf("the restore named %s", tr.Name)
		}
	}
	rows, err := tableModel.ListRows(ctx, theirs.Id, 10, 0)
	if err != nil || len(rows) != 2 {
		t.Errorf("Theirs, which the owner doesn't manage, has %d rows (%v), want 2 untouched", len(rows), err)
	}
}
