//go:build integration

package notification_test

// A comment on a table's row waits in the queue as any email may (the
// 15-minute window, quiet hours), and the table changes meanwhile. At the
// send the worker asks again what the live path asked (business/TableComments
// readers): the person may still open the row, by the "table_row" rule
// (business/DataTable, which hands the worker its rule when the server
// starts: so this test lives outside the package and imports it), and the
// comment it quotes is still there. Rows keep no notification level and no
// read marker for comments, so neither is asked.
//
// Run: go test -tags=integration ./business/Notification/ -run TestATableCommentStillHoldsWhenItIsSent -v

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	notification "github.com/akashc777/OneCamp/business/Notification"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	_ "github.com/akashc777/OneCamp/business/TableComments" // tells a row's threads: its sink
	threadBusiness "github.com/akashc777/OneCamp/business/Thread"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	threadModels "github.com/akashc777/OneCamp/models/postgres/Thread"
	"github.com/akashc777/OneCamp/tests/integration"
)

func TestATableCommentStillHoldsWhenItIsSent(t *testing.T) {
	h := notification.NewRecheck(t)
	integration.StubMqttClient(t)
	type person = notification.Person

	// tableOf starts owner's table "Deals", open to the workspace, with a row
	// named for each of names: the table, and the rows by name.
	tableOf := func(t *testing.T, owner person, names ...string) (uuid.UUID, map[string]uuid.UUID) {
		t.Helper()
		who := dataTableBusiness.Actor{UserID: owner.ID}
		tb, err := dataTableBusiness.CreateTable(h.Ctx, dataTableBusiness.TableInput{Name: "Deals", Visibility: "workspace"}, who)
		if err != nil {
			t.Fatal(err)
		}
		fields, err := dataTableModel.ListFields(h.Ctx, tb.Id)
		if err != nil || len(fields) == 0 {
			t.Fatalf("Deals' first column: %v", err)
		}
		f := fields[0]
		for _, x := range fields {
			if x.Primary {
				f = x
			}
		}
		rows := map[string]uuid.UUID{}
		for _, name := range names {
			r, err := dataTableBusiness.CreateRow(h.Ctx, tb.Id, dataTableBusiness.RowInput{Values: map[string]interface{}{f.Id.String(): name}}, who)
			if err != nil {
				t.Fatal(err)
			}
			rows[name] = r.Id
		}
		return tb.Id, rows
	}
	mention := func(p person) string {
		return `<span data-type="mention" data-id="` + p.ID.String() + `@` + p.UID + `" data-label="x">@x</span>`
	}
	// say has from start a thread on row with html, or reply in one (to its
	// people, by), as the thread routes tell it (business/Thread's event,
	// which business/TableComments hears): the comment's id.
	say := func(t *testing.T, from person, row uuid.UUID, html string, replyTo []person) uuid.UUID {
		t.Helper()
		thread, remark := uuid.New(), uuid.New()
		if _, err := threadModels.Insert(h.Ctx, &threadModels.Row{ID: thread, ResourceKind: "table_row", ResourceUUID: row.String(),
			AnchorKind: "none", Status: "open", CreatedBy: from.ID}, false); err != nil {
			t.Fatal(err)
		}
		if err := threadModels.InsertComment(h.Ctx, &threadModels.Comment{ID: remark, ThreadID: thread, ResourceKind: "table_row",
			ResourceUUID: row.String(), AuthorUUID: from.ID, AuthorKind: "person", Body: html}); err != nil {
			t.Fatal(err)
		}
		kind, subjects := threadBusiness.ThreadCreated, []string{}
		if replyTo != nil {
			kind = threadBusiness.ThreadReplied
			for _, p := range replyTo {
				subjects = append(subjects, p.ID.String())
			}
		}
		resourceEventBusiness.Bus.Emit(h.Ctx, resourceEventBusiness.Event{Kind: kind, ResourceKind: "table_row", ResourceUUID: row.String(),
			Actor: resourceEventBusiness.Actor{UserUUID: from.ID.String()}, Subjects: subjects,
			Data: map[string]string{"thread_id": thread.String(), "comment_id": remark.String()}})
		return remark
	}

	t.Run("a mention on a row is asked again: who may no longer open it is sent nothing; an admin still is", func(t *testing.T) {
		ada, bo, cy, di := h.Person(t, "Ada"), h.Person(t, "Bo"), h.Person(t, "Cy"), h.Person(t, "Di")
		h.Exec(t, `INSERT INTO admin_users (email_id) VALUES ($1), ($2)`, bo.Email, di.Email)
		table, rows := tableOf(t, ada, "Acme")
		say(t, ada, rows["Acme"], "<p>"+mention(bo)+" "+mention(cy)+" "+mention(di)+" the Acme renewal is at risk</p>", nil)
		h.Queued(t, []person{bo, cy, di})
		// Ada makes Deals hers alone: only she and admins open it now. Di is
		// an admin no more: her admin_users row is marked deleted, as a revoke
		// leaves it.
		h.Exec(t, `UPDATE data_tables SET visibility = 'private' WHERE id = $1`, table)
		h.Exec(t, `UPDATE admin_users SET deleted_at = NOW(), deleted_by = $2 WHERE email_id = $1`, di.Email, ada.ID)
		got := h.Send(t)
		h.NotTold(t, got, di, "nothing quotes this") // an ex-admin no longer opens Deals
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "the Acme renewal is at risk") {
			t.Errorf("Bo, an admin who still opens Deals, was sent %v, want the mention", got[bo.Email])
		}
		h.NotTold(t, got, cy, "nothing quotes this") // Bo, still a reader, is sent the mention
	})

	t.Run("a reply on a row is asked again: a row put in the trash is quoted to nobody", func(t *testing.T) {
		ada, bo, cy := h.Person(t, "Ada"), h.Person(t, "Bo"), h.Person(t, "Cy")
		_, rows := tableOf(t, ada, "Acme", "Globex")
		say(t, ada, rows["Acme"], "<p>Acme signs on Friday</p>", []person{bo})
		say(t, ada, rows["Globex"], "<p>Globex wants a discount</p>", []person{cy})
		h.Queued(t, []person{bo, cy})
		h.Exec(t, `UPDATE data_table_rows SET deleted_at = NOW() WHERE id = $1`, rows["Globex"])
		got := h.Send(t)
		if len(got[bo.Email]) != 1 || !strings.Contains(got[bo.Email][0].Text, "Acme signs on Friday") {
			t.Errorf("Bo, whose row is still there, was sent %v, want the reply", got[bo.Email])
		}
		h.NotTold(t, got, cy, "Globex wants a discount")
	})

	t.Run("a row's comment deleted before the send is not quoted", func(t *testing.T) {
		ada, bo := h.Person(t, "Ada"), h.Person(t, "Bo")
		_, rows := tableOf(t, ada, "Acme")
		remark := say(t, ada, rows["Acme"], "<p>"+mention(bo)+" the Acme contract's draft link</p>", nil)
		h.Queued(t, []person{bo})
		h.Exec(t, `UPDATE thread_comments SET deleted_at = NOW(), deleted_by = author_uuid WHERE id = $1`, remark)
		h.NotTold(t, h.Send(t), bo, "the Acme contract's draft link")
	})
}
