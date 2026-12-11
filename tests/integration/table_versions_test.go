//go:build integration

package integration_test

// Named versions (tables B1; plan release-1011/logs/tables-198/b1v285/
// PLAN-b1.md): a name on a time of a table's row ledger, no values copied.
// The table goes back to one through the LIVE restore-to with its at; the
// list is newest first a page at a time; a table keeps 1,000 live and 5,000
// in all; a delete is soft; and a version is never reached through another
// table or by someone who can't open its own.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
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

// nameAt names a version of tb at at (nil: now) as who, or fails the test.
func (w *tableWorld) nameAt(t *testing.T, who string, tb *dataTableModel.DataTable, name string, at *time.Time) *dataTableModel.Version {
	t.Helper()
	v, err := dataTableBusiness.NameVersion(w.ctx, tb.Id, dataTableBusiness.VersionInput{Name: name, At: at}, w.people[who])
	if err != nil || v == nil {
		t.Fatalf("name %q as %s: %v", name, who, err)
	}
	return v
}

// versionRows counts tb's versions in the store: those not deleted, and all.
func (w *tableWorld) versionRows(t *testing.T, tb *dataTableModel.DataTable) (live, all int) {
	t.Helper()
	if err := w.env.PG.QueryRow(`SELECT count(*) FILTER (WHERE deleted_at IS NULL), count(*) FROM data_table_versions WHERE table_id = $1`, tb.Id).Scan(&live, &all); err != nil {
		t.Fatal(err)
	}
	return live, all
}

// versionStored is a version's name in the store and whether it is deleted.
func (w *tableWorld) versionStored(t *testing.T, id uuid.UUID) (name string, deleted bool) {
	t.Helper()
	var at *time.Time
	if err := w.env.PG.QueryRow(`SELECT name, deleted_at FROM data_table_versions WHERE id = $1`, id).Scan(&name, &at); err != nil {
		t.Fatalf("version %s isn't stored: %v", id, err)
	}
	return name, at != nil
}

// madeAnHourAgo moves tb's making an hour back, so tests can name past times.
func (w *tableWorld) madeAnHourAgo(t *testing.T, tb *dataTableModel.DataTable) time.Time {
	t.Helper()
	if err := w.env.PG.QueryRow(`UPDATE data_tables SET created_at = now() - interval '1 hour' WHERE id = $1 RETURNING created_at`, tb.Id).Scan(&tb.CreatedAt); err != nil {
		t.Fatal(err)
	}
	return tb.CreatedAt
}

func versionOp(t *testing.T, name string) v1api.Op {
	t.Helper()
	for _, o := range dataTableBusiness.APIOps() {
		if o.Name == name {
			return o
		}
	}
	t.Fatalf("%s isn't published", name)
	return v1api.Op{}
}

// wantUnseen is a /v1 version op refused as the API's one refusal: the
// uniform 404, a missing version and one that isn't the caller's alike.
func wantUnseen(t *testing.T, what string, err error) {
	t.Helper()
	want := v1api.Refuse(v1api.Unseen, "")
	var e *v1api.Error
	if !errors.As(err, &e) || e.Status != want.Status || e.Code != want.Code || e.Message != want.Message {
		t.Errorf("%s: %v, want the one refusal %d %s %q", what, err, want.Status, want.Code, want.Message)
	}
}

func TestANamedVersionPutsTheTableBackThroughRestoreTo_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	name := w.field("ana", tb, "Name", "text", nil)
	ids, _ := w.make(t, "ana", tb, map[string]interface{}{name: "A"})
	v := w.nameAt(t, "ana", tb, "Before the import", nil)
	w.patch(t, "ana", tb, ids[0], map[string]interface{}{name: "A2"})
	later, _ := w.make(t, "ana", tb, map[string]interface{}{name: "B"})
	page, err := dataTableBusiness.ListVersions(w.ctx, tb.Id, "", w.people["ana"])
	if err != nil || len(page.Items) != 1 || page.Items[0].Id != v.Id {
		t.Fatalf("the list: %+v %v, want the one version", page, err)
	}
	// The web sends the listed version's at to the LIVE restore-to.
	if _, err := dataTableBusiness.PutBackTable(w.ctx, tb.Id, dataTableBusiness.PutBackTableInput{At: page.Items[0].At}, w.people["ana"]); err != nil {
		t.Fatalf("put back to the version: %v", err)
	}
	if got := w.cell(t, tb, ids[0], name); got != "A" || !w.trashed(t, later[0]) {
		t.Errorf("after the put back: A=%q, B trashed %v; want A as named, B in the trash", got, w.trashed(t, later[0]))
	}
	// The history after the version is kept: one Undo takes the put back back.
	if _, err := dataTableBusiness.Undo(w.ctx, tb.Id, nil, w.people["ana"]); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if got := w.cell(t, tb, ids[0], name); got != "A2" || w.trashed(t, later[0]) {
		t.Errorf("one undo didn't take the put back back: A=%q, B trashed %v", got, w.trashed(t, later[0]))
	}
}

func TestANamedVersionRefusesAFutureOrPreTableTime_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	for _, at := range []time.Time{time.Now().Add(time.Hour), tb.CreatedAt.Add(-time.Minute)} {
		if _, err := dataTableBusiness.NameVersion(w.ctx, tb.Id, dataTableBusiness.VersionInput{Name: "x", At: &at}, w.people["ana"]); err == nil {
			t.Errorf("named a version at %v, the table made at %v", at, tb.CreatedAt)
		}
	}
	if live, all := w.versionRows(t, tb); all != 0 {
		t.Errorf("%d versions stored (%d live) after refusals, want none", all, live)
	}
	made := tb.CreatedAt
	w.nameAt(t, "ana", tb, "the moment it was made", &made)
}

func TestVersionsListNewestFirstAPageAtATime_Integration(t *testing.T) {
	w := newTableWorld(t, "ana", "bo")
	tb := w.table("ana", "Deals")
	base := w.madeAnHourAgo(t, tb)
	var want []uuid.UUID // newest first
	for i := 0; i < 51; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		who := map[bool]string{true: "ana", false: "bo"}[i%2 == 0]
		v := w.nameAt(t, who, tb, fmt.Sprintf("v%02d", i), &at)
		want = append([]uuid.UUID{v.Id}, want...)
	}
	first, err := dataTableBusiness.ListVersions(w.ctx, tb.Id, "", w.people["bo"])
	if err != nil || len(first.Items) != 50 || !first.More {
		t.Fatalf("the first page: %d items, more %v, %v; want 50 and more", len(first.Items), first.More, err)
	}
	for i, it := range first.Items {
		if it.Id != want[i] {
			t.Fatalf("item %d is %s (%s), want %s: newest first", i, it.Id, it.Name, want[i])
		}
	}
	if first.Items[0].ByName != "ana" || first.Items[1].ByName != "bo" {
		t.Errorf("namers: %q, %q; want ana, bo", first.Items[0].ByName, first.Items[1].ByName)
	}
	next, err := dataTableBusiness.ListVersions(w.ctx, tb.Id, first.Next, w.people["bo"])
	if err != nil || len(next.Items) != 1 || next.More || next.Items[0].Id != want[50] {
		t.Errorf("the next page: %+v %v, want the oldest alone", next, err)
	}
}

// Two versions named at one time, a page's edge between them, are each listed
// once, in the list's order (id, newest first), the second on the next page:
// the cursor's time alone would skip it.
func TestVersionsAtOneTimeAcrossAPageEdgeAreEachListedOnce_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	base := w.madeAnHourAgo(t, tb)
	var want []uuid.UUID // newest first
	for i := 0; i < 49; i++ {
		at := base.Add(time.Duration(2+i) * time.Second)
		v := w.nameAt(t, "ana", tb, fmt.Sprintf("v%02d", i), &at)
		want = append([]uuid.UUID{v.Id}, want...)
	}
	same := base.Add(time.Second)
	a := w.nameAt(t, "ana", tb, "one of two at one time", &same).Id
	b := w.nameAt(t, "ana", tb, "the other at that time", &same).Id
	if bytes.Compare(a[:], b[:]) < 0 {
		a, b = b, a
	}
	want = append(want, a, b)
	var got []uuid.UUID
	cursor := ""
	for page := 0; page < 3; page++ {
		p, err := dataTableBusiness.ListVersions(w.ctx, tb.Id, cursor, w.people["ana"])
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, it := range p.Items {
			got = append(got, it.Id)
		}
		if !p.More {
			break
		}
		cursor = p.Next
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("versions at one time across a page edge: %d listed %v, want %d, the pair last in id order", len(got), got[max(0, len(got)-3):], len(want))
	}
}

// "Show more" never looks its cursor up: when the version that ended a page
// is deleted before the next page is asked for, the next page still holds
// every older live version, none twice and none of another table's. Versions
// come in pairs a microsecond apart, so a cursor that loses its time's
// microseconds loses a version.
func TestShowMoreLoadsTheRestAfterThePagesLastVersionIsDeleted_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	other := w.table("ana", "Leads")
	base := w.madeAnHourAgo(t, tb)
	w.madeAnHourAgo(t, other)
	var want []uuid.UUID // newest first
	for i := 0; i < 53; i++ {
		at := base.Add(time.Duration(i/2)*time.Second + time.Duration(i%2)*time.Microsecond)
		v := w.nameAt(t, "ana", tb, fmt.Sprintf("v%02d", i), &at)
		want = append([]uuid.UUID{v.Id}, want...)
		near := at.Add(500 * time.Millisecond)
		w.nameAt(t, "ana", other, fmt.Sprintf("o%02d", i), &near)
	}
	ctx := context.WithValue(w.ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: userModels.User{Id: w.people["ana"].UserID}})
	list := func(cursor string) v1api.Page[dataTableBusiness.VersionItem] {
		t.Helper()
		args := map[string]any{"id": tb.Id.String()}
		if cursor != "" {
			args["cursor"] = cursor
		}
		got, err := versionOp(t, "tables.versions.list").Serve(ctx, v1api.Call{Args: args})
		if err != nil {
			t.Fatalf("list (cursor %q): %v", cursor, err)
		}
		return got.(v1api.Page[dataTableBusiness.VersionItem])
	}
	first := list("")
	if len(first.Items) != 50 || first.NextCursor == "" || first.Items[49].Id != want[49] {
		t.Fatalf("the first page: %d items, next %q; want 50 ending at %s", len(first.Items), first.NextCursor, want[49])
	}
	if _, err := dataTableBusiness.DeleteVersion(w.ctx, tb.Id, want[49], w.people["ana"]); err != nil {
		t.Fatalf("deleting the page's last version: %v", err)
	}
	next := list(first.NextCursor)
	var got []uuid.UUID
	for _, it := range next.Items {
		got = append(got, it.Id)
	}
	if fmt.Sprint(got) != fmt.Sprint(want[50:]) || next.NextCursor != "" {
		t.Errorf("show more after the page's last version was deleted: %v, next %q; want %v and no more", got, next.NextCursor, want[50:])
	}
	_, err := versionOp(t, "tables.versions.list").Serve(ctx, v1api.Call{Args: map[string]any{"id": tb.Id.String(), "cursor": "not-a-cursor"}})
	var refused *v1api.Error
	if !errors.As(err, &refused) || refused.Status != http.StatusBadRequest || !strings.Contains(refused.Message, "cursor") {
		t.Errorf("a cursor no page handed out: %v, want a 400 that names the cursor", err)
	}
}

func TestTheThousandthVersionIsTheLast_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	at := tb.CreatedAt
	if _, err := w.env.PG.Exec(`INSERT INTO data_table_versions (id, table_id, name, at, created_by)
		SELECT md5(random()::text || g)::uuid, $1, 'v' || g, $2, $3 FROM generate_series(1, 999) g`, tb.Id, at, w.people["ana"].UserID); err != nil {
		t.Fatal(err)
	}
	thousandth := w.nameAt(t, "ana", tb, "the 1,000th", &at)
	_, err := dataTableBusiness.NameVersion(w.ctx, tb.Id, dataTableBusiness.VersionInput{Name: "one more", At: &at}, w.people["ana"])
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "delete") {
		t.Errorf("the 1,001st: %v, want refused, saying to delete one first", err)
	}
	if live, _ := w.versionRows(t, tb); live != 1000 {
		t.Errorf("%d live versions, want 1,000", live)
	}
	if _, err := dataTableBusiness.DeleteVersion(w.ctx, tb.Id, thousandth.Id, w.people["ana"]); err != nil {
		t.Fatal(err)
	}
	w.nameAt(t, "ana", tb, "after a delete", &at)
}

func TestAVersionCeilingCountsDeletedOnes_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	at := tb.CreatedAt
	// 4,999 in all, 4,500 of them deleted: 499 live, far under the live cap.
	if _, err := w.env.PG.Exec(`INSERT INTO data_table_versions (id, table_id, name, at, created_by, deleted_at)
		SELECT md5(random()::text || g)::uuid, $1, 'v' || g, $2, $3, CASE WHEN g <= 4500 THEN now() END FROM generate_series(1, 4999) g`, tb.Id, at, w.people["ana"].UserID); err != nil {
		t.Fatal(err)
	}
	w.nameAt(t, "ana", tb, "the 5,000th", &at)
	_, err := dataTableBusiness.NameVersion(w.ctx, tb.Id, dataTableBusiness.VersionInput{Name: "one more", At: &at}, w.people["ana"])
	// A rename keeps the version's own time, so the words never advise one:
	// what is left is putting the table back to a time without a name.
	if err == nil || !strings.Contains(err.Error(), "5,000") || !strings.Contains(err.Error(), "put back to a time without naming it") ||
		strings.Contains(strings.ToLower(err.Error()), "rename") {
		t.Errorf("past 5,000 in all: %v, want refused, saying what to do instead (and no rename)", err)
	}
	if live, all := w.versionRows(t, tb); live != 500 || all != 5000 {
		t.Errorf("%d live, %d in all; want 500 and 5,000", live, all)
	}
}

func TestDeletingAVersionIsSoft_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	v := w.nameAt(t, "ana", tb, "Q3 close", nil)
	gone, err := dataTableBusiness.DeleteVersion(w.ctx, tb.Id, v.Id, w.people["ana"])
	if err != nil || gone == nil || gone.Id != v.Id {
		t.Fatalf("delete: %+v %v", gone, err)
	}
	if name, deleted := w.versionStored(t, v.Id); name != "Q3 close" || !deleted {
		t.Errorf("stored %q, deleted %v; want the row kept, marked deleted", name, deleted)
	}
	if page, err := dataTableBusiness.ListVersions(w.ctx, tb.Id, "", w.people["ana"]); err != nil || len(page.Items) != 0 {
		t.Errorf("the list after the delete: %+v %v, want empty", page, err)
	}
	if _, err := dataTableBusiness.RenameVersion(w.ctx, tb.Id, v.Id, dataTableBusiness.VersionInput{Name: "again"}, w.people["ana"]); !dataTableBusiness.IsVersionNotFound(err) {
		t.Errorf("rename of a deleted version: %v, want not found", err)
	}
	if _, err := dataTableBusiness.DeleteVersion(w.ctx, tb.Id, v.Id, w.people["ana"]); !dataTableBusiness.IsVersionNotFound(err) {
		t.Errorf("a second delete: %v, want not found", err)
	}
}

func TestAPurgedTableTakesItsVersions_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	v := w.nameAt(t, "ana", tb, "kept until the purge", nil)
	if _, err := w.env.PG.Exec(`UPDATE data_tables SET purge_at = now() WHERE id = $1`, tb.Id); err != nil {
		t.Fatal(err)
	}
	gone, err := dataTableModel.DeleteTablesForGood(w.ctx, []uuid.UUID{tb.Id})
	if err != nil || len(gone) != 1 {
		t.Fatalf("purge: %v %v", gone, err)
	}
	var n int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM data_table_versions WHERE id = $1`, v.Id).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d versions of a purged table left (%v), want none", n, err)
	}
}

func TestAVersionWriteIsOneStatement_Integration(t *testing.T) {
	w := newTableWorld(t, "ana")
	tb := w.table("ana", "Deals")
	at := tb.CreatedAt
	w.nameAt(t, "ana", tb, "warm", &at) // prepared statements and kept settings
	integration.Settle(t)
	var v *dataTableModel.Version
	ana := w.people["ana"]
	for _, s := range []struct {
		what string
		run  func(ctx context.Context) error
		most int // the table's load, then the version's one statement (the list: + the namers' names)
	}{
		{"name", func(ctx context.Context) (err error) {
			v, err = dataTableBusiness.NameVersion(ctx, tb.Id, dataTableBusiness.VersionInput{Name: "one", At: &at}, ana)
			return err
		}, 3},
		{"rename", func(ctx context.Context) error {
			_, err := dataTableBusiness.RenameVersion(ctx, tb.Id, v.Id, dataTableBusiness.VersionInput{Name: "two"}, ana)
			return err
		}, 3},
		{"list", func(ctx context.Context) error {
			_, err := dataTableBusiness.ListVersions(ctx, tb.Id, "", ana)
			return err
		}, 4},
		{"delete", func(ctx context.Context) error {
			_, err := dataTableBusiness.DeleteVersion(ctx, tb.Id, v.Id, ana)
			return err
		}, 3},
	} {
		calls := integration.CountStoreCalls(t, w.env, "127.0.0.1:1")
		if err := s.run(calls.Context(w.ctx)); err != nil {
			t.Fatalf("%s: %v", s.what, err)
		}
		t.Logf("%s: %d statements, %d of them on data_table_versions", s.what, calls.Statements(), calls.Sent("data_table_versions"))
		if n := calls.Sent("data_table_versions"); n != 1 {
			t.Errorf("%s sent %d statements on data_table_versions, want exactly 1", s.what, n)
		}
		if n := calls.Statements(); n > s.most {
			t.Errorf("%s sent %d statements, want at most %d", s.what, n, s.most)
		}
	}
}

func TestAVersionIsNeverReachedThroughAnotherTable_Integration(t *testing.T) {
	w := newTableWorld(t, "ana", "bo")
	a, b := w.table("ana", "A"), w.table("ana", "B")
	atA := a.CreatedAt
	va := w.nameAt(t, "ana", a, "A's", &atA)
	ana := w.people["ana"]
	if _, err := dataTableBusiness.RenameVersion(w.ctx, b.Id, va.Id, dataTableBusiness.VersionInput{Name: "taken"}, ana); !dataTableBusiness.IsVersionNotFound(err) {
		t.Errorf("A's version renamed through B: %v, want not found", err)
	}
	if _, err := dataTableBusiness.DeleteVersion(w.ctx, b.Id, va.Id, ana); !dataTableBusiness.IsVersionNotFound(err) {
		t.Errorf("A's version deleted through B: %v, want not found", err)
	}
	if name, deleted := w.versionStored(t, va.Id); name != "A's" || deleted {
		t.Errorf("A's version is %q, deleted %v: another table's route changed it", name, deleted)
	}
	for _, before := range []string{"", helpers.TimeCursor(va.At, va.Id)} {
		if page, err := dataTableBusiness.ListVersions(w.ctx, b.Id, before, ana); err != nil || len(page.Items) != 0 {
			t.Errorf("B's list (cursor %v): %+v %v, want empty", before, page, err)
		}
	}
	private := w.table("ana", "Private")
	if _, err := w.env.PG.Exec(`UPDATE data_tables SET visibility = $2 WHERE id = $1`, private.Id, dataTableModel.VisibilityPrivate); err != nil {
		t.Fatal(err)
	}
	atP := private.CreatedAt
	vp := w.nameAt(t, "ana", private, "private", &atP)
	bo := w.people["bo"]
	if _, err := dataTableBusiness.ListVersions(w.ctx, private.Id, "", bo); err == nil {
		t.Errorf("a member listed a private table's versions they can't open")
	}
	if _, err := dataTableBusiness.RenameVersion(w.ctx, private.Id, vp.Id, dataTableBusiness.VersionInput{Name: "seen"}, bo); err == nil {
		t.Errorf("a member renamed a private table's version")
	}
	if _, err := dataTableBusiness.DeleteVersion(w.ctx, private.Id, vp.Id, bo); err == nil {
		t.Errorf("a member deleted a private table's version")
	}
	if name, deleted := w.versionStored(t, vp.Id); name != "private" || deleted {
		t.Errorf("the private version is %q, deleted %v", name, deleted)
	}
}

func TestVersionPermissions_Integration(t *testing.T) {
	w := newTableWorld(t, "owner", "admin", "editor", "other", "viewer", "stranger")
	tb := w.table("owner", "Deals")
	at := w.madeAnHourAgo(t, tb)
	// Members comment on its rows; two of them are chosen to edit them.
	comment := dataTableModel.GeneralComment
	if _, _, err := dataTableBusiness.SetEditing(w.ctx, tb.Id, dataTableBusiness.EditingChange{General: &comment, Add: []uuid.UUID{w.people["editor"].UserID, w.people["other"].UserID}}, w.people["owner"]); err != nil {
		t.Fatalf("set the table to comment, two granted edit: %v", err)
	}
	admin := w.people["admin"]
	admin.IsAdmin = true
	cases := []struct {
		who                   string
		actor                 dataTableBusiness.Actor
		also                  *dataTableBusiness.Actor
		list, name            bool
		editorsOne, ownersOne bool // may rename and delete the editor's version, the owner's
	}{
		{"owner", w.people["owner"], nil, true, true, true, true},
		{"workspace admin", admin, nil, true, true, true, true},
		{"member granted edit, its namer", w.people["editor"], nil, true, true, true, false},
		{"member granted edit, not its namer", w.people["other"], nil, true, true, false, false},
		{"member who may only view", w.people["viewer"], nil, true, false, false, false},
		{"agent for a viewer (AlsoFor)", w.people["owner"], ptr(w.people["viewer"]), true, false, false, false},
		// Both may rename the editor's own: the owner manages, the editor named it.
		{"agent for the editor (AlsoFor)", w.people["owner"], ptr(w.people["editor"]), true, true, true, false},
		{"agent of the editor for the owner (AlsoFor)", w.people["editor"], ptr(w.people["owner"]), true, true, true, false},
	}
	for _, c := range cases {
		t.Run(c.who, func(t *testing.T) {
			ctx := w.ctx
			if c.also != nil {
				ctx = dataTableBusiness.AlsoFor(ctx, *c.also)
			}
			if _, err := dataTableBusiness.ListVersions(ctx, tb.Id, "", c.actor); (err == nil) != c.list {
				t.Errorf("list: %v, want allowed %v", err, c.list)
			}
			if _, err := dataTableBusiness.NameVersion(ctx, tb.Id, dataTableBusiness.VersionInput{Name: "by " + c.who, At: &at}, c.actor); (err == nil) != c.name {
				t.Errorf("name: %v, want allowed %v", err, c.name)
			}
			for _, o := range []struct {
				namer string
				may   bool
			}{{"editor", c.editorsOne}, {"owner", c.ownersOne}} {
				v := w.nameAt(t, o.namer, tb, o.namer+"'s, for "+c.who, &at)
				// A refusal of a version that is there, to one who sees the
				// table, is "not yours" (403), never "no such version".
				_, err := dataTableBusiness.RenameVersion(ctx, tb.Id, v.Id, dataTableBusiness.VersionInput{Name: "renamed by " + c.who}, c.actor)
				if (err == nil) != o.may || (!o.may && !dataTableBusiness.IsForbidden(err)) {
					t.Errorf("rename the %s's: %v, want allowed %v (a refusal forbidden)", o.namer, err, o.may)
				}
				_, err = dataTableBusiness.DeleteVersion(ctx, tb.Id, v.Id, c.actor)
				if (err == nil) != o.may || (!o.may && !dataTableBusiness.IsForbidden(err)) {
					t.Errorf("delete the %s's: %v, want allowed %v (a refusal forbidden)", o.namer, err, o.may)
				}
				name, deleted := w.versionStored(t, v.Id)
				if !o.may && (deleted || name != o.namer+"'s, for "+c.who) {
					t.Errorf("a refused rename or delete changed the %s's: %q, deleted %v", o.namer, name, deleted)
				}
			}
		})
	}
	t.Run("a member on a private table", func(t *testing.T) {
		private := w.table("owner", "Private")
		if _, err := w.env.PG.Exec(`UPDATE data_tables SET visibility = $2 WHERE id = $1`, private.Id, dataTableModel.VisibilityPrivate); err != nil {
			t.Fatal(err)
		}
		atP := private.CreatedAt
		if _, err := dataTableBusiness.ListVersions(w.ctx, private.Id, "", w.people["stranger"]); err == nil {
			t.Errorf("listed a private table's versions")
		}
		if _, err := dataTableBusiness.NameVersion(w.ctx, private.Id, dataTableBusiness.VersionInput{Name: "x", At: &atP}, w.people["stranger"]); err == nil {
			t.Errorf("named a version of a private table")
		}
	})
	t.Run("an admin through an API token acts as a member", func(t *testing.T) {
		ctx := context.WithValue(w.ctx, helpers.UserInfoContextKey, userModels.UserInfo{UserPostgresInfo: userModels.User{Id: admin.UserID, IsAdmin: true}})
		token := helpers.WithActsThroughToken(ctx)
		v := w.nameAt(t, "owner", tb, "the owner's, for a token", &at)
		rename := versionOp(t, "tables.version.rename")
		args := map[string]any{"id": tb.Id.String(), "version": v.Id.String(), "name": "by the admin"}
		if _, err := rename.Serve(ctx, v1api.Call{Args: args}); err != nil {
			t.Fatalf("the admin signed in renamed the owner's: %v, want allowed", err)
		}
		args["name"] = "by the admin's token"
		_, err := rename.Serve(token, v1api.Call{Args: args})
		wantUnseen(t, "an admin's token renamed another's version (a token acts as a member)", err)
		_, err = versionOp(t, "tables.version.delete").Serve(token, v1api.Call{Args: map[string]any{"id": tb.Id.String(), "version": v.Id.String()}})
		wantUnseen(t, "an admin's token deleted another's version", err)
		if _, err := versionOp(t, "tables.versions.list").Serve(token, v1api.Call{Args: map[string]any{"id": tb.Id.String()}}); err != nil {
			t.Errorf("the token lists: %v, want allowed (tables:read as a member)", err)
		}
		_, err = versionOp(t, "tables.version.name").Serve(token, v1api.Call{Args: map[string]any{"id": tb.Id.String(), "name": "by a token"}})
		wantUnseen(t, "an admin's token named a version where members only comment", err)
		// A version that isn't there, to one who may manage the table, is the
		// same one refusal: /v1 says no refusal of its own.
		missing := map[string]any{"id": tb.Id.String(), "version": uuid.New().String(), "name": "no such"}
		_, err = rename.Serve(ctx, v1api.Call{Args: missing})
		wantUnseen(t, "the admin renamed a version that isn't there", err)
		_, err = versionOp(t, "tables.version.delete").Serve(ctx, v1api.Call{Args: missing})
		wantUnseen(t, "the admin deleted a version that isn't there", err)
		if name, deleted := w.versionStored(t, v.Id); name != "by the admin" || deleted {
			t.Errorf("the owner's version is %q, deleted %v; want the admin's rename alone", name, deleted)
		}
	})
}
