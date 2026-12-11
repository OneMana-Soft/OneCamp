//go:build integration

package integration_test

// Store audit D3: an event's docs, boards and tasks are EntityLink edges on
// its CalEvent node (the one link system), not rows of calendar_event_files.
// The rows: (i) a file put on an event is an edge, read through
// business/EntityLink, and nothing writes the table; (ii) a re-projection
// (an edit, a time change, a series change) keeps the edges, and an event
// whose last guest leaves keeps its node and links while it carries one;
// (iii) a doc's and a task's panel list the event once, and only to someone
// who may see it; (iv) a repeating event's files are its series', on an
// occurrence and on a detached one; (v) the files' payload shape, and a
// reader who can't open a file doesn't see it; (vi) the move: blank, with
// data (a soft-deleted row stays behind), silent, and a second run makes
// nothing. The busy view and a guest's page by email carry none:
// TestAnEventsFilesOverHTTP.
//
// Run: integ_rel.sh <wt> <log> '^TestStoreAuditD3EventLinks$'

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	calendarBusiness "github.com/akashc777/OneCamp/business/Calendar"
	entityLinkBusiness "github.com/akashc777/OneCamp/business/EntityLink"
	resourceEventBusiness "github.com/akashc777/OneCamp/business/ResourceEvent"
	"github.com/akashc777/OneCamp/helpers"
	userModels "github.com/akashc777/OneCamp/models/postgres/User"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

func TestStoreAuditD3EventLinks(t *testing.T) {
	w := newRefsWorld(t)
	integration.MarkCalendarMoved(t, w.env.PG)
	ctx := context.Background()
	user := func(name string) *userModels.UserInfo {
		u := w.as(name).Value(helpers.UserInfoContextKey).(userModels.UserInfo)
		return &u
	}
	settle := func() {
		t.Helper()
		helpers.SettleBackground(30 * time.Second)
		w.settleOutbox()
	}
	zero := "0001-01-01T00:00:00Z"
	for _, k := range []string{"brd", "secret"} {
		w.id[k] = uuid.NewString()
	}
	w.dg.Mutate(t, []map[string]any{
		{"dgraph.type": "Board", "board_uuid": w.id["brd"], "board_title": "Retro", "board_private": false, "board_deleted_at": zero,
			"board_created_by": map[string]any{"uid": w.uids["olu"]}},
		{"dgraph.type": "Doc", "doc_uuid": w.id["secret"], "doc_title": "Olu's notes", "doc_private": true, "doc_deleted_at": zero,
			"doc_created_by": map[string]any{"uid": w.uids["olu"]}, "doc_owner": map[string]any{"uid": w.uids["olu"]}},
	})
	links := func(event string) string {
		t.Helper()
		got, err := entityLinkBusiness.EventLinks(ctx, []string{event})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range got[event] {
			out = append(out, r.Kind+":"+w.name[r.ID])
		}
		slices.Sort(out)
		return strings.Join(out, ",")
	}
	nodes := func() int {
		t.Helper()
		var res struct {
			Q []struct {
				N int `json:"n"`
			} `json:"q"`
		}
		if err := json.Unmarshal(w.dg.Query(t, `{ q(func: type(CalEvent)) { n: count(uid) } }`), &res); err != nil || len(res.Q) == 0 {
			t.Fatalf("CalEvent nodes: %v", err)
		}
		return res.Q[0].N
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := w.env.PG.QueryRow(`SELECT count(*) FROM calendar_event_files`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, k := range []string{"plan", "brd", "task", "secret"} {
		w.name[w.id[k]] = k
	}
	start := time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)
	when := func(at time.Time) calendarBusiness.When { return calendarBusiness.When{At: &at, Zone: "UTC"} }
	create := func(key, title, notes string, guests ...string) *calendarBusiness.Event {
		t.Helper()
		in := calendarBusiness.EventInput{Title: title, Notes: notes, Start: when(start), End: when(start.Add(30 * time.Minute))}
		for _, g := range guests {
			in.Attendees = append(in.Attendees, calendarBusiness.GuestInput{UUID: w.people[g].String()})
		}
		e, err := calendarBusiness.Events.Create(w.as("olu"), user("olu"), in)
		if err != nil {
			t.Fatal(err)
		}
		w.id[key], w.name[e.ID] = e.ID, key
		return e
	}
	add := func(event, kind, key string) *calendarBusiness.Event {
		t.Helper()
		e, err := calendarBusiness.Events.AddFile(w.as("olu"), user("olu"), event, calendarBusiness.FileRef{Kind: kind, UUID: w.id[key]})
		if err != nil {
			t.Fatalf("add %s %s: %v", kind, key, err)
		}
		return e
	}
	// Every resource event the move might announce, counted.
	var announced atomic.Int64
	counting := atomic.Bool{}
	resourceEventBusiness.Sinks.Register(resourceEventBusiness.Sink{Name: "d3-count", Wants: func(resourceEventBusiness.Event) bool { return counting.Load() },
		Run: func(context.Context, resourceEventBusiness.Event) { announced.Add(1) }})
	move := func() calendarBusiness.EventFilesMoved {
		t.Helper()
		counting.Store(true)
		defer counting.Store(false)
		rep, err := calendarBusiness.MoveEventFiles(ctx)
		if err != nil {
			t.Fatal(err)
		}
		settle()
		return rep
	}

	t.Run("(vi) the move on a blank install moves nothing and makes nothing", func(t *testing.T) {
		before := nodes()
		if rep := move(); rep.Moved != 0 || nodes() != before || announced.Load() != 0 {
			t.Errorf("blank: %+v, %d nodes after %d, %d announced", rep, nodes(), before, announced.Load())
		}
	})

	sync := create("sync", "Weekly sync", "Agenda: https://onecamp.example/app/doc/"+w.id["plan"], "mia")
	add(sync.ID, "doc", "plan")
	add(sync.ID, "board", "brd")
	add(sync.ID, "task", "task")
	settle()
	t.Run("(i) a doc, a board and a task on an event are links on its node, and no file row", func(t *testing.T) {
		if got := links(sync.ID); got != "board:brd,doc:plan,task:task" {
			t.Errorf("the sync's links: %q", got)
		}
		if n := rows(); n != 0 {
			t.Errorf("%d calendar_event_files rows written", n)
		}
	})

	t.Run("(ii) a re-projection keeps the links: an edit, a time change, a series change", func(t *testing.T) {
		title, later := "Weekly sync, v2", start.Add(time.Hour)
		for name, p := range map[string]calendarBusiness.EventPatch{
			"edit":   {Title: &title},
			"time":   {Start: ptrWhen(when(later)), End: ptrWhen(when(later.Add(30 * time.Minute)))},
			"series": {Recurrence: &calendarBusiness.Recurrence{Rule: "FREQ=WEEKLY;COUNT=2"}},
		} {
			cur, err := calendarBusiness.Events.Get(w.as("olu"), user("olu"), sync.ID)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			p.Sequence = &cur.Sequence
			if _, err := calendarBusiness.Events.Update(w.as("olu"), user("olu"), sync.ID, p); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			settle()
			if got := links(sync.ID); got != "board:brd,doc:plan,task:task" {
				t.Errorf("after the %s: %q", name, got)
			}
		}
	})

	t.Run("(ii) an event whose last guest leaves keeps its node and links while it carries a file", func(t *testing.T) {
		solo := create("solo", "One to one", "", "mia")
		add(solo.ID, "doc", "plan")
		settle()
		none := []calendarBusiness.GuestInput{}
		cur, err := calendarBusiness.Events.Get(w.as("olu"), user("olu"), solo.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := calendarBusiness.Events.Update(w.as("olu"), user("olu"), solo.ID, calendarBusiness.EventPatch{Attendees: &none, Sequence: &cur.Sequence}); err != nil {
			t.Fatal(err)
		}
		settle()
		var res struct {
			Q []struct {
				UUID string `json:"cal_event_uuid"`
			} `json:"q"`
		}
		_ = json.Unmarshal(w.dg.Query(t, `{ q(func: eq(cal_event_uuid, "`+solo.ID+`")) { cal_event_uuid } }`), &res)
		if len(res.Q) != 1 || links(solo.ID) != "doc:plan" {
			t.Errorf("the solo event: %d nodes, links %q", len(res.Q), links(solo.ID))
		}
	})

	t.Run("(iii) a doc's and a task's panels list the event once, and only to someone who may see it", func(t *testing.T) {
		for _, panel := range [][2]string{{"doc", "plan"}, {"task", "task"}} {
			got, _ := w.connectedKinds("mia", panel[0], panel[1], meetingKinds)
			var n int
			for _, g := range got {
				if strings.HasPrefix(g, "event sync ") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("mia's %s panel names the sync %d times: %v", panel[0], n, got)
			}
			if panel[0] == "task" {
				continue // out may not open the task itself (404); the doc is where out reads past the event
			}
			got, _ = w.connectedKinds("out", panel[0], panel[1], meetingKinds)
			for _, g := range got {
				if strings.HasPrefix(g, "event sync ") {
					t.Errorf("out, who may not see the sync, sees it on the %s: %v", panel[0], got)
				}
			}
		}
	})

	t.Run("(iv) a repeating event's files are its series': an occurrence and a detached one", func(t *testing.T) {
		weekly := create("weekly", "Standup", "", "mia")
		rule := calendarBusiness.Recurrence{Rule: "FREQ=WEEKLY;COUNT=3"}
		if _, err := calendarBusiness.Events.Update(w.as("olu"), user("olu"), weekly.ID, calendarBusiness.EventPatch{Recurrence: &rule, Sequence: &weekly.Sequence}); err != nil {
			t.Fatal(err)
		}
		occ := func(i int) string { return weekly.ID + "_" + start.AddDate(0, 0, 7*i).Format("20060102T150405Z") }
		add(occ(1), "doc", "plan")
		room := "Room 2"
		cur, err := calendarBusiness.Events.Get(w.as("olu"), user("olu"), occ(2))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := calendarBusiness.Events.Update(w.as("olu"), user("olu"), occ(2), calendarBusiness.EventPatch{Location: &room, Scope: "this", Sequence: &cur.Sequence}); err != nil {
			t.Fatalf("detach: %v", err)
		}
		// Today's rule (series.go owner): an occurrence changed on its own
		// is still its series', so it carries the series' files.
		for _, id := range []string{occ(0), occ(1), occ(2)} {
			e, err := calendarBusiness.Events.Get(w.as("mia"), user("mia"), id)
			if err != nil || len(e.Files) != 1 || e.Files[0].UUID != w.id["plan"] {
				t.Errorf("mia reads %s with %v (%v)", id, e, err)
			}
		}
		if got := links(weekly.ID); got != "doc:plan" {
			t.Errorf("the series' links: %q", got)
		}
	})

	t.Run("(v) the files' shape, and a file its reader can't open is not there", func(t *testing.T) {
		got := add(sync.ID, "doc", "secret")
		raw, _ := json.Marshal(got)
		var shape struct {
			Files []map[string]any `json:"files"`
		}
		_ = json.Unmarshal(raw, &shape)
		if len(shape.Files) != 4 || len(shape.Files[0]) != 2 || shape.Files[0]["kind"] == nil || shape.Files[0]["uuid"] == nil {
			t.Errorf("olu's payload after an add: %s", raw)
		}
		e, err := calendarBusiness.Events.Get(w.as("mia"), user("mia"), sync.ID)
		if err != nil || len(e.Files) != 3 || slices.ContainsFunc(e.Files, func(f calendarBusiness.FileRef) bool { return f.UUID == w.id["secret"] }) {
			t.Errorf("mia reads the sync's files %v (%v)", e, err)
		}
		if e, err := calendarBusiness.Events.Get(w.as("out"), user("out"), sync.ID); err == nil && len(e.Files) != 0 {
			t.Errorf("out reads the sync's files: %v", e.Files)
		}
		back, err := calendarBusiness.Events.RemoveFile(w.as("olu"), user("olu"), sync.ID, calendarBusiness.FileRef{Kind: "doc", UUID: w.id["secret"]})
		if err != nil || len(back.Files) != 3 || links(sync.ID) != "board:brd,doc:plan,task:task" {
			t.Errorf("taken off: %v %q (%v)", back, links(sync.ID), err)
		}
	})

	t.Run("(vi) the move with data: live rows become links, silently, once", func(t *testing.T) {
		legacy := create("legacy", "Old planning", "")
		series := create("oldseries", "Old weekly", "")
		rule := calendarBusiness.Recurrence{Rule: "FREQ=WEEKLY;COUNT=3"}
		if _, err := calendarBusiness.Events.Update(w.as("olu"), user("olu"), series.ID, calendarBusiness.EventPatch{Recurrence: &rule, Sequence: &series.Sequence}); err != nil {
			t.Fatal(err)
		}
		settle()
		insert := func(event, kind, key string, deleted bool) {
			t.Helper()
			var gone any
			if deleted {
				gone = time.Now().UTC()
			}
			if _, err := w.env.PG.Exec(`INSERT INTO calendar_event_files (id, event_id, ref_kind, ref_uuid, added_by, deleted_at) VALUES ($1, $2, $3, $4, $5, $6)`,
				uuid.New(), event, kind, w.id[key], w.people["olu"], gone); err != nil {
				t.Fatal(err)
			}
		}
		insert(legacy.ID, "doc", "plan", false)
		insert(legacy.ID, "board", "brd", false)
		insert(legacy.ID, "task", "task", false)
		insert(legacy.ID, "doc", "secret", true)
		insert(series.ID, "doc", "plan", false)
		// Pages of 2: the 4 live rows take two pages and an empty third, so
		// the keyset cursor carries the move across a page. The soft-deleted
		// row (legacy's doc:secret) sorts between legacy's board and task
		// rows, so the cursor passes it whichever event sorts first.
		t.Cleanup(calendarBusiness.SetEventFilesMovePageForTest(2))
		announced.Store(0)
		if rep := move(); rep.Read != 4 || rep.Moved != 4 {
			t.Errorf("the first move: %+v", rep)
		}
		if got := links(legacy.ID); got != "board:brd,doc:plan,task:task" {
			t.Errorf("the legacy event's links: %q", got)
		}
		if got := links(series.ID); got != "doc:plan" {
			t.Errorf("the old series' links: %q", got)
		}
		e, err := calendarBusiness.Events.Get(w.as("olu"), user("olu"), series.ID+"_"+start.AddDate(0, 0, 7).Format("20060102T150405Z"))
		if err != nil || len(e.Files) != 1 {
			t.Errorf("an occurrence of the old series: %v (%v)", e, err)
		}
		if n := announced.Load(); n != 0 {
			t.Errorf("the move announced %d resource events", n)
		}
		before := nodes()
		if rep := move(); rep.Moved != 0 || nodes() != before || links(legacy.ID) != "board:brd,doc:plan,task:task" {
			t.Errorf("the second move: %+v, %d nodes after %d, links %q", rep, nodes(), before, links(legacy.ID))
		}
	})

	t.Run("(vii) an event's most holds when eight files are put on at once", func(t *testing.T) {
		const most = 25 // maxEventFiles
		e := create("capped", "Capped", "")
		var docs []map[string]any
		var held []entityLinkBusiness.Link
		keys := make([]string, 0, most+7)
		for i := 0; i < most+7; i++ {
			k := fmt.Sprintf("cap%02d", i)
			w.id[k] = uuid.NewString()
			w.name[w.id[k]] = k
			keys = append(keys, w.id[k])
			docs = append(docs, map[string]any{"dgraph.type": "Doc", "doc_uuid": w.id[k], "doc_title": k, "doc_private": false, "doc_deleted_at": zero,
				"doc_created_by": map[string]any{"uid": w.uids["olu"]}, "doc_owner": map[string]any{"uid": w.uids["olu"]}})
			if i < most-1 {
				held = append(held, entityLinkBusiness.Link{Source: e.ID, Kind: "doc", ID: w.id[k], At: time.Now().UTC()})
			}
		}
		w.dg.Mutate(t, docs)
		if _, err := entityLinkBusiness.PutLinks(ctx, entityLinkBusiness.SourceEvent, held, false); err != nil {
			t.Fatal(err)
		}
		count := func() int {
			t.Helper()
			got, err := entityLinkBusiness.EventLinks(ctx, []string{e.ID})
			if err != nil {
				t.Fatal(err)
			}
			return len(got[e.ID])
		}
		if n := count(); n != most-1 {
			t.Fatalf("the event holds %d files before the adds, want %d", n, most-1)
		}
		var (
			wg          gosync.WaitGroup
			added, full atomic.Int64
		)
		gate, errs := make(chan struct{}), make(chan error, 8)
		for _, doc := range keys[most-1:] {
			as, who := w.as("olu"), user("olu")
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				_, err := calendarBusiness.Events.AddFile(as, who, e.ID, calendarBusiness.FileRef{Kind: "doc", UUID: doc})
				switch {
				case err == nil:
					added.Add(1)
				case strings.Contains(err.Error(), "carries up to"):
					full.Add(1)
				default:
					errs <- err
				}
			}()
		}
		close(gate)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("an add: %v", err)
		}
		if n := count(); n != most || added.Load() != 1 || full.Load() != 7 {
			t.Errorf("eight adds at once at %d of %d: %d files after (want %d), %d added (want 1), %d told the event is full (want 7)",
				most-1, most, n, most, added.Load(), full.Load())
		}
		settle()
	})
}

func ptrWhen(w calendarBusiness.When) *calendarBusiness.When { return &w }
