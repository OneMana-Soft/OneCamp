//go:build integration

package business

import (
	"testing"
	"time"

	tableDomain "github.com/akashc777/OneCamp/domain/DataTable"
	model "github.com/akashc777/OneCamp/models/postgres/DataTable"
	"github.com/akashc777/OneCamp/tests/integration"
	"github.com/google/uuid"
)

// TestUndoOfNewRowsRemovesThemAfterTheirOwnAutofill (CR-644 F1, V-1587): a
// person's undo (naming none) of a write that made rows, a paste of new rows
// (Batch) or one new row (CreateRow), removes them after their autofill has
// written their auto AI cells. The autofill's writes raise each row's
// version, and the undo removed a made row only at its made version, so it
// left every row the AI had written: pasting rows past the end and pressing
// Ctrl+Z left them behind.
func TestUndoOfNewRowsRemovesThemAfterTheirOwnAutofill(t *testing.T) {
	for _, viaBatch := range []bool{true, false} {
		name := "CreateRow"
		if viaBatch {
			name = "batch"
		}
		t.Run(name, func(t *testing.T) {
			s := newFillScene(t)
			gist := s.auto("Gist")
			count := s.countAutofill()
			s.allowed = 0 // every new row's Gist goes to one outbox write
			var ids []uuid.UUID
			if viaBatch {
				ids, _ = s.pasteNew(5)
			} else {
				w, err := CreateRow(s.w.ctx, s.tb.Id, s.newRows(1)[0], s.w.me)
				if err != nil {
					t.Fatalf("create: %v", err)
				}
				ids = append(ids, w.Row.Id)
			}
			first := len(s.rows)
			s.rows = append(s.rows, ids...)
			count.queued()
			s.allowed = 100
			s.turns(len(s.queued))
			filled := 0
			for i := first; i < len(s.rows); i++ {
				if s.cell(i, gist) != "" {
					filled++
				}
			}
			if filled != len(ids) {
				t.Fatalf("%s: the autofill wrote %d of %d new rows' Gist before the undo", name, filled, len(ids))
			}
			res, err := Undo(s.w.ctx, s.tb.Id, nil, s.w.me)
			if err != nil {
				t.Fatalf("undo: %v", err)
			}
			left := s.live(ids)
			t.Logf("%s: %d new rows, %d with Gist filled; undo reversed %d, skipped %d; %d new rows left live", name, len(ids), filled, res.Changes, res.Skipped, left)
			if left != 0 {
				t.Errorf("%s: the person's undo of the new rows left %d of %d live after their autofill", name, left, len(ids))
			}
		})
	}
}

// TestUndoOfNewRowsKeepsALaterWriteAndStopsTheirAutofill: the rule that lets
// an undo remove new rows its write's own autofill has written since keeps
// a row anyone else wrote since, stops that autofill, counts a row's every
// autofill write, and is redone whole.
func TestUndoOfNewRowsKeepsALaterWriteAndStopsTheirAutofill(t *testing.T) {
	t.Run("a later write keeps its row", func(t *testing.T) {
		// The person's own later write to one new row isn't its autofill:
		// the undo of the paste (named) keeps that row and removes the rest,
		// and answers as the base does without an autofill: 4 reversed, 1
		// skipped.
		s := newFillScene(t)
		gist := s.auto("Gist")
		tag := s.w.field(s.tb, "Tag", model.FieldText, nil)
		count := s.countAutofill()
		s.allowed = 0
		ids, paste := s.pasteNew(5)
		count.queued()
		s.allowed = 100
		s.turns(len(s.queued))
		first := len(s.rows)
		s.rows = append(s.rows, ids...)
		if s.cell(first+4, gist) == "" {
			t.Fatal("the autofill didn't write the new rows' Gist before the undo")
		}
		if _, err := UpdateRow(s.w.ctx, s.tb.Id, ids[0], RowInput{Values: map[string]interface{}{tag.Id.String(): "mine"}}, s.w.me); err != nil {
			t.Fatalf("the later write: %v", err)
		}
		res, err := Undo(s.w.ctx, s.tb.Id, &paste, s.w.me)
		if err != nil {
			t.Fatalf("undo: %v", err)
		}
		if r, err := model.GetRowByID(s.w.ctx, s.tb.Id, ids[0]); err != nil || r == nil {
			t.Fatalf("the undo removed the row written since by a person: %v", err)
		}
		if left := s.live(ids[1:]); left != 0 {
			t.Errorf("the undo left %d of the 4 new rows only their autofill wrote", left)
		}
		if res.Changes != 4 || res.Skipped != 1 {
			t.Errorf("the undo answered %d reversed, %d skipped; want 4, 1", res.Changes, res.Skipped)
		}
	})

	t.Run("queued turns after the undo write nothing", func(t *testing.T) {
		// Every new row's Gist is queued; a person edits one new row's Tag (a
		// cell edit: nothing Gist reads), and the undo of the paste keeps it
		// and removes the rest. The turns then come: the paste's autofill was
		// stopped first, so none asks the model or writes, the kept row
		// included. A later write that changes what Gist reads still gets its
		// own autofill: UpdateRow replaces the row's values, Notes with them.
		s := newFillScene(t)
		gist := s.auto("Gist")
		tag := s.w.field(s.tb, "Tag", model.FieldText, nil)
		count := s.countAutofill()
		s.allowed = 0
		ids, paste := s.pasteNew(5)
		count.queued()
		if _, err := PatchRow(s.w.ctx, s.tb.Id, ids[0], map[string]interface{}{tag.Id.String(): "mine"}, s.w.me); err != nil {
			t.Fatalf("the later write: %v", err)
		}
		if _, err := Undo(s.w.ctx, s.tb.Id, &paste, s.w.me); err != nil {
			t.Fatalf("undo: %v", err)
		}
		if left := s.live(ids[1:]); left != 0 {
			t.Fatalf("the undo left %d of the 4 new rows nobody wrote", left)
		}
		s.allowed = 100
		turns := s.turns(len(s.queued))
		first := len(s.rows)
		s.rows = append(s.rows, ids[0])
		if g := s.cell(first, gist); g != "" || s.model.n != 0 {
			t.Errorf("the %d turns of the undone paste's autofill asked the model %d times and wrote the kept row's Gist %q; want none, empty", turns, s.model.n, g)
		}
		if left := s.live(ids[1:]); left != 0 {
			t.Errorf("the turns brought back %d removed rows", left)
		}
		_, before := count.counted()
		s.allowed = 0
		if _, err := UpdateRow(s.w.ctx, s.tb.Id, ids[0], RowInput{Values: map[string]interface{}{tag.Id.String(): "mine"}}, s.w.me); err != nil {
			t.Fatalf("a later write of what Gist reads: %v", err)
		}
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if _, e := count.counted(); e > before {
				break
			}
		}
		s.allowed = 100
		s.turns(1)
		if s.cell(first, gist) == "" {
			t.Error("a later write that changed what Gist reads (UpdateRow, Notes gone) got no autofill of its own after the paste's undo")
		}
	})

	t.Run("two auto columns", func(t *testing.T) {
		// Each new row's two auto AI cells are two autofill writes: the undo
		// counts both.
		s := newFillScene(t)
		gist := s.auto("Gist")
		tone := s.auto("Tone")
		count := s.countAutofill()
		s.allowed = 0
		ids, _ := s.pasteNew(3)
		count.queued()
		s.allowed = 100
		s.turns(len(s.queued))
		first := len(s.rows)
		s.rows = append(s.rows, ids...)
		for i := first; i < len(s.rows); i++ {
			if s.cell(i, gist) == "" || s.cell(i, tone) == "" {
				t.Fatalf("new row %d's two auto cells weren't both written before the undo", i-first)
			}
		}
		if _, err := Undo(s.w.ctx, s.tb.Id, nil, s.w.me); err != nil {
			t.Fatalf("undo: %v", err)
		}
		if left := s.live(ids); left != 0 {
			t.Errorf("the undo left %d of 3 new rows whose two auto cells their autofill wrote", left)
		}
	})

	t.Run("redo brings them back", func(t *testing.T) {
		// The redo of that undo brings every new row back, with the cells its
		// autofill wrote.
		s := newFillScene(t)
		gist := s.auto("Gist")
		count := s.countAutofill()
		s.allowed = 0
		ids, _ := s.pasteNew(5)
		count.queued()
		s.allowed = 100
		s.turns(len(s.queued))
		if _, err := Undo(s.w.ctx, s.tb.Id, nil, s.w.me); err != nil {
			t.Fatalf("undo: %v", err)
		}
		if left := s.live(ids); left != 0 {
			t.Fatalf("the undo left %d of 5 new rows", left)
		}
		if _, err := Redo(s.w.ctx, s.tb.Id, s.w.me); err != nil {
			t.Fatalf("redo: %v", err)
		}
		if back := s.live(ids); back != len(ids) {
			t.Fatalf("the redo brought back %d of %d new rows", back, len(ids))
		}
		first := len(s.rows)
		s.rows = append(s.rows, ids...)
		for i := first; i < len(s.rows); i++ {
			if s.cell(i, gist) == "" {
				t.Errorf("new row %d came back without the Gist its autofill wrote", i-first)
			}
		}
	})
}

// TestUndoOfNewRowsAfterTheirAutofillStatements is the DB line of an undo of
// a paste of 1 and of 40 new rows after their autofill wrote them all: the
// statements the undo sends do not grow with the rows.
func TestUndoOfNewRowsAfterTheirAutofillStatements(t *testing.T) {
	for _, n := range []int{1, 40} {
		s := newFillScene(t)
		s.auto("Gist")
		count := s.countAutofill()
		s.allowed = 0
		ids, _ := s.pasteNew(n)
		count.queued()
		s.allowed = 100
		s.turns(len(s.queued))
		calls := integration.CountStoreCalls(t, s.w.env, noGraph)
		res, err := Undo(calls.Context(s.w.ctx), s.tb.Id, nil, s.w.me)
		if err != nil {
			t.Fatalf("undo of %d: %v", n, err)
		}
		left := s.live(ids)
		deletes := calls.Sent(tableDomain.DeleteRowsAtSQL)
		t.Logf("the undo of a %d-new-row paste after its autofill: %d statements (%d deletes of its rows), reversed %d, skipped %d, %d rows left", n, calls.Statements(), deletes, res.Changes, res.Skipped, left)
		if left != 0 {
			t.Errorf("the undo of %d new rows left %d", n, left)
		}
		if deletes != 1 {
			t.Errorf("the undo of %d new rows sent %d deletes of them; want one statement for all", n, deletes)
		}
	}
}

// pasteNew pastes n new rows as the scene's person: their ids, and the
// paste's change set.
func (s *fillScene) pasteNew(n int) ([]uuid.UUID, uuid.UUID) {
	s.t.Helper()
	made, err := Batch(s.w.ctx, s.tb.Id, BatchInput{Kind: "paste", Create: s.newRows(n)}, s.w.me)
	if err != nil || len(made.Created) != n || made.ChangeSet == nil {
		s.t.Fatalf("paste of %d: %v", n, err)
	}
	ids := make([]uuid.UUID, n)
	for i, r := range made.Created {
		ids[i] = r.Id
	}
	return ids, *made.ChangeSet
}

// live is how many of ids are live rows of the scene's table.
func (s *fillScene) live(ids []uuid.UUID) int {
	s.t.Helper()
	n := 0
	for _, id := range ids {
		if r, err := model.GetRowByID(s.w.ctx, s.tb.Id, id); err == nil && r != nil {
			n++
		}
	}
	return n
}
