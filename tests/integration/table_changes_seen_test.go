//go:build integration

package integration_test

// What changed in a table since you last looked (claude-sheets-02; plan
// release-1011/logs/tables-cs02/PLAN.txt): every writer records HOW a change
// was made, set by the server; the cells OneCamp's AI, an agent or an
// automation changed are marked for each person until they've seen them; the
// list pages; and only whoever may open the table reads either.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	_ "github.com/akashc777/OneCamp/business/AI" // the AI's table tools register here
	auditBusiness "github.com/akashc777/OneCamp/business/AdminAudit"
	dataTableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	rowLedger "github.com/akashc777/OneCamp/business/RowLedger"
	userBusiness "github.com/akashc777/OneCamp/business/User"
	rowLedgerController "github.com/akashc777/OneCamp/controllers/RowLedger"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/initializers/postgresInit"
	dataTableModel "github.com/akashc777/OneCamp/models/postgres/DataTable"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	ai "github.com/akashc777/OneCamp/services/AI"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// seenWorld is a tableWorld whose people are whole accounts (the AI's tools
// load the person they act for from both stores).
func newSeenWorld(t *testing.T, names ...string) *tableWorld {
	t.Helper()
	ctx := context.Background()
	env := integration.SetupEnv(t)
	if err := postgresInit.ConnectPostgres(ctx, env.DSN); err != nil {
		t.Fatalf("connect: %v", err)
	}
	integration.SetupRedis(t)
	integration.StubMqttClient(t)
	integration.SetupDgraph(t)
	w := &tableWorld{t: t, ctx: ctx, env: env, people: map[string]dataTableBusiness.Actor{}}
	for _, name := range names {
		id, _, err := userBusiness.CreateUserWithMethod(ctx, name+"@example.test", name, nil, userModels.AuthMethodEmail, false)
		if err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
		if pg, err := userDomain.GetActiveUserWithAdminFlagByUserUUID(ctx, id); err != nil || pg == nil {
			t.Fatalf("load %s: %v", name, err)
		}
		w.people[name] = dataTableBusiness.Actor{UserID: id}
	}
	return w
}

// aiPatch sets row's values through the AI's update_table_row tool as who,
// in ctx: an answer's action in the app, an agent's run, or a token's call.
func (w *tableWorld) aiPatch(t *testing.T, ctx context.Context, who string, tb *dataTableModel.DataTable, row uuid.UUID, values map[string]interface{}) {
	t.Helper()
	raw, _ := json.Marshal(values)
	exec, ok := ai.Executors["update_table_row"]
	if !ok {
		t.Fatal("update_table_row isn't registered")
	}
	if _, _, err := exec(ctx, ai.ProposedAction{ToolName: "update_table_row",
		Params: map[string]string{"table_uuid": tb.Id.String(), "row_uuid": row.String(), "values": string(raw)}}, w.people[who].UserID.String()); err != nil {
		t.Fatalf("update_table_row: %v", err)
	}
}

// lastHow is who made table's newest change set, and how.
func (w *tableWorld) lastHow(t *testing.T, tb *dataTableModel.DataTable) (uuid.UUID, string) {
	t.Helper()
	var actor uuid.UUID
	var kind string
	if err := w.env.PG.QueryRow(`SELECT actor, actor_kind FROM data_table_change_sets WHERE table_id = $1 ORDER BY at DESC, id DESC LIMIT 1`, tb.Id).Scan(&actor, &kind); err != nil {
		t.Fatal(err)
	}
	return actor, kind
}

// marks is who's marks among rows, by "row|field".
func (w *tableWorld) marks(t *testing.T, who string, tb *dataTableModel.DataTable, rows ...uuid.UUID) map[string]dataTableBusiness.ChangeMark {
	t.Helper()
	got, err := dataTableBusiness.ChangeMarks(w.ctx, tb.Id, rows, w.people[who])
	if err != nil {
		t.Fatalf("%s's marks: %v", who, err)
	}
	out := map[string]dataTableBusiness.ChangeMark{}
	for _, m := range got {
		out[m.Row.String()+"|"+m.Field] = m
	}
	return out
}

func (w *tableWorld) unseen(t *testing.T, who string, tb *dataTableModel.DataTable, after *dataTableBusiness.UnseenAfter) *dataTableBusiness.Unseen {
	t.Helper()
	out, err := dataTableBusiness.ChangesUnseen(w.ctx, tb.Id, after, w.people[who])
	if err != nil {
		t.Fatalf("%s's changes since they looked: %v", who, err)
	}
	return out
}

// Each writer records how it wrote, from where the write came, never from
// what it sends: the grid's person, OneCamp's AI in the app for the person who
// asked, an agent's run, a call a token made (MCP), an import. The API's kind
// is apiOps' (api, or agent for an agent's token) and unchanged here; a table
// the AI drafts (GenerateTable) writes its rows as AIWriteKind says, which
// needs the AI service and isn't run here.
func TestTableChangesSeen_EachWriterSetsHow_Integration(t *testing.T) {
	w := newSeenWorld(t, "asha")
	tb := w.table("asha", "Vendors")
	name := w.field("asha", tb, "Name", "text", nil)
	status := w.field("asha", tb, "Status", "text", nil)
	ids, _ := w.make(t, "asha", tb, map[string]interface{}{name: "Acme"}, map[string]interface{}{name: "Birch"}, map[string]interface{}{name: "Cobalt"})
	asha := w.people["asha"].UserID

	if _, how := w.lastHow(t, tb); how != string(rowLedger.ActorPerson) {
		t.Errorf("the grid's rows were made as %q, want person", how)
	}
	w.aiPatch(t, w.ctx, "asha", tb, ids[0], map[string]interface{}{status: "Paid"})
	if who, how := w.lastHow(t, tb); how != string(rowLedger.ActorAI) || who != asha {
		t.Errorf("an answer's action in the app wrote as %q by %s, want ai by Asha (%s)", how, who, asha)
	}
	w.aiPatch(t, auditBusiness.WithInitiator(w.ctx, auditBusiness.InitiatorSchedule), "asha", tb, ids[1], map[string]interface{}{status: "Late"})
	if who, how := w.lastHow(t, tb); how != string(rowLedger.ActorAgent) || who != asha {
		t.Errorf("an agent's run wrote as %q by %s, want agent by its sponsor Asha", how, who)
	}
	w.aiPatch(t, helpers.WithActsThroughToken(w.ctx), "asha", tb, ids[2], map[string]interface{}{status: "Open"})
	if _, how := w.lastHow(t, tb); how != string(rowLedger.ActorAgent) {
		t.Errorf("a token's call (MCP) wrote as %q, want agent", how)
	}
	// An import keeps the kind its writer gives.
	imp, err := dataTableBusiness.ImportActor(w.ctx, asha)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dataTableBusiness.PatchRow(w.ctx, tb.Id, ids[0], map[string]interface{}{name: "Acme Ltd"}, imp); err != nil {
		t.Fatal(err)
	}
	if _, how := w.lastHow(t, tb); how != string(rowLedger.ActorImport) {
		t.Errorf("an import wrote as %q, want import", how)
	}
}

// Another person sees what the AI and agents changed, marked, and the list of
// it; marking it seen clears both; what changes after is new again; the point
// never moves back; a person's own later edit clears a cell's mark; a change
// older than the window isn't "since you looked".
func TestTableChangesSeen_MarksListAndSeen_Integration(t *testing.T) {
	w := newSeenWorld(t, "asha", "bo")
	tb := w.table("asha", "Vendors")
	name := w.field("asha", tb, "Name", "text", nil)
	status := w.field("asha", tb, "Status", "text", nil)
	ids, _ := w.make(t, "asha", tb, map[string]interface{}{name: "Acme", status: "Open"}, map[string]interface{}{name: "Birch", status: "Open"})

	if m := w.marks(t, "bo", tb, ids...); len(m) != 0 {
		t.Fatalf("Asha's own rows are marked for Bo: %v", m)
	}
	w.aiPatch(t, w.ctx, "asha", tb, ids[0], map[string]interface{}{status: "Paid"})
	w.aiPatch(t, auditBusiness.WithInitiator(w.ctx, auditBusiness.InitiatorSchedule), "asha", tb, ids[1], map[string]interface{}{status: "Late"})

	m := w.marks(t, "bo", tb, ids...)
	if len(m) != 2 {
		t.Fatalf("Bo's marks: %v, want the two Status cells", m)
	}
	first := m[ids[0].String()+"|"+status]
	if first.ActorKind != "ai" || first.ActorName != "asha" || first.ActorID == nil || *first.ActorID != w.people["asha"].UserID {
		t.Errorf("the AI's cell is marked %+v, want ai for asha", first)
	}
	if m[ids[1].String()+"|"+status].ActorKind != "agent" {
		t.Errorf("the agent's cell is marked %+v, want agent", m[ids[1].String()+"|"+status])
	}
	list := w.unseen(t, "bo", tb, nil)
	if list.Count == nil || *list.Count != 2 || len(list.Items) != 2 || list.More {
		t.Fatalf("Bo's list: count %v, %d items, more %v; want 2, 2, false", list.Count, len(list.Items), list.More)
	}
	// The header's count-only read: the list's count, no changes, and the seen point. Bo has none of his own, so it's
	// the window's start, which moves with the clock: read a moment after the list's.
	{
		c, err := dataTableBusiness.ChangesUnseenCount(w.ctx, tb.Id, w.people["bo"])
		if err != nil || c.Count == nil || c.Since == nil || list.Since == nil {
			t.Fatalf("Bo's count-only read: %+v (%v), the list's seen point %v", c, err, list.Since)
		}
		if *c.Count != 2 || len(c.Items) != 0 || c.Since.Before(*list.Since) || c.Since.Sub(*list.Since) > time.Minute {
			t.Errorf("Bo's count-only read: count %d, %d changes, since %v (the list's %v); want 2, none, the window's start a moment after the list's", *c.Count, len(c.Items), *c.Since, *list.Since)
		}
	}
	if it := list.Items[0]; it.Row != ids[1] || it.ActorKind != "agent" || string(it.Change.Before) != `"Open"` || string(it.Change.After) != `"Late"` || it.Change.Field != status {
		t.Errorf("the newest change is %+v (before %s, after %s), want the agent's Open -> Late", it, it.Change.Before, it.Change.After)
	}

	// Bo looks: nothing is new for him; Asha hasn't looked.
	seen, err := dataTableBusiness.MarkChangesSeen(w.ctx, tb.Id, list.Items[0].ChangeSet, w.people["bo"])
	if err != nil {
		t.Fatal(err)
	}
	if m := w.marks(t, "bo", tb, ids...); len(m) != 0 {
		t.Errorf("after Bo marked all seen, his marks are %v", m)
	}
	if l := w.unseen(t, "bo", tb, nil); *l.Count != 0 || len(l.Items) != 0 {
		t.Errorf("after Bo marked all seen, his list has %d (%d items)", *l.Count, len(l.Items))
	}
	if m := w.marks(t, "asha", tb, ids...); len(m) != 2 {
		t.Errorf("Asha hasn't looked, but her marks are %v", m)
	}
	// Never back: a point at an older change stays his.
	back, err := dataTableBusiness.MarkChangesSeen(w.ctx, tb.Id, list.Items[1].ChangeSet, w.people["bo"])
	if err != nil || !back.Equal(seen) {
		t.Errorf("a point at the older change answered %v (%v), want %v kept", back, err, seen)
	}
	// What changes after is new again.
	time.Sleep(5 * time.Millisecond)
	w.aiPatch(t, w.ctx, "asha", tb, ids[1], map[string]interface{}{name: "Birch & Co"})
	if m := w.marks(t, "bo", tb, ids...); len(m) != 1 || m[ids[1].String()+"|"+name].ActorKind != "ai" {
		t.Errorf("after a new AI change Bo's marks are %v, want Birch's Name", m)
	}
	// A person's edit after the AI's clears that cell's mark (Asha's, who never looked).
	w.patch(t, "asha", tb, ids[0], map[string]interface{}{status: "Paid in full"})
	if m := w.marks(t, "asha", tb, ids...); len(m) != 2 || m[ids[0].String()+"|"+status].Row != uuid.Nil {
		t.Errorf("after Asha changed Acme's Status herself her marks are %v, want Birch's Status and Name alone", m)
	}
	// The window: a change older than it isn't since anyone looked.
	if _, err := w.env.PG.Exec(`UPDATE data_table_change_sets SET at = NOW() - interval '15 days' WHERE table_id = $1 AND actor_kind = 'agent'`, tb.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.env.PG.Exec(`UPDATE data_table_changes SET at = NOW() - interval '15 days' WHERE change_set IN (SELECT id FROM data_table_change_sets WHERE table_id = $1 AND actor_kind = 'agent')`, tb.Id); err != nil {
		t.Fatal(err)
	}
	if m := w.marks(t, "asha", tb, ids...); len(m) != 1 {
		t.Errorf("with the agent's change 15 days old Asha's marks are %v, want Birch's Name alone", m)
	}
}

// Only whoever may open the table reads what changed, or moves a seen point
// on it; and a field in the trash shows nothing.
func TestTableChangesSeen_PermissionFilter_Integration(t *testing.T) {
	w := newSeenWorld(t, "asha", "bo")
	tb, err := dataTableBusiness.CreateTable(w.ctx, dataTableBusiness.TableInput{Name: "Salaries", Visibility: "private"}, w.people["asha"])
	if err != nil {
		t.Fatal(err)
	}
	name := w.field("asha", tb, "Name", "text", nil)
	pay := w.field("asha", tb, "Pay", "text", nil)
	ids, _ := w.make(t, "asha", tb, map[string]interface{}{name: "Ana", pay: "10"})
	w.aiPatch(t, w.ctx, "asha", tb, ids[0], map[string]interface{}{pay: "12", name: "Ana B"})

	if _, err := dataTableBusiness.ChangesUnseen(w.ctx, tb.Id, nil, w.people["bo"]); err == nil {
		t.Error("Bo read what changed in Asha's private table")
	}
	if _, err := dataTableBusiness.ChangesUnseenCount(w.ctx, tb.Id, w.people["bo"]); err == nil {
		t.Error("Bo counted what changed in Asha's private table")
	}
	if _, err := dataTableBusiness.ChangeMarks(w.ctx, tb.Id, ids, w.people["bo"]); err == nil {
		t.Error("Bo read the marks of Asha's private table")
	}
	var aiSet uuid.UUID
	if err := w.env.PG.QueryRow(`SELECT id FROM data_table_change_sets WHERE table_id = $1 AND actor_kind = 'ai'`, tb.Id).Scan(&aiSet); err != nil {
		t.Fatal(err)
	}
	if _, err := dataTableBusiness.MarkChangesSeen(w.ctx, tb.Id, aiSet, w.people["bo"]); err == nil {
		t.Error("Bo moved a seen point on Asha's private table")
	}
	var n int
	if err := w.env.PG.QueryRow(`SELECT count(*) FROM data_table_change_seen WHERE table_id = $1`, tb.Id).Scan(&n); err != nil || n != 0 {
		t.Errorf("seen points on the private table: %d (%v), want none", n, err)
	}
	if l := w.unseen(t, "asha", tb, nil); *l.Count != 2 {
		t.Fatalf("Asha's list counts %d, want the AI's two cells", *l.Count)
	}
	// Pay goes to the trash: its changes show nowhere until it's back.
	fid, _ := uuid.Parse(pay)
	if err := dataTableBusiness.DeleteField(w.ctx, tb.Id, fid, w.people["asha"]); err != nil {
		t.Fatal(err)
	}
	l := w.unseen(t, "asha", tb, nil)
	if *l.Count != 1 || len(l.Items) != 1 || l.Items[0].Change.Field != name {
		t.Errorf("with Pay in the trash Asha's list is %+v, want Name's change alone", l.Items)
	}
	if c, err := dataTableBusiness.ChangesUnseenCount(w.ctx, tb.Id, w.people["asha"]); err != nil || *c.Count != 1 {
		t.Errorf("with Pay in the trash Asha's count-only read is %+v (%v), want 1", c, err)
	}
	if m := w.marks(t, "asha", tb, ids...); len(m) != 1 || m[ids[0].String()+"|"+name].Row == uuid.Nil {
		t.Errorf("with Pay in the trash Asha's marks are %v, want Name's alone", m)
	}
}

// The list pages without repeating or skipping a change, counts them all,
// and a read of marks asks about a page's rows, no more.
func TestTableChangesSeen_PagedAndBounded_Integration(t *testing.T) {
	w := newSeenWorld(t, "asha")
	tb := w.table("asha", "Vendors")
	name := w.field("asha", tb, "Name", "text", nil)
	rows := make([]map[string]interface{}, 120)
	for i := range rows {
		rows[i] = map[string]interface{}{name: "v"}
	}
	ids, _ := w.make(t, "asha", tb, rows...)
	// One AI write of 120 cells: one change set, 120 changes.
	var in dataTableBusiness.BatchInput
	for _, id := range ids {
		in.Patch = append(in.Patch, dataTableBusiness.PatchInput{Row: id, Values: map[string]interface{}{name: "AI"}})
	}
	aiActor := w.people["asha"]
	aiActor.Kind = rowLedger.ActorAI
	if _, err := dataTableBusiness.Batch(w.ctx, tb.Id, in, aiActor); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var after *dataTableBusiness.UnseenAfter
	pages := 0
	for {
		p := w.unseen(t, "asha", tb, after)
		pages++
		if pages == 1 && (p.Count == nil || *p.Count != 120) {
			t.Fatalf("the first page counts %v, want 120", p.Count)
		}
		if pages > 1 && p.Count != nil {
			t.Errorf("page %d counts again", pages)
		}
		for _, it := range p.Items {
			k := it.ChangeSet.String() + "|" + it.Row.String()
			if seen[k] {
				t.Errorf("page %d repeats %s", pages, k)
			}
			seen[k] = true
		}
		if !p.More || len(p.Items) == 0 {
			break
		}
		last := p.Items[len(p.Items)-1]
		after = &dataTableBusiness.UnseenAfter{ChangeSet: last.ChangeSet, Seq: last.Seq}
		if pages > 5 {
			t.Fatal("the list never ends")
		}
	}
	if len(seen) != 120 || pages != 3 {
		t.Errorf("%d changes over %d pages, want 120 over 3 (50, 50, 20)", len(seen), pages)
	}
	if m := w.marks(t, "asha", tb, ids...); len(m) != 120 {
		t.Errorf("%d marks, want 120", len(m))
	}
	many := make([]uuid.UUID, 501)
	for i := range many {
		many[i] = uuid.New()
	}
	if _, err := dataTableBusiness.ChangeMarks(w.ctx, tb.Id, many, w.people["asha"]); err == nil {
		t.Error("a read of 501 rows' marks was answered, want refused")
	}
}

// The seen point moves to the newest change the person was shown, never to
// the moment they clicked (MAIN R2, 6 Dec): the list they read names its
// newest change, and "Mark all seen" (or opening the list) sends that
// change's id, so a change made after the list was read stays marked. A
// request naming no change, or a change of another table, moves nothing; an
// older change never moves the point back.
func TestTableChangesSeen_SeenUpToWhatWasShown_Integration(t *testing.T) {
	w := newSeenWorld(t, "asha", "bo")
	tb := w.table("asha", "Vendors")
	other := w.table("asha", "Invoices")
	name := w.field("asha", tb, "Name", "text", nil)
	status := w.field("asha", tb, "Status", "text", nil)
	ref := w.field("asha", other, "Ref", "text", nil)
	ids, _ := w.make(t, "asha", tb, map[string]interface{}{name: "Acme", status: "Open"}, map[string]interface{}{name: "Birch", status: "Open"})
	oids, _ := w.make(t, "asha", other, map[string]interface{}{ref: "INV-1"})

	w.aiPatch(t, w.ctx, "asha", tb, ids[0], map[string]interface{}{status: "Paid"})
	w.aiPatch(t, w.ctx, "asha", other, oids[0], map[string]interface{}{ref: "INV-1b"})
	shown := w.unseen(t, "bo", tb, nil)
	if len(shown.Items) != 1 || shown.Items[0].Row != ids[0] {
		t.Fatalf("Bo's list: %+v, want Acme's Status alone", shown.Items)
	}
	newest := shown.Items[0].ChangeSet
	elsewhere := w.unseen(t, "bo", other, nil)
	if len(elsewhere.Items) != 1 {
		t.Fatalf("Bo's list of Invoices: %+v, want one change", elsewhere.Items)
	}
	// After Bo read the list, the AI changes Birch.
	time.Sleep(5 * time.Millisecond)
	w.aiPatch(t, w.ctx, "asha", tb, ids[1], map[string]interface{}{status: "Late"})

	seen := func(body string) (int, time.Time, string) {
		t.Helper()
		h := w.asMember("bo", http.MethodPost, "/tables/{id}/changes/seen", rowLedgerController.MarkChangesSeen)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/tables/"+tb.Id.String()+"/changes/seen", bytes.NewBufferString(body)))
		var out struct {
			Data struct {
				SeenAt time.Time `json:"seen_at"`
			} `json:"data"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Data.SeenAt, rec.Body.String()
	}
	// A click naming no change moves nothing (it would be the click's time).
	if code, _, body := seen(`{}`); code != http.StatusBadRequest {
		t.Errorf("a seen naming no change answered %d %s, want 400", code, body)
	}
	if m := w.marks(t, "bo", tb, ids...); len(m) != 2 {
		t.Errorf("a seen naming no change left Bo's marks %v, want both Status cells", m)
	}
	// Another table's change moves nothing here.
	if code, _, body := seen(fmt.Sprintf(`{"upto_set": %q}`, elsewhere.Items[0].ChangeSet)); code != http.StatusBadRequest {
		t.Errorf("a seen naming another table's change answered %d %s, want 400", code, body)
	}
	if m := w.marks(t, "bo", tb, ids...); len(m) != 2 {
		t.Errorf("a seen naming another table's change left Bo's marks %v, want both Status cells", m)
	}

	// Mark all seen: up to the newest change Bo was shown.
	code, first, body := seen(fmt.Sprintf(`{"upto_set": %q}`, newest))
	if code != http.StatusOK || first.IsZero() {
		t.Fatalf("Bo's seen answered %d %s", code, body)
	}
	m := w.marks(t, "bo", tb, ids...)
	if len(m) != 1 || m[ids[1].String()+"|"+status].ActorKind != "ai" {
		t.Errorf("after Bo marked seen what he was shown, his marks are %v, want Birch's Status, changed after he read the list", m)
	}
	l := w.unseen(t, "bo", tb, nil)
	if l.Count == nil || *l.Count != 1 || len(l.Items) != 1 || l.Items[0].Row != ids[1] {
		t.Fatalf("after Bo marked seen what he was shown, his list is %+v, want Birch's change alone", l.Items)
	}
	// He reads it again and marks that seen; then an older change never moves the point back.
	code, later, body := seen(fmt.Sprintf(`{"upto_set": %q}`, l.Items[0].ChangeSet))
	if code != http.StatusOK || !later.After(first) {
		t.Errorf("Bo's second seen answered %d %v (%s), want a point after %v", code, later, body, first)
	}
	if m := w.marks(t, "bo", tb, ids...); len(m) != 0 {
		t.Errorf("after Bo marked seen the newest change, his marks are %v", m)
	}
	if code, back, body := seen(fmt.Sprintf(`{"upto_set": %q}`, newest)); code != http.StatusOK || !back.Equal(later) {
		t.Errorf("a seen up to an older change answered %d %v (%s), want %v kept", code, back, body, later)
	}
	if m := w.marks(t, "bo", tb, ids...); len(m) != 0 {
		t.Errorf("a seen up to an older change brought back Bo's marks %v", m)
	}
}
