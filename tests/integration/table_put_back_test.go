//go:build integration

package integration_test

// Putting back from the row ledger (RLR1; plan release-1011/logs/tables-198/
// rlr245/PLAN.md): a row or a cell back to a point in its history, a table
// back to a time, each a NEW change set that keeps the history after it.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	v1api "github.com/akashc777/OneCamp/business/PublicAPI"
	"github.com/akashc777/OneCamp/helpers"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// setAt is when change set id was stored.
func (w *tableWorld) setAt(t *testing.T, id uuid.UUID) time.Time {
	t.Helper()
	var at time.Time
	if err := w.env.PG.QueryRow(`SELECT at FROM data_table_change_sets WHERE id = $1`, id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// trashed is whether row is in its table's trash.
func (w *tableWorld) trashed(t *testing.T, row uuid.UUID) bool {
	t.Helper()
	var gone bool
	if err := w.env.PG.QueryRow(`SELECT deleted_at IS NOT NULL FROM data_table_rows WHERE id = $1`, row).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	return gone
}

func (w *tableWorld) patch(t *testing.T, who string, tb *dataTableModel.DataTable, row uuid.UUID, values map[string]interface{}) uuid.UUID {
	t.Helper()
	out, err := dataTableBusiness.Batch(w.ctx, tb.Id, dataTableBusiness.BatchInput{Patch: []dataTableBusiness.PatchInput{{Row: row, Values: values}}}, w.people[who])
	if err != nil || out.ChangeSet == nil {
		t.Fatalf("patch: %v", err)
	}
	return *out.ChangeSet
}

func (w *tableWorld) make(t *testing.T, who string, tb *dataTableModel.DataTable, rows ...map[string]interface{}) ([]uuid.UUID, uuid.UUID) {
	t.Helper()
	var in dataTableBusiness.BatchInput
	for _, v := range rows {
		in.Create = append(in.Create, dataTableBusiness.RowInput{Values: v})
	}
	out, err := dataTableBusiness.Batch(w.ctx, tb.Id, in, w.people[who])
	if err != nil {
		t.Fatalf("make rows: %v", err)
	}
	ids := make([]uuid.UUID, len(out.Created))
	for i, r := range out.Created {
		ids[i] = r.Id
	}
	return ids, *out.ChangeSet
}

func (w *tableWorld) setsOf(t *testing.T, tb *dataTableModel.DataTable) (n int, undone int) {
	t.Helper()
	if err := w.env.PG.QueryRow(`SELECT COUNT(*), COUNT(undone_by) FROM data_table_change_sets WHERE table_id = $1`, tb.Id).Scan(&n, &undone); err != nil {
		t.Fatal(err)
	}
	return n, undone
}

func TestRestoreRow_NewChangeSetKeepsHistory_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	city := w.field("ana", tb, "City", "text", nil)
	ids, made := w.make(t, "ana", tb, map[string]interface{}{name: "Acme", city: "Leeds"})
	row := ids[0]
	w.patch(t, "ana", tb, row, map[string]interface{}{name: "Acme Ltd", city: "York"})
	w.patch(t, "ana", tb, row, map[string]interface{}{name: "Acme Group"})
	before, _ := w.setsOf(t, tb)

	out, err := dataTableBusiness.PutBackRow(w.ctx, tb.Id, row, dataTableBusiness.PutBackRowInput{ChangeSet: made}, w.people["ana"])
	if err != nil || out.ChangeSet == nil {
		t.Fatalf("put the row back as it was made: %v", err)
	}
	if got, want := w.cell(t, tb, row, name)+"|"+w.cell(t, tb, row, city), "Acme|Leeds"; got != want {
		t.Errorf("the row is %s, want %s", got, want)
	}
	after, undone := w.setsOf(t, tb)
	if after != before+1 || undone != 0 {
		t.Errorf("change sets %d -> %d (undone %d): want one NEW set and the history after the point kept", before, after, undone)
	}
	var kind string
	if err := w.env.PG.QueryRow(`SELECT kind FROM data_table_change_sets WHERE id = $1`, *out.ChangeSet).Scan(&kind); err != nil || kind != "put_back" {
		t.Errorf("the put back's kind is %q (%v), want put_back", kind, err)
	}
	if _, err := dataTableBusiness.Undo(w.ctx, tb.Id, out.ChangeSet, w.people["ana"]); err != nil {
		t.Fatalf("undo the put back: %v", err)
	}
	if got := w.cell(t, tb, row, name); got != "Acme Group" {
		t.Errorf("undo left Name %q, want Acme Group", got)
	}
}

func TestRestoreCell_OnlyNamedFields_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	city := w.field("ana", tb, "City", "text", nil)
	ids, made := w.make(t, "ana", tb, map[string]interface{}{name: "Acme", city: "Leeds"})
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{name: "Acme Ltd", city: "York"})
	if _, err := dataTableBusiness.PutBackRow(w.ctx, tb.Id, ids[0], dataTableBusiness.PutBackRowInput{ChangeSet: made, Fields: []string{city}}, w.people["ana"]); err != nil {
		t.Fatalf("put one cell back: %v", err)
	}
	if got := w.cell(t, tb, ids[0], name) + "|" + w.cell(t, tb, ids[0], city); got != "Acme Ltd|Leeds" {
		t.Errorf("the row is %s, want Acme Ltd|Leeds (City alone put back)", got)
	}
}

// TestRestoreRow_RefusesWhatIsntItsOwn_Integration: a row's put back takes
// only that row, live in this table, and a change from its own history before
// it went to the trash. Everything else is refused in words and writes no
// change set: a row in the trash, another table's row sent under this
// table's id, another row's change or another table's, and the change that
// put the row in the trash.
func TestRestoreRow_RefusesWhatIsntItsOwn_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	ids, made := w.make(t, "ana", tb, map[string]interface{}{name: "Acme"}, map[string]interface{}{name: "Bolt"}, map[string]interface{}{name: "Crane"}, map[string]interface{}{name: "Delta"})
	leads := w.table("ana", "Leads")
	leadName := w.field("ana", leads, "Name", "text", nil)
	leadIds, leadMade := w.make(t, "ana", leads, map[string]interface{}{leadName: "Dyno"})
	sibling := w.patch(t, "ana", tb, ids[1], map[string]interface{}{name: "Bolt Ltd"})
	trash := func(row uuid.UUID) uuid.UUID {
		out, err := dataTableBusiness.Batch(w.ctx, tb.Id, dataTableBusiness.BatchInput{Delete: []uuid.UUID{row}}, w.people["ana"])
		if err != nil || out.ChangeSet == nil {
			t.Fatalf("put a row in the trash: %v", err)
		}
		return *out.ChangeSet
	}
	trash(ids[2])
	deleted := trash(ids[3])
	if _, err := dataTableBusiness.RestoreFromTrash(w.ctx, tb.Id, dataTableBusiness.RestoreInput{Rows: []uuid.UUID{ids[3]}}, w.people["ana"]); err != nil {
		t.Fatalf("bring Delta back from the trash: %v", err)
	}
	if !w.trashed(t, ids[2]) || w.trashed(t, ids[3]) {
		t.Fatal("Crane should be in the trash and Delta back out of it")
	}
	cases := []struct {
		what      string
		row, set  uuid.UUID
		wantWords string
	}{
		{"a row in the trash", ids[2], made, "This row is in the trash"},
		{"another table's row under this table's id", leadIds[0], leadMade, "row not found"},
		{"another row's change in the same table", ids[0], sibling, "isn't in this row's history"},
		{"a change from another table", ids[0], leadMade, "isn't in this row's history"},
		{"the change that put the row in the trash", ids[3], deleted, "That change put the row in the trash"},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			before, _ := w.setsOf(t, tb)
			leadsBefore, _ := w.setsOf(t, leads)
			out, err := dataTableBusiness.PutBackRow(w.ctx, tb.Id, c.row, dataTableBusiness.PutBackRowInput{ChangeSet: c.set}, w.people["ana"])
			if err == nil {
				t.Fatalf("put back answered %+v, want it refused with %q", out, c.wantWords)
			}
			if !strings.Contains(err.Error(), c.wantWords) {
				t.Errorf("refused with %q, want %q", err.Error(), c.wantWords)
			}
			if after, _ := w.setsOf(t, tb); after != before {
				t.Errorf("Deals change sets %d -> %d: a refused put back writes nothing", before, after)
			}
			if after, _ := w.setsOf(t, leads); after != leadsBefore {
				t.Errorf("Leads change sets %d -> %d: a refused put back writes nothing", leadsBefore, after)
			}
		})
	}
}

func TestRestoreTableTo_RowsCellsOrderLinks_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	vendors := w.table("ana", "Vendors")
	vName := w.field("ana", vendors, "Name", "text", nil)
	vs, _ := w.make(t, "ana", vendors, map[string]interface{}{vName: "V1"}, map[string]interface{}{vName: "V2"})
	vendor := w.field("ana", tb, "Vendor", dataTableModel.FieldRelation, map[string]interface{}{"relation_target": "table", "table_id": vendors.Id.String()})
	ids, made := w.make(t, "ana", tb, map[string]interface{}{name: "A", vendor: []interface{}{vs[0].String()}}, map[string]interface{}{name: "B"}, map[string]interface{}{name: "C"})
	at := w.setAt(t, made)
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{name: "A2", vendor: []interface{}{vs[1].String()}})
	// A second change to the same cell: the earliest change after the time
	// decides it (its Before, A), never the latest (A2).
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{name: "A3"})
	if _, err := dataTableBusiness.Batch(w.ctx, tb.Id, dataTableBusiness.BatchInput{Delete: []uuid.UUID{ids[1]}}, w.people["ana"]); err != nil {
		t.Fatal(err)
	}
	later, _ := w.make(t, "ana", tb, map[string]interface{}{name: "D"})
	order := w.order(tb)

	out, err := dataTableBusiness.PutBackTable(w.ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: at}, w.people["ana"])
	if err != nil {
		t.Fatalf("put the table back: %v", err)
	}
	if w.cell(t, tb, ids[0], name) != "A" || w.trashed(t, ids[1]) || !w.trashed(t, later[0]) {
		t.Errorf("after the put back: A=%q, B trashed %v, D trashed %v; want A, false, true",
			w.cell(t, tb, ids[0], name), w.trashed(t, ids[1]), w.trashed(t, later[0]))
	}
	if out.Rows != 3 || out.Back != 1 || out.Removed != 1 {
		t.Errorf("result %+v, want 3 rows, 1 back, 1 removed", out)
	}
	if got := w.order(tb); fmt.Sprint(got) != fmt.Sprint(ids) {
		t.Errorf("order %v (was %v), want the rows as made %v", got, order, ids)
	}
	if got := w.linksTo(t, vendor, ids[0]); fmt.Sprint(got) != fmt.Sprint([]uuid.UUID{vs[0]}) {
		t.Errorf("A links %v, want V1 alone as at the time %v", got, vs[0])
	}
}

// linksTo is the rows row links to through field.
func (w *tableWorld) linksTo(t *testing.T, field string, row uuid.UUID) []uuid.UUID {
	t.Helper()
	rows, err := w.env.PG.Query(`SELECT to_row FROM data_table_links WHERE field_id = $1 AND from_row = $2 ORDER BY created_at`, field, row)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func TestRestoreTableTo_OneUndoTakesItBack_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	ids, made := w.make(t, "ana", tb, map[string]interface{}{name: "A"})
	at := w.setAt(t, made)
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{name: "A2"})
	later, _ := w.make(t, "ana", tb, map[string]interface{}{name: "B"})
	if _, err := dataTableBusiness.PutBackTable(w.ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: at}, w.people["ana"]); err != nil {
		t.Fatal(err)
	}
	if _, err := dataTableBusiness.Undo(w.ctx, tb.Id, nil, w.people["ana"]); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if w.cell(t, tb, ids[0], name) != "A2" || w.trashed(t, later[0]) {
		t.Errorf("one undo didn't take the put back back: A=%q, B trashed %v", w.cell(t, tb, ids[0], name), w.trashed(t, later[0]))
	}
}

func TestRestoreTableTo_BatchesPastMaxBatch_Integration(t *testing.T) {
	listenForTableEvents()
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Big")
	name := w.field("ana", tb, "Name", "text", nil)
	_, first := w.make(t, "ana", tb, map[string]interface{}{name: "seed"})
	at := w.setAt(t, first)
	for i := 0; i < 2; i++ {
		rows := make([]map[string]interface{}, 600)
		for j := range rows {
			rows[j] = map[string]interface{}{name: fmt.Sprintf("r%d-%d", i, j)}
		}
		w.make(t, "ana", tb, rows...)
	}
	out, err := dataTableBusiness.PutBackTable(w.ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: at}, w.people["ana"])
	if err != nil || out.Operation == nil || out.Removed != 1200 {
		t.Fatalf("put 1,200 rows back: %+v %v", out, err)
	}
	var sets, ops int
	if err := w.env.PG.QueryRow(`SELECT COUNT(*), COUNT(DISTINCT operation) FROM data_table_change_sets WHERE table_id = $1 AND kind = 'put_back'`, tb.Id).Scan(&sets, &ops); err != nil {
		t.Fatal(err)
	}
	if sets != 2 || ops != 1 {
		t.Errorf("the put back is %d change sets in %d operations, want 2 in one", sets, ops)
	}
	// One table.rows.changed a batch, never one a row: seed, two makes, two put back batches.
	var told int
	for _, e := range untilHeard(t, tb.Id, "table.rows.changed", 5) {
		if e.data["change"] == "put_back" {
			told++
		}
	}
	if told != 2 {
		t.Errorf("the put back sent %d table.rows.changed events, want one a batch (2)", told)
	}
	// Running it again changes nothing more: the earliest change after the time never moves.
	again, err := dataTableBusiness.PutBackTable(w.ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: at}, w.people["ana"])
	if err != nil || again.Removed != 0 || again.Cells != 0 {
		t.Errorf("running it again: %+v %v, want nothing more", again, err)
	}
}

func TestRestoreTableTo_PreviewWritesNothing_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	ids, made := w.make(t, "ana", tb, map[string]interface{}{name: "A"})
	at := w.setAt(t, made)
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{name: "A2"})
	before, _ := w.setsOf(t, tb)
	out, err := dataTableBusiness.PutBackTable(w.ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: at, Preview: true}, w.people["ana"])
	if err != nil || !out.Preview || out.Rows != 1 || out.Cells != 1 {
		t.Fatalf("preview: %+v %v, want 1 row, 1 cell", out, err)
	}
	if after, _ := w.setsOf(t, tb); after != before || w.cell(t, tb, ids[0], name) != "A2" {
		t.Errorf("a preview wrote: sets %d -> %d, A=%q", before, after, w.cell(t, tb, ids[0], name))
	}
}

func TestRestore_FieldRuleSkipsCell_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	stage := w.field("ana", tb, "Stage", dataTableModel.FieldSelect, map[string]interface{}{"options": []map[string]interface{}{{"label": "Open"}, {"label": "Won"}}})
	ids, made := w.make(t, "ana", tb, map[string]interface{}{stage: "Open"})
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{stage: "Won"})
	// Today's Stage holds only Won: Open no longer fits it.
	if _, err := w.env.PG.Exec(`UPDATE data_table_fields SET config = '{"options":[{"label":"Won"}]}' WHERE id = $1`, stage); err != nil {
		t.Fatal(err)
	}
	out, err := dataTableBusiness.PutBackRow(w.ctx, tb.Id, ids[0], dataTableBusiness.PutBackRowInput{ChangeSet: made}, w.people["ana"])
	if err != nil || out.Skipped != 1 || out.Cells != 0 {
		t.Fatalf("put back a cell today's field refuses: %+v %v, want it skipped", out, err)
	}
	if got := w.cell(t, tb, ids[0], stage); got != "Won" {
		t.Errorf("Stage is %q, want it left as Won", got)
	}
}

func TestRestorePermissions_Integration(t *testing.T) {
	w := newTableWorld(t, "owner", "admin", "editor", "viewer", "stranger")
	tb := w.table("owner", "Deals")
	name := w.field("owner", tb, "Name", "text", nil)
	ids, made := w.make(t, "owner", tb, map[string]interface{}{name: "A"})
	at := w.setAt(t, made)
	w.patch(t, "owner", tb, ids[0], map[string]interface{}{name: "A2"})
	// Members comment on its rows (a table's general level is edit or
	// comment); only the editor is chosen to edit them.
	comment := dataTableModel.GeneralComment
	if _, _, err := dataTableBusiness.SetEditing(w.ctx, tb.Id, dataTableBusiness.EditingChange{General: &comment, Add: []uuid.UUID{w.people["editor"].UserID}}, w.people["owner"]); err != nil {
		t.Fatalf("set the table to comment, editor granted edit: %v", err)
	}
	private := w.table("owner", "Private")
	if _, err := w.env.PG.Exec(`UPDATE data_tables SET visibility = $2 WHERE id = $1`, private.Id, dataTableModel.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	admin := w.people["admin"]
	admin.IsAdmin = true
	cases := []struct {
		who       string
		actor     dataTableBusiness.Actor
		also      *dataTableBusiness.Actor
		row, full bool
	}{
		{"owner", w.people["owner"], nil, true, true},
		{"admin", admin, nil, true, true},
		{"member granted edit", w.people["editor"], nil, true, false},
		{"member who may only view", w.people["viewer"], nil, false, false},
		{"agent for a viewer (AlsoFor)", w.people["owner"], ptr(w.people["viewer"]), false, false},
		// The agent's member may edit but not manage: the row, not the table.
		{"agent for a member granted edit (AlsoFor)", w.people["owner"], ptr(w.people["editor"]), true, false},
	}
	for _, c := range cases {
		t.Run(c.who, func(t *testing.T) {
			ctx := w.ctx
			if c.also != nil {
				ctx = dataTableBusiness.AlsoFor(ctx, *c.also)
			}
			_, err := dataTableBusiness.PutBackRow(ctx, tb.Id, ids[0], dataTableBusiness.PutBackRowInput{ChangeSet: made}, c.actor)
			if (err == nil) != c.row {
				t.Errorf("row put back: err %v, want allowed %v", err, c.row)
			}
			_, err = dataTableBusiness.PutBackTable(ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: at, Preview: true}, c.actor)
			if (err == nil) != c.full {
				t.Errorf("table put back: err %v, want allowed %v", err, c.full)
			}
		})
	}
	t.Run("an admin through an API token acts as a member", func(t *testing.T) {
		var op v1api.Op
		for _, o := range dataTableBusiness.APIOps() {
			if o.Name == "tables.rows.restore_to" {
				op = o
			}
		}
		if op.Serve == nil {
			t.Fatal("tables.rows.restore_to isn't published")
		}
		ctx := context.WithValue(w.ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: userModels.User{Id: admin.UserID, IsAdmin: true}})
		call := v1api.Call{Args: map[string]any{"id": tb.Id.String(), "at": at.Format(time.RFC3339Nano), "preview": true}}
		if _, err := op.Serve(ctx, call); err != nil {
			t.Fatalf("an admin signed in: %v, want allowed", err)
		}
		if _, err := op.Serve(helpers.WithActsThroughToken(ctx), call); err == nil {
			t.Errorf("an admin's token put the table back: a token acts as a member, who doesn't manage it")
		}
		// The row's own route (/v1 .../rows/{row}/restore): a member here may
		// only comment, so the admin's token is refused the row too.
		var rowOp v1api.Op
		for _, o := range dataTableBusiness.APIOps() {
			if o.Name == "tables.row.restore" {
				rowOp = o
			}
		}
		if rowOp.Serve == nil {
			t.Fatal("tables.row.restore isn't published")
		}
		rowCall := v1api.Call{Args: map[string]any{"id": tb.Id.String(), "row": ids[0].String(), "change_set": made.String()}}
		if _, err := rowOp.Serve(ctx, rowCall); err != nil {
			t.Fatalf("an admin signed in put the row back: %v, want allowed", err)
		}
		if _, err := rowOp.Serve(helpers.WithActsThroughToken(ctx), rowCall); err == nil {
			t.Errorf("an admin's token put the row back: a token acts as a member, who may only comment here")
		}
	})
	t.Run("a member on a private table", func(t *testing.T) {
		if _, err := dataTableBusiness.PutBackTable(w.ctx, private.Id, dataTableBusiness.PutBackTableInput{At: at, Preview: true}, w.people["stranger"]); err == nil {
			t.Errorf("a member put back a private table they can't open")
		}
	})
}

// TestRestoreTableTo_FixedStatementsPerBatch_Integration: a put back sends a
// fixed number of statements a batch, however many rows the batch holds,
// never one a row.
func TestRestoreTableTo_FixedStatementsPerBatch_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Big")
	name := w.field("ana", tb, "Name", "text", nil)
	seed, first := w.make(t, "ana", tb, map[string]interface{}{name: "seed"})
	at := w.setAt(t, first)
	w.patch(t, "ana", tb, seed[0], map[string]interface{}{name: "seed 2"})
	for i := 0; i < 2; i++ {
		rows := make([]map[string]interface{}, 600)
		for j := range rows {
			rows[j] = map[string]interface{}{name: fmt.Sprintf("r%d-%d", i, j)}
		}
		w.make(t, "ana", tb, rows...)
	}
	integration.Settle(t)
	calls := integration.CountStoreCalls(t, w.env, "127.0.0.1:1")
	out, err := dataTableBusiness.PutBackTable(calls.Context(w.ctx), tb.Id, dataTableBusiness.PutBackTableInput{At: at}, w.people["ana"])
	if err != nil || out.Removed != 1200 || out.Cells != 1 {
		t.Fatalf("put 1,201 rows back: %+v %v", out, err)
	}
	n := calls.Statements()
	t.Logf("a 1,201-row put back in 2 batches: %d statements, %d trips", n, calls.Trips())
	if n > 2*25 {
		t.Errorf("the put back sent %d statements, want at most 25 a batch (50): never one a row", n)
	}
}

// TestRestoreTableTo_OverTheCapRefusedFirst_Integration: over 10,000 rows
// changed since the time is refused by a bounded count, before the changes
// are read and before any write; a preview the same.
func TestRestoreTableTo_OverTheCapRefusedFirst_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Huge")
	name := w.field("ana", tb, "Name", "text", nil)
	_, first := w.make(t, "ana", tb, map[string]interface{}{name: "seed"})
	at := w.setAt(t, first)
	for i := 0; i < 11; i++ {
		rows := make([]map[string]interface{}, 910)
		for j := range rows {
			rows[j] = map[string]interface{}{name: fmt.Sprintf("r%d-%d", i, j)}
		}
		w.make(t, "ana", tb, rows...)
	}
	before, _ := w.setsOf(t, tb)
	integration.Settle(t)
	for _, preview := range []bool{true, false} {
		calls := integration.CountStoreCalls(t, w.env, "127.0.0.1:1")
		_, err := dataTableBusiness.PutBackTable(calls.Context(w.ctx), tb.Id, dataTableBusiness.PutBackTableInput{At: at, Preview: preview}, w.people["ana"])
		if err == nil || !strings.Contains(err.Error(), "10,000") {
			t.Errorf("preview %v: 10,010 rows changed since: %v, want refused (over 10,000)", preview, err)
		}
		if read := calls.Sent("data_table_changes", "before"); read > 0 {
			t.Errorf("preview %v: the refusal read the changes' cells %d times, want the bounded count alone", preview, read)
		}
		if n := calls.Statements(); n > 6 {
			t.Errorf("preview %v: the refusal sent %d statements, want a few (the table, its access, one count)", preview, n)
		}
	}
	if after, _ := w.setsOf(t, tb); after != before {
		t.Errorf("a refused put back wrote: change sets %d -> %d", before, after)
	}
}
